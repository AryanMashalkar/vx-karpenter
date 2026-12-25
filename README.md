# vx-karpenter

**Kubernetes replicas forked from a running, warmed-up pod on [virtax](https://docs.virtax.dev): they do not start up again.**

| Adding 4 replicas to 1 running | Forked | Cold |
|---|---|---|
| All 4 Ready after the scale | **2.24 s** | 220.69 s |
| Host memory the 4 took | **71 MiB** (18 a replica) | 1542 MiB (386 a replica) |
| A sleeping pod, request to answer | **1.08 s** | |

Measured by [`e2e/fork.sh`](e2e/fork.sh), [run 51770502005](results/fork-2026-12-25.txt), 25 December 2026, under these
conditions: **one-server virtax on a GitHub runner** (8 GB), **4 replicas**, **a demo app** ([`vx-warm`](cmd/vx-warm),
which builds a search index in memory before it is Ready). The four cold replicas start at once and share that one
server's CPU; one cold start alone took 55.51 s, and the first replica is cold either way. Memory is the fall in the
host's available memory; the first replica of each, and the point, are not counted. One run, not an average.

![The console's race: forked replicas Ready in 2.24 s against 220.69 s cold, and 71 MiB of host memory against 1542 MiB](docs/race.jpg)

## Try it

```sh
# 1. No cluster: open web/dist/replay.html from a checkout in a browser, and press "Play the tour".
kubectl apply -f deploy/install.yaml -f deploy/storage.yaml   # 2. on k3s on virtax, after the secret in "Quickstart"
# 3. In a Deployment's pod template: annotation vx-karpenter.dev/fork: "true", nodeName: virtax, its toleration,
#    and a readinessProbe that says when the app is warm (the YAML is under "Forked pods").
kubectl scale deployment NAME --replicas 5                    # 4. once the first is Ready and has its point
kubectl get events --field-selector reason=Forked             # 5. the replicas that were restored, not started
```

## Why Kubernetes can't do this

A new replica is always started from its image: it boots, loads, computes and compiles everything its siblings already
have in memory, and pays for that memory again. Kubernetes can have the kubelet write a container's checkpoint to a
file, for debugging, but it has nothing that makes a Deployment's replicas from one. virtax captures a whole running
machine, memory and disk, as a *point*, and makes new machines that carry on from there, sharing what they do not
change. Here each pod is a virtax machine, so a replica can be a copy of a warm one. The same lets an idle pod be
hibernated and woken by the next request, while Kubernetes still shows it `Ready`.

**Know before you use it** (details under [Forked pods](#forked-pods) and [Limits](#limits)):

- **A clone has the first pod's memory, secrets included.** Keys, tokens and seeded random state are copied.
- **Security:** anyone who may create pods in a namespace can claim one of its ReplicaSets as owner, repeat its spec,
  and be given a copy of a replica's memory. Do not use forking where that is not acceptable.
- x86-64 and k3s only, and run on a one-server virtax cluster only. It is off unless a pod asks for it.

## The rest of the repository

Kubernetes capacity from virtax machines, in two parts that can be used apart or together:

- **`vx-kubelet`**: a virtual node on which every pod is a virtax machine of its own, booted from the pod's OCI image,
  with `kubectl logs` and `exec`, ClusterIP Services, volumes and load balancers. Forked and sleeping pods are its.
- **`vx-karpenter`**: a [Karpenter](https://karpenter.sh) provider. A new node is not booted: it is restored from a
  point, a snapshot of a node that has joined once, has its images, and is waiting to be told who it is.

Built during the virtax holiday hackathon (21 December 2026 to 2 January 2027). The cluster is k3s whose nodes are
virtax machines on one virtax network (`server` in `e2e/lib.sh` shows how the tests make one).

## Architecture

```mermaid
flowchart LR
  subgraph cluster["k3s cluster: machines on one virtax network"]
    api[API server]
    kp[vx-karpenter]
    vk[vx-kubelet<br/>node 'virtax']
    relay[vx-relay<br/>host network]
    node[node restored<br/>from the point]
  end
  subgraph virtax["virtax"]
    vapi[API]
    point[(point: memory and disks<br/>of a waiting node)]
    pod[pod machine<br/>with vx-mesh agent]
  end
  kp -- "pending pods, NodeClaims" --> api
  kp -- "copy boot disk, create machine,<br/>write join token" --> vapi
  point -. restored as .-> node
  node -- joins --> api
  vk -- "watches pods on node 'virtax'" --> api
  vk -- "machines, disks, public ports,<br/>exec, files" --> vapi
  vapi --> pod
  pod -- "TCP and DNS to Services" --> relay
  relay -- "kube-proxy" --> svc[ClusterIP Services]
```

## Why it needs virtax

- **Points.** virtax captures a running machine's memory and disks, and makes new machines that carry on from there.
  A restored node does not boot, start a kernel or pull the images it already had.
- **Machines from OCI images** with their own kernels, so a pod can be a machine.
- **One API** for machines, disks, public ports, and running commands and writing files in a machine. The last two are
  how a new node is handed its join token and how `kubectl exec` works.

## Quickstart

The image holds both programs. It is published as `ghcr.io/aryanmashalkar/vx-kubelet` once this repository is public;
until then, build it and push it where your cluster can pull it.

```sh
docker build -t REGISTRY/vx-kubelet . && docker push REGISTRY/vx-kubelet
sed -i 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|REGISTRY/vx-kubelet|' deploy/install.yaml deploy/karpenter.yaml
kubectl create namespace vx-system
kubectl create secret generic virtax -n vx-system --from-literal=api=https://NAME --from-literal=key=API_KEY \
  --from-literal=network=NETWORK_ID --from-file=ca=ca.pem
```

`NETWORK_ID` is the virtax network the cluster's nodes are on. `api` must be reachable from pods: `https://NAME` (port
443, set up with `[cluster.api]` in virtax's `cluster.toml`), or `HOST:7400` (plaintext) where that is reachable. Leave
out `ca` unless virtax's own CA signed the certificate. Add `--from-literal=cluster=NAME` to set `CLUSTER_NAME`, the name
this cluster's machines, disks and ports carry on virtax; without it the UID of the `kube-system` namespace is used.

### 1. The autoscaler

```sh
go mod download
K=$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)
kubectl apply --server-side -f "$K/pkg/apis/crds/" -f deploy/virtaxnodeclass.yaml
kubectl apply -f deploy/karpenter.yaml

# The point. Needs a kubeconfig that may manage nodes, pods and kube-system's secrets.
export VIRTAX_API=HOST:7400 VIRTAX_API_KEY=API_KEY     # VIRTAX_CA="$(cat ca.pem)": the text, not the path
POINT=$(go run ./cmd/vx-karpenter point --network NETWORK_ID --image docker.io/library/nginx:1.29)

sed "s/POINT/$POINT/; s/NETWORK/NETWORK_ID/" deploy/example.yaml | kubectl apply -f -
kubectl get virtaxnodeclasses      # READY True
```

`vx-karpenter point` makes a template machine, joins it to the cluster with a bootstrap token, pulls each `--image`,
stops k3s and wipes the node's identity and what any pod left (containers, volumes, logs, local-path volumes; the
template joins tainted `karpenter.vx-karpenter.dev/template:NoSchedule`, so that other work does not come to it), deletes the node, revokes the token, and captures only once the API server
refuses that token. It prints the point's id. `--cpus` (2) and `--memory` (2Gi) are the size of every node made from
it; `--help` lists the rest. The template machine (`vx-point-…`) is left stopped; remove it when you like.

A `VirtaxNodeClass` is Ready only while its point exists, is ready and has a boot disk, and its network exists
(`kubectl describe` says which is wrong); Karpenter makes no nodes from a class that is not Ready. Pointing a class at
a new point replaces the nodes made from the old one.

### 2. Pods as machines

```sh
kubectl apply -f deploy/install.yaml -f deploy/storage.yaml
```

On k3s, start the server with `--egress-selector-mode=disabled`, or `kubectl logs` and `kubectl exec` answer 502.
Schedule a pod there with `nodeName: virtax` (or a matching selector) and a toleration of
`virtual-kubelet.io/provider`. A StorageClass `virtax` makes volume claims into virtax disks; a Service of type
LoadBalancer (with no class, or `vx-karpenter.dev/virtax`) gets a virtax public port that sends to its NodePort.

#### Probes

`readinessProbe` and `livenessProbe` work with `exec`, `httpGet` and `tcpSocket`, with their delays, periods, timeouts
and thresholds. `httpGet` and `tcpSocket` go to the pod's address inside its machine through virtax's API, so
`vx-kubelet` needs no route to it. `startupProbe`, `grpc` and a probe's `host` are refused: the pod is Failed,
`Unsupported`, with a message saying which.

A failed liveness probe removes the machine and makes another from the image, as a new container would be: a fresh file
system, the same volumes, possibly another address. `restartCount` and the last state say so, and repeated failures wait
longer each time (up to 5 minutes). A pod with `restartPolicy: Never` is Failed instead. While virtax's API cannot be
reached, probe failures are not acted on. `restartCount` counts only these restarts: a program that ends by itself is
restarted by virtax inside its machine, which does not say so.

#### Restarting `vx-kubelet`

At start it takes up its pods from the API server and from virtax, so running pods are not created again and keep their
Ready state. A pod whose machine is missing for a minute is Failed (`MachineLost`); its machine, should it come back, is
left until the pod is deleted.

#### Forked pods

A replica can start warm: annotate a Deployment's **pod template** with `vx-karpenter.dev/fork: "true"`. The first
replica that passes its `readinessProbe` is captured as a virtax point, memory and disk, and every replica of the same
template made after that is restored from the point instead of booting. It does not run its start-up again: what the
first one had loaded, computed or compiled is already there. Kubernetes cannot do this by itself.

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
refused, or whose capture or restore fails, starts from its image as any pod does. A copy that is not Ready within 2
minutes is made anew from the image, and its point is removed.

**Whose memory a pod gets.** Only pods in the same namespace, controlled by the same ReplicaSet, whose machines would be
made the same: image, command, arguments, directory, resources and every resolved environment value (a rotated Secret
makes a new point). Points are labelled with the cluster's UID, and are removed once their ReplicaSet has no pods.
Anyone who may create pods in a namespace can claim one of its ReplicaSets as owner, repeat its spec, and be given a
copy of a replica's memory. Do not use forking where that is not acceptable.

**Refused**, as a copy would not be right: pods not of a ReplicaSet; `restartPolicy` other than Always; volumes and
claims; no `readinessProbe`; downward API variables that differ between replicas (`metadata.name`, `metadata.uid`,
`status.podIP`, labels, annotations).

**What a copy is, and is not.** It has its own machine, IP address, host name and disk, its clock is set, and the
kernel's random generator is reseeded. Everything in memory is the first pod's:

- environment variables, `HOSTNAME` among them, the Services' variables, and anything the program read once at start
  (its host name, its IP address, an instance id);
- random state the program keeps itself (a seeded PRNG, a userspace TLS library's generator, a counter for ids): copies
  go on alike. Draw from the kernel (`getrandom`, `crypto/rand`) after the start where it matters. What is drawn in the
  first instants of a copy may come before the reseed;
- open connections, which are dead in the copy, as it has another address: the program must reconnect;
- leases, locks, registrations and queue subscriptions the first pod held. A program that registers itself once must
  not be forked;
- whatever requests the first pod had served before the capture, which is made as soon as it is Ready;
- the logs: `kubectl logs` on a copy begins with the first pod's lines up to the capture.

The first pod stands still for a moment while it is captured. The image is the point's: a tag that has moved since is
not pulled until the template changes (`kubectl rollout restart` changes it). Replicas made before the point is there
boot from the image. `cmd/vx-warm` is a demo that builds an in-memory index before it is Ready, and `e2e/fork.sh`
starts it once and forks three more
(each Ready 1.61 to 1.96 s after the scale). It then forks a burst of 4 replicas and starts as many cold, reading the
host's memory around each, and puts pods to sleep and wakes them: the numbers at the top, from
[`results/fork-2026-12-25.txt`](results/fork-2026-12-25.txt).

#### Sleeping pods

A pod annotated `vx-karpenter.dev/sleep-after: "30s"` (at least 5s) is hibernated once nothing has been sent to it for
that long, and woken by what is sent to it next. It needs `kubectl apply -f deploy/sleep.yaml`.

While it sleeps its machine holds no memory and no processor on any server. The pod stays `Running` and `Ready`, so it
stays among its Service's endpoints, and it is not probed. Events: `Hibernated`, `Woken`, `HibernateFailed`,
`WakeFailed`.

virtax wakes a machine by itself only for a public host name of its ingress, not for traffic on a virtual network. So a
DaemonSet, `vx-watch`, counts on every real node (with nftables) what is sent to those pods' addresses, after
kube-proxy has picked one, and `vx-kubelet` wakes the pod. The sender's first packet is lost and sent again by its
TCP: the first request is slower, not refused. Without a watcher on every Ready real node nothing is put to sleep, and
pods already asleep are woken.

- Only what passes a real node is seen. That is all traffic through a Service, from anywhere in the cluster. A pod
  machine that connects straight to another's pod IP does not pass one: it neither wakes the pod nor keeps it awake.
- Anything sent to the pod counts, health checkers and metrics scrapers too: a scraped pod never sleeps. Work the pod
  does without being sent anything (a timer, a queue it polls while the answers pass no real node) is not seen.
- Only `restartPolicy: Always`.

### How pod machines reach Services (`vx-mesh`)

A pod machine has no kube-proxy. `vx-kubelet` writes a small agent into each one. The agent redirects the machine's
TCP connections to Service addresses, and its DNS queries to the cluster's name server, to `vx-relay`, a pod on a real
node, where kube-proxy does the rest. It sets the machine's `/etc/resolv.conf`, so `name`, `name.namespace` and the
full name resolve.

- **TCP and DNS only.** Other UDP to a Service does not get there, and neither do connections to the pod addresses of
  ordinary nodes (so headless Services over such pods do not work).
- `SERVICE_CIDR` in `deploy/install.yaml`, and the relay's `-services`, must be your cluster's Service range (k3s:
  `10.43.0.0/16`, the default; kubeadm: `10.96.0.0/12`).
- The relay listens on its node's internal address, port 15002, dials only Service addresses, and asks for a token
  derived from the virtax API key. It is given the token, never the key. The connection is not encrypted.

## The console (`vx-console`)

A web page that shows the cluster as a 3D world: the point as a crystal, nodes restored from it flying out and thawing
as they join, pods on them, pod machines in a ring of their own, Services sending to their pods, and each restore timed
step by step. It can scale the demo deployment, start a pod as a machine, delete a pod, read logs and run commands.

```sh
kubectl apply -f deploy/console.yaml
kubectl logs -n vx-system deploy/vx-console            # the address, with this run's token
kubectl port-forward -n vx-system deploy/vx-console 8484:8484
# or, from a checkout with a kubeconfig:  go run ./cmd/vx-console
```

Keys: arrows choose, `+` `-` scale, `M` new machine, `L` logs, `E` command, `X X` delete, `T` tour, `C` camera, `V` flat
board (also what is shown where there is no WebGL), `?` all of them. With reduced motion set, nothing flies.

**The race.** The replay's tour opens with cold replicas against forked ones, their memory, and a sleeping pod woken
(`?race` shows that alone). Its numbers are read from `results/fork-2026-12-25.txt` into `web/src/race-data.json` at
every build; the clock runs in real time for 3 s and then 40× faster, and says so. The flight and the glow are
illustration. The tour that follows is a separate run.

**Replay.** `?replay` plays a recording with a guided tour; `web/dist/replay.html` is the same in one file that opens
without a server. Record one from a running console, then build it in:

```sh
VX_CONSOLE_TOKEN=TOKEN go run ./cmd/vx-console record -out run.jsonl        # Ctrl-C to end
cd web && npm ci && node build.mjs --data ../run.jsonl                      # dist/replay.html
```

The recording committed here, `web/recording/run-2026-12-25.jsonl`, is a real run of `e2e/console.sh` on the
one-server virtax cluster on a GitHub runner, 25 December 2026 (UTC). `web/sample/` holds an invented one, used by
the tests and labelled SAMPLE on screen.

What the times are: from the NodeClaim's creation to each of its conditions, and to its Node being Ready (earlier than
the claim's own Ready), as the console saw them by reading the cluster twice a second; for what existed before it started, the API's own times, to the second (marked `≈`). The flight,
the thaw and the lights along Services are illustration, not measurement.

**Safety.** It listens on loopback only unless told `-allow-remote`; everything under `/api/` needs a random token made
at each start; requests from other pages and other host names are refused; it holds no virtax key. Actions reach only
the namespace `vx-demo` (`deploy/console.yaml` gives it no more), at most 4 replicas and 6 pod machines, with images
named at start. Whoever has the token can run commands in that namespace's pods.

The page is built from `web/src` into `web/dist`, which is committed: `cd web && npm ci && npm test && npm run build`.

## What was tested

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

On 25 December `e2e/fork.sh` ran and passed: forked replicas, a burst forked and cold with the host's memory read, and
pods hibernated after 20 s idle and woken by a request to their Service ([output](results/fork-2026-12-25.txt)).

`e2e/pods.sh` (pods as machines: job exit codes, a LoadBalancer, a volume read by a second pod, machines and disks
removed) passed too. All four last passed together on that day, with probes, restart recovery and the template's wipe
in them. Changes made since then to what a pod may ask for, to `$(VAR)` in commands, to the grace a deleted pod has and
to the labels of public ports have unit tests only.

### Numbers

From [`killtest/results-2026-12-24.txt`](killtest/results-2026-12-24.txt), k3s v1.37.4, seconds from creating the machine:

| | Node Ready | Pod Running |
|---|---|---|
| Booted from a fresh disk, images to pull | 9.36 | 25.60 |
| Restored from a point (3 nodes) | 4.82 to 4.91 | 6.66 to 6.85 |

That baseline flatters the point, since it has to pull images. A later run of `killtest.sh` compared with a node booted
from a disk that already had them: Ready 6.7 to 7.2 s booted and 6.4 to 7.8 s restored; pod Running 20.1 to 20.3 s
booted and 8.5 to 9.8 s restored. So a point does not make a node Ready sooner than a prepared disk does; the
difference is in the first pod. Why the booted node took so long from Ready to a running pod was not found. That run's
output is not committed.

With everything installed in the cluster, from [`results/`](results/), one run each on 24 December:

- Autoscaler, 5 rounds: 2 pending pods to 2 Running on 2 new nodes, median 15.2 s (14.5 to 20.3 s). `vx-karpenter
  point` made the point in 35 s.
- Pods as machines: a Service called by name 1.9 s after the pod was Running; Ready 0.6 s after a readiness probe
  could pass; a machine failing its liveness probe made anew after 6.9 s; `vx-kubelet` restarted with a running pod
  staying Ready.

## Limits

Both parts:

- x86-64 and k3s only; run on a one-server virtax cluster only.
- Two clusters on one virtax account should not be given the same `CLUSTER_NAME`. Pod machines, boot disks and public
  ports are still told apart by the `kube-system` UID; nodes' machines and volume disks are not.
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
- `kubectl attach`, `kubectl port-forward` and pod metrics are not built.
- virtax does not report how a machine's program ended, so a job's command is run by `/bin/sh`, which keeps the exit
  code (and hands SIGTERM on). A job that gives no command, or whose image has no shell, is reported Failed
  (ExitCodeUnknown).
- LoadBalancers need the cluster's nodes to be virtax machines; TCP only. A Service is published on its own port when
  the virtax range gives it out, otherwise on its NodePort's number. The public port was checked from a machine of the
  cluster, not from a second computer.
- **Every pod machine can read the relay's token** (it is in the agent's environment, and root in the machine can read
  it). It is one token for all pods, so any pod machine, and anyone who takes it from one, can connect through the relay
  to any Service address. Do not count on NetworkPolicy to stop it, and do not run untrusted images on the virtual node.
- The logs of finished pods are kept in `vx-kubelet`'s memory: a restart of it loses them.
- `vx-kubelet` can read the cluster's Secrets and ConfigMaps, to fill pods' environments.

## Upgrading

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

## Layout

`cmd/` the four programs and the demo `vx-warm`; `web/` the console's page; `internal/console` its server; `internal/provider` Karpenter's CloudProvider; `internal/point` making a point;
`internal/nodeclass` the class's status; `internal/pods`, `internal/mesh`, `internal/lb`, `internal/csi` the second
part; `internal/virtax` the virtax calls; `deploy/` manifests. `proto/` holds virtax's API definitions (Apache-2.0, see
`proto/LICENSE`); `hack/gen.sh` generates `internal/pb` from them.

## License

Apache-2.0, see [`LICENSE`](LICENSE).
