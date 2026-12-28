# Headstart: limits

Both parts:

- x86-64 and k3s only; run on a one-server virtax cluster only.
- Two clusters on one virtax account should not be given the same `CLUSTER_NAME`. Pod machines, boot disks and public
  ports are still told apart by the `kube-system` UID; nodes' machines and volume disks are not.
- A forked pod has the first replica's memory. Who is kept from it, and who is not, is in [Forked pods](forking.md).
- virtax places a copy by the memory it declares, not by the memory it shares. Forked replicas use much less host memory
  than cold ones, but a server holds no more of them: each needs room for its full memory limit.
- The programs hold a virtax API key. Machines are given unrestricted egress.

Autoscaler:

- A point holds the template's memory. Files that pods left are removed before the capture, but what was once in
  memory is not certainly gone. Do not give a point to someone who may not see the cluster's data.
- One node shape per point, so one per node class. No spot, zones or real prices.
- The point must be remade to change the k3s version or the images in it.
- Each new node's join token expires after 10 minutes but is not limited to one use.
- `vx-karpenter` may create Secrets in `kube-system` (that is how bootstrap tokens are made), which is a strong right.
- One replica. Node repair is Karpenter's alpha feature, off unless you turn it on.

Pods as machines:

- One container a pod; no init containers, `startupProbe` or gRPC probes. The only volumes are claims: ReadWriteOnce,
  whole, writable, mounted in pod machines only; no snapshots or resizing. Secret, ConfigMap, `emptyDir` and projected
  volumes are refused. The one exception is the service account volume Kubernetes adds by itself, which is left out: a
  pod machine has **no token for the API server**.
- Refused, as ignoring them would change how the pod runs: `runAsUser`, `runAsGroup`, `runAsNonRoot: true`, `fsGroup`,
  `supplementalGroups`, `sysctls`, `seLinuxOptions`, `readOnlyRootFilesystem: true`, `privileged: true`,
  `allowPrivilegeEscalation: false`, `capabilities`, `procMount`, `Localhost` seccomp and AppArmor profiles, and
  `postStart`, `preStop` and `stopSignal`. Charts that harden their pods set several of these. The `RuntimeDefault`
  seccomp and AppArmor profiles are accepted and not applied.
- A deleted pod's machine is asked to stop and has `terminationGracePeriodSeconds` (or the deletion's own grace, at
  least 1 second) before virtax ends it. `vx-kubelet` waits meanwhile, so many slow deletions delay others. A machine
  whose pod is no longer known gets virtax's 10 seconds.
- `kubectl attach` and `kubectl port-forward` are not built.
- Pod CPU and memory are read by running `cat` in the machine at each scrape: an image without it has no metrics. The
  memory figure includes the machine's own kernel. A token is accepted for `/metrics/resource` only.
- virtax does not report how a machine's program ended, so a job's command is run by `/bin/sh`, which keeps the exit
  code (and hands SIGTERM on). A job that gives no command, or whose image has no shell, is reported Failed
  (ExitCodeUnknown).
- LoadBalancers need the cluster's nodes to be virtax machines; TCP only. A Service is published on its own port when
  the virtax range gives it out, otherwise on its NodePort's number. The public port was checked from a machine of the
  cluster, not from a second computer.
- **Every pod machine can read the relay's token** (it is in the agent's environment, and root in the machine can read
  it). It is one token for all pods, so any pod machine, and anyone who takes it from one, can connect through the relay
  to any Service address. Do not count on NetworkPolicy to stop it, and do not run untrusted images on the virtual node.
  (The watchers take another token, which pod machines are not given.)
- The logs of finished pods are kept in `vx-kubelet`'s memory: a restart of it loses them.
- `vx-kubelet` can read the cluster's Secrets and ConfigMaps, to fill pods' environments.
