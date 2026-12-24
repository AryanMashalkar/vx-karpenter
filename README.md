# vx-karpenter

Kubernetes nodes restored from virtax points. Built during the virtax holiday hackathon (21 December 2026 to 2 January 2027).

State: the make-or-break test passes (`killtest/`, run by `.github/workflows/killtest.yml`). No autoscaler code yet.

| On one GitHub-hosted runner, 24 December 2026 | Cold node | Node restored from a point (3 forks) |
|---|---|---|
| Node Ready | 9.4 s | 4.8 to 4.9 s |
| Pod Running | 25.6 s | 6.7 to 6.9 s |

The pod figures are not like for like: the restored node already holds the pod's image, the cold node pulls it.
An earlier run measured the cold node at 12.7 s and 32.2 s.
