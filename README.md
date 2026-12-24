# vx-karpenter

A Karpenter provider for virtax: Kubernetes nodes are restored from a point, a snapshot of a node that waits to join.
Built during the virtax holiday hackathon (21 December 2026 to 2 January 2027).

## What has been run

One GitHub-hosted runner with a one-server virtax cluster, 24 December 2026.

End to end (`e2e/e2e.sh`, 5 rounds in one run):

- 2 pending pods to 2 Running on 2 new nodes: median **14.5 s**, fastest 13.6 s, slowest 15.7 s.
- Scaled to 0: both nodes and their machines removed after 56 to 66 s.

One node at a time (`killtest/`, 3 of each in one run), against a node booted from a disk that already has the images:

| | Prepared disk, booted | Restored from a point |
|---|---|---|
| Node Ready | 6.7 to 7.2 s | 6.4 to 7.8 s |
| Pod Running | 20.1 to 20.3 s | 8.5 to 9.8 s |

Restoring does not make a node Ready sooner than a prepared disk does; the difference is in the first pod.
Why the booted node takes 13 s from Ready to a running pod has not been found yet, so treat that row with care.

## Join tokens

The point holds no working token. It is made with a bootstrap token that is revoked before the capture,
and each new node is handed its own, which expires after 10 minutes.

## Not done yet

- The controller has only been run outside the cluster; there is no in-cluster install.
- Making the point is a script's steps (`e2e/e2e.sh`), not a command of its own.
- One node shape per point. x86-64 only.

## Layout

`internal/provider` is Karpenter's CloudProvider, `internal/virtax` the virtax calls, `deploy/` the node class and an example.
`proto/` holds virtax's API definitions (Apache-2.0, see `proto/LICENSE`); `hack/gen.sh` generates `internal/pb` from them.

## Pods as virtax machines (`cmd/vx-kubelet`)

A virtual kubelet: a node named `virtax` on which every pod is a virtax machine booted from its OCI image. The same
program gives Services of type LoadBalancer a public port of virtax (which sends to the Service's NodePort on a node),
and is a CSI driver whose volumes are virtax disks.

End to end on a one-server virtax cluster on a GitHub runner, 24 December 2026, one run (`e2e/pods.sh`):

| What | Result |
|---|---|
| nginx pod Running, image not yet on the cluster | 15.3 s |
| second nginx pod, image already there | 2.2 s |
| reached by a cluster node, and through a ClusterIP Service | yes |
| command, args, env and exit code of a job | carried over |
| LoadBalancer on port 8080 answering (asked from a machine) | 1.2 s |
| volume claim bound to a new virtax disk | 1.5 s |
| a second pod reads what the first wrote to the volume | yes |
| pods deleted, machines and disks removed | 30.6 s |

### Limits

- One container a pod; no init containers or probes. The only volumes are claims (ReadWriteOnce, whole, writable).
- Volumes are mounted in pod machines only, not in pods of ordinary nodes; no snapshots or resizing.
- `kubectl logs` needs the program to run where the API server can reach it (not done yet); `kubectl exec` is not built.
- virtax does not report how a machine's program ended, so a job's command is run by `/bin/sh`, which keeps the
  exit code. A job that gives no command, or whose image has no shell, is reported Failed (ExitCodeUnknown).
- Pods cannot reach ClusterIP Services: there is no kube-proxy inside their machines.
- A Service is published on its own port when the cluster's port range gives it out, otherwise on its NodePort's
  number. The public port was checked from a machine of the cluster, not from a second computer.
