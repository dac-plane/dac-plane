#!/usr/bin/env bash
set -euo pipefail

kind_bin=${1:-kind}
repo=$(git rev-parse --show-toplevel)
cd "$repo"
mkdir -p .work
work=$(mktemp -d "$repo/.work/kube-qualification.XXXXXX")
cluster="dac-kube-$$"
export KUBECONFIG="$work/kubeconfig"
workload="dac-qualification-workload-$cluster:local"
sidecar="dac-qualification-sidecar-$cluster:local"
proxy="$cluster-proxy"
cleanup() {
    if [[ -f "$KUBECONFIG" ]]; then
        if ((status != 0)); then
            kubectl get pods,services,networkpolicies -A -o wide || true
            kubectl -n dac-plane-environments get events --sort-by=.lastTimestamp || true
            kubectl -n dac-plane-environments logs -l dac-plane.dev/environment=kubernetes \
                --all-containers --prefix --tail=30 || true
            # Service endpoints, the runtime pod's events and the components
            # that program Service routing and NetworkPolicy.
            kubectl -n dac-plane-environments describe endpointslices || true
            kubectl -n dac-plane get events --sort-by=.lastTimestamp || true
            kubectl -n kube-system logs -l app=kindnet --prefix --tail=30 || true
            kubectl -n kube-system logs -l k8s-app=kube-proxy --prefix --tail=30 || true
        fi
        "$kind_bin" delete cluster --name "$cluster" || true
    fi
    docker rm -f "$proxy" >/dev/null 2>&1 || true
    docker image rm "$workload" "$sidecar" >/dev/null 2>&1 || true
    rm -rf "$work"
}
status=0
trap 'status=$?; cleanup' EXIT

case "$(docker info --format '{{.Architecture}}')" in
    amd64|x86_64)
        arch=amd64; codex=codex-x86_64-unknown-linux-musl
        checksum=be635d3486a5bd060d0fff582ae6d30160280c31344dd85719707fa920e187f0 ;;
    arm64|aarch64)
        arch=arm64; codex=codex-aarch64-unknown-linux-musl
        checksum=6522e056d0be7f531da915c9a81ae05bc70811b782542499cc0a9776d3abf5d3 ;;
    *) echo "unsupported Docker host architecture" >&2; exit 1 ;;
esac

codex_version=$(sed -n 's/^const AppServerVersion = "\(.*\)"$/\1/p' adapters/codex/version.go)
[[ "$codex_version" == "0.165.0" ]]
cache="$repo/.work/kube-qualification-assets"
mkdir -p "$cache"
archive="$cache/${codex}-${codex_version}.tar.gz"
if ! (printf '%s  %s\n' "$checksum" "$archive" | shasum -a 256 -c --status); then
    curl --proto '=https' --proto-redir '=https' -fLSs --retry 3 --max-time 900 \
        -o "$archive.partial" "https://github.com/openai/codex/releases/download/rust-v${codex_version}/${codex}.tar.gz"
    printf '%s  %s\n' "$checksum" "$archive.partial" | shasum -a 256 -c
    mv "$archive.partial" "$archive"
fi
cp "$archive" "$work/codex.tar.gz"
(cd "$work" && printf '%s  codex.tar.gz\n' "$checksum" | shasum -a 256 -c && tar -xzf codex.tar.gz "$codex" && mv "$codex" codex)
chmod 0755 "$work/codex"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -tags kubernetesqualification -o "$work/qualification.test" ./internal/kubeenvironment
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$work/adapter" ./cmd/dac-kubernetes-adapter
cp deploy/kubernetes/qualification/Dockerfile "$work/Dockerfile"
docker build --target workload --tag "$workload" "$work"
docker build --target sidecar --tag "$sidecar" "$work"

"$kind_bin" create cluster --name "$cluster" --kubeconfig "$KUBECONFIG" --wait 180s \
    --image kindest/node:v1.36.1@sha256:3489c7674813ba5d8b1a9977baea8a6e553784dab7b84759d1014dbd78f7ebd5
"$kind_bin" load docker-image --name "$cluster" "$workload" "$sidecar"
node="$cluster-control-plane"

# CRI resolves digest-pinned references. Register each local manifest with
# its digest as a second containerd name, with the bytes already on the node.
pin() {
    local ref="docker.io/library/$1"
    local digest
    digest=$(docker exec "$node" ctr -n k8s.io images ls | awk -v ref="$ref" '$1 == ref {print $3}')
    [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]
    local pinned="${ref%:*}@$digest"
    docker exec "$node" ctr -n k8s.io images tag "$ref" "$pinned" >&2
    printf '%s\n' "$pinned"
}
export KUBE_QUALIFICATION_WORKLOAD
export KUBE_QUALIFICATION_SIDECAR
KUBE_QUALIFICATION_WORKLOAD=$(pin "$workload")
KUBE_QUALIFICATION_SIDECAR=$(pin "$sidecar")

docker run -d --name "$proxy" --network kind --entrypoint /bin/sh "$workload" -ec \
    'mkdir -p /tmp/proxy; printf ready >/tmp/proxy/index.html; httpd -f -p 3128 -h /tmp/proxy & exec httpd -f -p 3129 -h /tmp/proxy'
proxy_ip=$(docker inspect "$proxy" --format '{{(index .NetworkSettings.Networks "kind").IPAddress}}')
if [[ ! "$proxy_ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
    ! docker exec "$proxy" curl --noproxy '*' -fsS --retry 5 --retry-connrefused --max-time 2 \
        http://127.0.0.1:3128/ http://127.0.0.1:3129/ >/dev/null; then
    docker logs "$proxy" >&2
    echo "qualification proxy did not start on the kind network" >&2
    exit 1
fi
export KUBE_QUALIFICATION_PROXY="$proxy_ip:3128"

kubectl create namespace dac-plane
kubectl apply -f deploy/kubernetes/environment-rbac.yaml
cat <<'YAML' | kubectl apply -f -
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: qualification
handler: runc
YAML

cat > "$work/tls.cnf" <<'CONF'
[req]
distinguished_name = dn
x509_extensions = extensions
prompt = no
[dn]
CN = *.dac-plane-environments.svc
[extensions]
subjectAltName = DNS:*.dac-plane-environments.svc
CONF
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -config "$work/tls.cnf" \
    -keyout "$work/tls.key" -out "$work/tls.crt"
kubectl -n dac-plane-environments create secret tls qualification-tls --cert="$work/tls.crt" --key="$work/tls.key"
export KUBE_QUALIFICATION_CERTIFICATE="$work/tls.crt"
go test -tags kubernetesqualification -count=1 -v -run '^TestKindEnvironment$' ./internal/kubeenvironment
