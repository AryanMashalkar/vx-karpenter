# Headstart: tests and numbers

Unit tests: `go test ./internal/... ./cmd/...`, and `npm test` in `web/`.

**What has run:** `e2e/console.sh` (end of the e2e workflow) installs the console in a real cluster, scales the demo
up and down, starts a pod machine, runs a command in it and records the stream. The page's look and behaviour were
checked in headless Chromium with software rendering, so its frame rate on real graphics hardware is unmeasured.

On virtax, on GitHub-hosted runners, each with a one-server virtax cluster, on 24 December 2026 (UTC), these ran and
passed:

| Script (workflow) | What it showed |
|---|---|
| `killtest/killtest.sh` (killtest) | a k3s node restored from a point joins as a new node; three restores, three machine ids, pod network across nodes |
| `e2e/e2e.sh` (e2e) | `vx-karpenter point` makes the point, `vx-karpenter` runs inside the cluster from `deploy/karpenter.yaml`, the node class says whether it is Ready, nodes are added for pending pods and removed when empty |
| `e2e/install.sh` (install) | `vx-kubelet` installed from `deploy/`: logs, exec, a volume claim, a LoadBalancer, and Services called by name from a pod machine |

On 25 December `e2e/fork.sh` ran: forked replicas, one replica cold and forked three times over, a burst forked and
cold with the host's memory read, what a point costs, and pods hibernated after 20 s idle and woken by a request to
their Service. Run 51784570124, at commit 2e4cad3, passed all of that
([output](../results/fork-2026-12-25-run51784570124.txt)); it includes the changes to sleeping and forked pods (the
watch token, waking before a stop, the ReplicaSet check, when a pod is captured). Its last part, Spring PetClinic REST
from its public image, passed too: cold replica Ready after 37.81 s, forked after 2.72 s (one run each), and both gave
the same list of 6 vets. Earlier runs: [51770502005](../results/fork-2026-12-25.txt),
[51775833575](../results/fork-2026-12-25-fixed.txt),
[51779916678](../results/fork-2026-12-25-run51779916678.txt).

`e2e/pods.sh` (pods as machines: job exit codes, a LoadBalancer, a volume read by a second pod, machines and disks
removed), `e2e.sh` and `install.sh` passed again on 25 December on the current features. `killtest` last ran on
24 December. The mesh's two tests
that need a kernel were run in a network namespace (`unshare -n env MESH_NETNS=1 go test ./internal/mesh`).

On 25 December `e2e/fork.sh` also passed, on virtax, the step where a forged pod is refused and the step that sends
every new replica 200 queries of its index before the host's memory is read again
([run 51788550432](../results/fork-2026-12-25-run51788550432.txt)): 4 forked replicas were then using 265 MiB (66 a
replica) and 4 cold ones 1558 MiB (389 a replica). In that run PetClinic's last request timed out; its whole
comparison passed in run 51784570124.

**Latest:** on 25 December all five workflows (`install`, `e2e`, `pods`, `test`, `fork`) ran on the current features.
The first four passed, and every part of `fork` before PetClinic did.

**The AI speech server** (Kokoro-FastAPI, [run 51812761646](../results/ai-2026-12-25-run51812761646.txt)): forked, it
first answered in 10.17 s against 249.79 s cold (medians of 3). Put to sleep, it answered the first request that woke it
in 9.52 s; **the second sleep and wake failed** (`wget: error getting response`), and the cause is not found. With a 2 GiB
limit a second replica had no room on the 8 GB runner.

## Numbers: nodes and pods

From [`killtest/results-2026-12-24.txt`](../killtest/results-2026-12-24.txt), k3s v1.37.4, seconds from creating the machine:

| | Node Ready | Pod Running |
|---|---|---|
| Booted from a fresh disk, images to pull | 9.36 | 25.60 |
| Restored from a point (3 nodes) | 4.82 to 4.91 | 6.66 to 6.85 |

That baseline flatters the point, since it has to pull images. A later run of `killtest.sh` compared with a node booted
from a disk that already had them: Ready 6.7 to 7.2 s booted and 6.4 to 7.8 s restored; pod Running 20.1 to 20.3 s
booted and 8.5 to 9.8 s restored. So a point does not make a node Ready sooner than a prepared disk does; the
difference is in the first pod. Why the booted node took so long from Ready to a running pod was not found. That run's
output is not committed.

With everything installed in the cluster, from [`results/`](../results/), one run each on 24 December:

- Autoscaler, 5 rounds: 2 pending pods to 2 Running on 2 new nodes, median 15.2 s (14.5 to 20.3 s). `vx-karpenter
  point` made the point in 35 s.
- Pods as machines: a Service called by name 1.9 s after the pod was Running; Ready 0.6 s after a readiness probe
  could pass; a machine failing its liveness probe made anew after 6.9 s; `vx-kubelet` restarted with a running pod
  staying Ready.
