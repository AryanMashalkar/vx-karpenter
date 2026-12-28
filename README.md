# Headstart: new Kubernetes replicas start warm

## Your app takes minutes to start. Now copy it in seconds.

An AI speech server takes **2 minutes or more** to give its first answer. A copy of one that is already running takes
**about 5 seconds**. Headstart starts the first replica the slow way, then copies it, warm memory and all, on k3s on
[virtax](https://docs.virtax.dev). The app is not changed. (Code name in this repository: `vx-karpenter`.)

![Time-lapse of the replay's race: the forked AI server has answered in 10.17 s while the cold one runs on to 249.79 s](docs/race.webp)

*Time-lapse drawn from the measured times. The flight and glow are illustration.*

| From `kubectl scale` to the first answer (median of 3) | Cold | **Forked** |
|---|---|---|
| [Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI), AI text-to-speech on CPU | 127.52 s | **4.61 s** |
| Spring PetClinic REST, a JVM service | 21.31 s | **1.4 s** |

Public images, run unmodified, already fetched, on a one-server virtax cluster on a GitHub runner, 28 December
([output](results/fork-2026-12-28-run52256747513.txt), [the run](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52256747513),
[the script](e2e/fork.sh)). Runners differ: on 25 December, a slower one gave the AI server 249.79 s cold and 10.17 s
forked ([output](results/ai-2026-12-25-run51812761646.txt)). The picture above is drawn from that run.

A hibernated AI server answered a request through its Service in **4.08 s** (median of 3, same run).

**Rerun it yourself:** [fork this repository](https://github.com/AryanMashalkar/vx-karpenter/fork), turn on Actions in
your copy, then press "Run workflow" on `fork` (the table above), `scale-ai` or `scale` (the traffic spike). Each builds
a one-server virtax cluster on a GitHub runner. No secrets are needed, and your times will differ with the runner.

**How it works**

1. Annotate a Deployment's pod template `vx-karpenter.dev/fork: "true"`.
2. The first replica to pass its `readinessProbe` is captured, memory and disk, as a virtax point.
3. Replicas made after that are restored from the point. They carry on where it was instead of starting up.

## A traffic spike

A sudden load, with a HorizontalPodAutoscaler. Once the autoscaler asks for another replica, it is Ready after:

| | Forked | Cold |
|---|---|---|
| AI speech server ([run](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52260827215), [output](results/scale-ai-2026-12-28-run52260827215.txt)) | **1.25 s** | 35.26 s |
| Demo app ([run](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52258693966), [output](results/scale-2026-12-28-run52258693966.txt)) | **1.26 s** | 61.60 s |

The autoscaler took about 15 s to notice the load in every case. One run each, on a one-server cluster on a GitHub
runner. For this, pods of the virtual node report their CPU and memory to `metrics-server`.

See it without a cluster: from a checkout, open `web/dist/replay.html` (the race) or `web/spike.html` (the spike) and press "Play".

## More measurements

The demo app of this repository, Ready after the scale: **1.72 s forked, 56.82 s cold**.

Second, a burst of 4 more replicas at once (one run). The cold figure is **four CPU-bound warm-ups sharing one
server**, not what one cold start takes:

| 4 more replicas | Forked | Cold |
|---|---|---|
| All Ready | 2.80 s | 221.42 s |
| Host memory they took, after 200 queries each ([later run](results/fork-2026-12-25-run51788550432.txt)) | 265 MiB (66 a replica) | 1558 MiB (389 a replica) |
| Host memory they took, right after, idle (49 to 100 MiB forked over 5 runs) | 58 MiB (14 a replica) | 1537 MiB (384 a replica) |

A sleeping pod answered a request through its Service in **1.03 s** (awake: under 0.01 s, median of 5).

Measured by [`e2e/fork.sh`](e2e/fork.sh), [run 51784570124](results/fork-2026-12-25-run51784570124.txt), 25 December 2026, on a **one-server virtax cluster
on a GitHub runner** (8 GB). The demo app ([`vx-warm`](cmd/vx-warm)) builds a search index in memory before it is Ready.
PetClinic's copy gave the same list of 6 vets as the pod it was forked from. The memory figure is for the demo app: the fall in the host's available memory while the
replicas are idle; a copy takes more as it writes to the memory it shares: after 200 queries each, the 4 copies had
taken 265 MiB and 4 cold replicas 1558 MiB ([a later run](results/fork-2026-12-25-run51788550432.txt)). It excludes the point itself (a point of one
such replica grew the host's disk use by 57 MiB; its effect on available memory was too small to read) and the first
replica of each.

## And we changed virtax itself

virtax waits for all of a machine's memory before it runs it. [Our patch](virtax-change/README.md) runs it while the
memory is still arriving:

| A machine holding 2 GB | Stock virtax | **Changed** |
|---|---|---|
| Wake from hibernation to first command | 11.87 s | **1.45 s** |
| Start from a point to first command | 11.57 s | **1.39 s** |

Measured on a one-server cluster on a GitHub runner; all memory checksums matched. It is experimental, and hibernating
right after a wake gets slower (36 s). It does not make the forks above faster on one server. The numbers above this
section are from stock virtax. [Details, limits and licence](virtax-change/README.md).

## Try it

```sh
kubectl apply -f deploy/install.yaml -f deploy/storage.yaml   # on k3s on virtax, after the secret in "Quickstart"
# In a Deployment's pod template: annotation vx-karpenter.dev/fork: "true", nodeName: virtax, its toleration,
#    and a readinessProbe that says when the app is warm (below).
kubectl scale deployment NAME --replicas 5                    # once the first is Ready and has its point
kubectl get events --field-selector reason=Forked             # the replicas that were restored, not started
```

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

## What upstream Kubernetes does not do

In upstream Kubernetes a new replica is started from its image, redoes its siblings' work and pays for that memory
again. The kubelet can
[write a container's checkpoint](https://kubernetes.io/docs/reference/node/kubelet-checkpoint-api) to a file, for
forensics, and a pod-level checkpoint and restore is an [alpha proposal](https://www.kubernetes.dev/resources/keps/5823/);
a Deployment does not make its replicas from either. virtax captures a whole running machine, memory and disk, as a
*point*, and makes new machines that carry on from there, sharing what they do not change. Here each pod is a virtax
machine, so a replica can be a copy of a warm one.

Restoring warm processes is not new, and others do it on Kubernetes:

| | How | Against this |
|---|---|---|
| [GKE Pod snapshots](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/pod-snapshots) | new replicas restored from a snapshot of a GKE Sandbox pod | managed by Google, and handles GPUs on some machine types; GKE only |
| [NVIDIA Dynamo Snapshot](https://docs.nvidia.com/dynamo/digest/dynamo-snapshot-fast-startup) | CRIU and `cuda-checkpoint`, by a privileged agent | restores GPU inference workers, which this cannot |
| [zeropod](https://github.com/ctrox/zeropod) | a containerd shim: CRIU checkpoints an idle container, a connection restores it | the same idea as sleeping pods, on ordinary nodes; it says it restores in tens to hundreds of milliseconds, and it restores the one container, not copies of it |
| [CRaC](https://crac.org/about/about-crac/index.html) | a JDK checkpoints and restores a Java process | finer grained; needs a CRaC JDK and an application that closes its files and sockets |
| [Knative](https://knative.dev/docs/serving/request-flow) | scales to zero and holds requests until a new pod is ready | works on any cluster; the new pod cold-starts |

What is different here is only that the unit is a whole machine: the application is not changed and needs no
checkpoint support, and it runs on a cluster you operate. The price is that it needs virtax.

**Know before you use it** (details in [Forked pods](docs/forking.md) and [Limits](docs/limits.md)):

- **A clone has the first pod's memory, secrets included.** Keys, tokens and seeded random state are copied.
- **Security:** an admission policy in `deploy/install.yaml` lets only the ReplicaSet controller make pods that ask to
  be forked, so creating pods is not enough to be handed a replica's memory. Who may edit the Deployment, `exec` into a
  replica or change the policy still can read it. [What it covers](docs/forking.md).
- x86-64 and k3s only, and run on a one-server virtax cluster only. It is off unless a pod asks for it.

## The rest of the repository

Kubernetes capacity from virtax machines, in two parts that can be used apart or together:

- **`vx-kubelet`**: a virtual node on which every pod is a virtax machine of its own, booted from the pod's OCI image,
  with `kubectl logs` and `exec`, ClusterIP Services, volumes and load balancers. Forked and sleeping pods are its.
- **`vx-karpenter`**: a [Karpenter](https://karpenter.sh) provider. A new node is not booted: it is restored from a
  point, a snapshot of a node that has joined once, has its images, and is waiting to be told who it is.

| | |
|---|---|
| [Forked pods](docs/forking.md) | what is captured, what a copy is and is not, what is refused |
| [Sleeping pods](docs/sleeping.md) | `vx-karpenter.dev/sleep-after`: hibernate idle pods, wake them by a request |
| [Pods as machines](docs/pods.md) | install, probes, restarts, how Services are reached |
| [The autoscaler](docs/autoscaler.md) | `vx-karpenter`, its point and node class |
| [The console](docs/console.md) | the 3D view and its replay |
| [Tests and numbers](docs/tested.md) | what has run on real clusters, and what has not |
| [Limits](docs/limits.md) · [Upgrading](docs/upgrading.md) | |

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

**Points** capture a running machine's memory and disks, and new machines carry on from there: a restored node does not
boot or pull the images it had. **Machines from OCI images** have their own kernels, so a pod can be a machine. **One
API** covers machines, disks, public ports, and running commands and writing files in a machine, which is how a new node
gets its join token and how `kubectl exec` works.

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

Then [install pods as machines](docs/pods.md), or [the autoscaler](docs/autoscaler.md).

## Layout

`cmd/` the four programs and the demo `vx-warm`; `web/` the console's page; `internal/` the server, provider, pods and
virtax calls; `deploy/` manifests; `proto/` virtax's API definitions (see `proto/LICENSE`; `hack/gen.sh` generates from them).

## License

Apache-2.0, see [`LICENSE`](LICENSE).

The patch in [`virtax-change/`](virtax-change/README.md#licence) is under virtax's own licences, not Apache-2.0.
