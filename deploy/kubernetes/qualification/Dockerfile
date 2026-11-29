FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS workload
RUN apk add --no-cache bash busybox-extras curl
COPY codex /usr/local/bin/codex
COPY qualification.test /usr/local/bin/qualification.test

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS sidecar
COPY adapter /dac-kubernetes-adapter
ENTRYPOINT ["/dac-kubernetes-adapter"]
