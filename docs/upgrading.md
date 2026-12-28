# Headstart: upgrading

- Apply `deploy/install.yaml` again for the admission policy `vx-karpenter-fork` (Kubernetes 1.30 or later). From then
  on only the ReplicaSet controller can make a pod annotated `vx-karpenter.dev/fork: "true"`: a bare pod with the
  annotation, which was never forked, is now refused.
- Apply `deploy/install.yaml` and `deploy/sleep.yaml` again, with the new image: `vx-kubelet` now reads ReplicaSets (a
  new RBAC rule; without it nothing is forked), and `vx-watch` takes its token from the Secret's `watch-token`.

- `CLUSTER_NAME` used to default to `default`. It now defaults to the UID of the `kube-system` namespace. An install
  made before this and without `CLUSTER_NAME` must set `CLUSTER_NAME=default` (`cluster=default` in the Secret) to keep
  managing what it made.
- Pod machines and boot disks now carry `cluster-uid`, and only those that do are collected. Ones made before are still
  served while their pods exist, and are removed when their pods are deleted through `vx-kubelet`; any already left
  behind must be removed by hand (`vx machine list`, `vx disk list`: label `vx-kubelet`, no `cluster-uid`).
- Probes used to be ignored. Now a failing readiness probe takes a pod out of its Services, a failing liveness probe
  replaces its machine, and a pod with a `startupProbe` or gRPC probe is refused. Check pods' probes before upgrading.
- Public ports now carry `cluster-uid`. One made before gets it when its Service is next looked at. One whose Service
  was deleted before that is no longer given back: find it with `vx port list` and release it by hand. An older
  `vx-kubelet` of the same `CLUSTER_NAME` does not look at the label, and still releases other clusters' ports.
- Pods with Secret or ConfigMap projections, or with the `securityContext` and lifecycle settings above, used to run
  without them and are now refused when their machine is to be made.
- A deleted pod used to have 10 seconds to stop. It now has its grace period, 30 seconds unless it says otherwise.
- Points made before may hold data of pods that ran on the template. Make new ones, point the node classes at them (the
  nodes are replaced), and remove the old points.
