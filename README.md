# vx-karpenter

A Karpenter provider for virtax: Kubernetes nodes are restored from a point, a snapshot of a node that waits to join.
Built during the virtax holiday hackathon (21 December 2026 to 2 January 2027).

## What has been run

On one GitHub-hosted runner with a one-server virtax cluster, 24 December 2026 (`e2e/e2e.sh`, 5 rounds in one run):

- 2 pending pods to 2 Running on 2 new nodes: median **17.0 s**, fastest 16.1 s, slowest 18.6 s.
- Scaled to 0: both nodes and their machines removed after 64 to 74 s.

The make-or-break test (`killtest/`) compares one node: Ready 4.9 s restored against 9.4 s cold.
The restored node already holds the pod's image and the cold one pulls it, so pod start times are not like for like.

## Not done yet

- The controller has only been run outside the cluster; there is no in-cluster install.
- Making the point is a script's steps (`e2e/e2e.sh`), not a command of its own.
- One node shape per point. x86-64 only.

## Layout

`internal/provider` is Karpenter's CloudProvider, `internal/virtax` the virtax calls, `deploy/` the node class and an example.
`proto/` holds virtax's API definitions (Apache-2.0, see `proto/LICENSE`); `hack/gen.sh` generates `internal/pb` from them.
