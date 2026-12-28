# Headstart: forked pods

A replica can start warm: annotate a Deployment's **pod template** with `vx-karpenter.dev/fork: "true"`. The first
replica that passes its `readinessProbe` is captured as a virtax point, memory and disk, and every replica of the same
template made after that is restored from the point instead of booting. It does not run its start-up again: what the
first one had loaded, computed or compiled is already there.

A pod is captured only within 10 minutes of its machine starting, and not if it was already Ready when `vx-kubelet`
restarted: one that has been serving holds data its copies must not be given. So a warm-up longer than that is never
captured.

```yaml
spec:
  template:
    metadata:
      annotations: {vx-karpenter.dev/fork: "true"}
    spec:
      nodeName: virtax
      tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
      containers:
        - name: app
          image: ...
          readinessProbe: {httpGet: {path: /ready, port: 8080}}  # says when it is warm
```

Events on the pods say what happened: `ForkPointReady`, `Forked`, `ForkRefused` (and why), `ForkFailed`. A pod that is
refused, or whose capture or restore fails, starts from its image as any pod does. A copy that has not been Ready
within 2 minutes (and its probe's initial delay) is made anew from the image, and its point is removed; one that has
been Ready once is left to its probes. That 2-minute watch is kept in `vx-kubelet`'s memory: **after a restart of
`vx-kubelet`, a copy that was not yet Ready is not remade.** It stays unready (a `livenessProbe` still replaces it);
delete the pod.

**Whose memory a pod gets.** Only pods in the same namespace, controlled by the same ReplicaSet, whose machines would be
made the same: image, command, arguments, directory, resources and every resolved environment value (a rotated Secret
makes a new point). The pod's word for its ReplicaSet is not taken: `vx-kubelet` reads it, and requires `apps/v1`, the
same UID, labels its selector matches, and the `serviceAccountName` of its template. Points are labelled with the
cluster's UID, and are removed once their ReplicaSet has no pods.

**Who may ask for it.** A point has the first pod's memory, so `deploy/install.yaml` adds a
ValidatingAdmissionPolicy, `vx-karpenter-fork`: a pod annotated `vx-karpenter.dev/fork: "true"` can be made, or have the
annotation added, only by the ReplicaSet controller (`system:serviceaccount:kube-system:replicaset-controller`, or
`system:kube-controller-manager`, its names on k3s). Without it, anyone who may create pods in a namespace could copy a
ReplicaSet's labels and template, name it as owner, and be given a replica's memory. It was checked against a
kube-apiserver and controller-manager 1.37.4 run without nodes; `e2e/fork.sh` tries a forged pod too, and that step passed
on virtax (run 51788550432). An annotated pod whose controller is something else (a Job, a StatefulSet) is let through and,
as before, never forked; one with no controller is refused.

**What it does not protect.** Whoever may create or change the Deployment or ReplicaSet, or `kubectl exec` into a
replica, can read what a replica holds. The policy does nothing where it is not applied, or for a user who may change or
delete it, or who may act as the controller (impersonation, its service account's token). On a cluster whose controller
has another name, forked Deployments get no pods until the policy names it. Do not use forking for memory that must not
be copied.

**Refused**, as a copy would not be right: pods not of a ReplicaSet; `restartPolicy` other than Always; volumes and
claims; no `readinessProbe`; downward API variables that differ between replicas (`metadata.name`, `metadata.uid`,
`status.podIP`, labels, annotations).

**What a copy is, and is not.** It has its own machine, IP address, host name and disk, its clock is set, and the
kernel's random generator is reseeded. Everything in memory is the first pod's:

- environment variables, `HOSTNAME` among them, the Services' variables, and anything the program read once at start
  (its host name, its IP address, an instance id);
- random state the program keeps itself (a seeded PRNG, a userspace TLS library's generator, a counter for ids): copies
  go on alike. Measured ([`e2e/random.sh`](../e2e/random.sh)): in 4 copies of one point, the kernel (`os.urandom`,
  `uuid4`) gave 4 different values, while OpenSSL's `RAND_bytes` and Python's `random` gave the same value in all 4.
  Draw from the kernel (`getrandom`, `crypto/rand`) where it matters, or reseed with an after-fork command (below).
  What is drawn in the first instants of a copy may come before the kernel's reseed;
- open connections, which are dead in the copy, as it has another address: the program must reconnect;
- leases, locks, registrations and queue subscriptions the first pod held. A program that registers itself once must
  not be forked;
- whatever requests the first pod had served before the capture, which is made as soon as it is Ready;
- the logs: `kubectl logs` on a copy begins with the first pod's lines up to the capture.

### An after-fork command

`vx-karpenter.dev/after-fork` on the pod template names a command that `vx-kubelet` runs
with `/bin/sh -c` in each copy, once its readiness probe passes and before the copy is Ready. A program that keeps
random state of its own can reseed there, for instance on a signal:

```yaml
metadata:
  annotations:
    vx-karpenter.dev/fork: "true"
    vx-karpenter.dev/after-fork: "kill -USR2 1"   # the program reseeds its PRNG and OpenSSL on SIGUSR2
```

Until the command exits 0 the copy is not Ready; it is run again at each passing probe, and `AfterForkFailed` is said
once. A copy that is never Ready is made anew from its image, as above. `AfterForkRan` says it passed. It is not run in
the pod that was captured, the image needs `/bin/sh`, and it is one call to virtax of at most 30 s. `e2e/random.sh`
runs such a command in each copy and checks that OpenSSL and Python's `random` then differ in all 4.

The first pod stands still for a moment while it is captured. The image is the point's: a tag that has moved since is
not pulled until the template changes (`kubectl rollout restart` changes it). Replicas made before the point is there
boot from the image. `cmd/vx-warm` is a demo that builds an in-memory index before it is Ready, and `e2e/fork.sh`
starts it once and forks three more, then forks a burst
and starts as many cold, reading the host's memory around each: see [Tests and numbers](tested.md).
