# Dial the exec Service only once kube-proxy routes it

Tracker: [#248](https://github.com/dac-plane/dac-plane/issues/248). The dial's phases and the fuller failure dump landed
in [#249](https://github.com/dac-plane/dac-plane/pull/249); this finds and fixes the cause.

1. Reproduce the hang in a disposable kind cluster: dial a Service while its first endpoint becomes ready. Verify that a
   dial can hang while later ones connect, and that connection tracking holds it untranslated.
2. Rule out the other suspect: repeat with the adapter's network policies, and with a fresh client pod against a Service
   that has settled.
3. In the qualification, wait for kube-proxy's translation rule for the Service, then dial once. Remove the retry on a
   refused connection. Verify that no dial is refused or hangs once the rule exists.
4. Run the whole qualification repeatedly.

Out of scope: when the Kubernetes environment adapter reports an environment as running.
