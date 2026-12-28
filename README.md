# Headstart: new Kubernetes replicas start warm

For teams whose replicas take minutes to warm up, such as AI model servers and JVM services: when traffic jumps, the
new replicas are still loading while the spike goes on.

Headstart starts the first replica the slow way, then **forks** it: later replicas are copies of the warm one, memory
and all, made from a [virtax](https://docs.virtax.dev) point. The app is not changed.

```
first replica (cold, once) --Ready--> point: its memory and disk --restore--> replica 2, 3, 4 ... (warm, in seconds)
```

| Median of 3 runs, on a one-server virtax cluster on a GitHub runner | Cold | **Forked** |
|---|---|---|
| [Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI) (AI text-to-speech on CPU): `kubectl scale` to first answer ([run](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52256747513), [output](results/fork-2026-12-28-run52256747513.txt)) | 127.52 s | **4.61 s** |
| [Spring PetClinic REST](https://github.com/spring-petclinic/spring-petclinic-rest) (JVM): `kubectl scale` to first answer (same run) | 21.31 s | **1.4 s** |
| Traffic spike, AI server: autoscaler asks, to the new replica Ready ([runs](#a-traffic-spike)) | 35.26 s | **1.45 s** |
| Traffic spike, demo app: autoscaler asks, to the new replica Ready ([runs](#a-traffic-spike)) | 61.60 s | **1.26 s** |

**We also changed virtax itself.** [Our patch](virtax-change/README.md) runs a machine while its memory is still
arriving: a 2 GB machine wakes to its first command in **1.45 s instead of 11.87 s** (median, 15 and 3 wakes,
[run](virtax-change/results/run51868195856.txt)). It does not speed up the forks above on one server.

**Found on the way:** copies of one point draw the same OpenSSL (`RAND_bytes`) and Python `random` values; only the
kernel's generator is reseeded. A new annotation, `vx-karpenter.dev/after-fork`, runs a command in each copy before it
is Ready so the app can reseed. With it, all 4 copies differ ([before](results/random-2026-12-28-run52300514262.txt),
[after](results/random-2026-12-28-run52315364419.txt), [how](docs/forking.md#an-after-fork-command)).

![Time-lapse of the replay's race: the forked AI server has answered in 10.17 s while the cold one runs on to 249.79 s](docs/race.webp)

*Time-lapse drawn from a slower runner's run of 25 December, one run: 249.79 s cold, 10.17 s forked
([output](results/ai-2026-12-25-run51812761646.txt)). The flight and glow are illustration.*

**Rerun it yourself:** [fork this repository](https://github.com/AryanMashalkar/vx-karpenter/fork), turn on Actions in
your copy, then press "Run workflow" on `fork` (the first two rows), `scale-ai` or `scale` (the spike). Each builds a
one-server virtax cluster on a GitHub runner. No secrets are needed. Runners differ, so your times will too.

**How it works**

1. Annotate a Deployment's pod template `vx-karpenter.dev/fork: "true"`.
2. The first replica to pass its `readinessProbe` is captured, memory and disk, as a virtax point.
3. Replicas made after that are restored from the point. They carry on where it was instead of starting up.

The repository is called `vx-karpenter` because it began as a [Karpenter](https://karpenter.sh) provider for virtax
(see [the rest](#the-rest-of-the-repository)); Headstart is its pod-forking part.

**A copy shares the first pod's memory: its secrets, keys, tokens and anything the app loaded.** Read
[When not to use this](#when-not-to-use-this) first.

## A traffic spike

A sudden load, with a HorizontalPodAutoscaler. Once the autoscaler asks for another replica, it is Ready after:

| Run (one server, GitHub runner, 28 December) | AI server, forked | AI server, cold | Demo app, forked | Demo app, cold |
|---|---|---|---|---|
| 1 ([AI](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52260827215), [output](results/scale-ai-2026-12-28-run52260827215.txt); [demo](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52258693966), [output](results/scale-2026-12-28-run52258693966.txt)) | 1.25 s | 35.26 s | 1.26 s | 61.60 s |
| 2 ([AI](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52300419411), [output](results/scale-ai-2026-12-28-run52300419411.txt); [demo](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52300416262), [output](results/scale-2026-12-28-run52300416262.txt)) | 1.65 s | 50.21 s | 1.21 s | 52.12 s |
| 3 ([AI](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52313697867), [output](results/scale-ai-2026-12-28-run52313697867.txt); [demo](https://github.com/AryanMashalkar/vx-karpenter/actions/runs/52313701586), [output](results/scale-2026-12-28-run52313701586.txt)) | 1.45 s | 32.71 s | 1.53 s | 62.93 s |
| **Median of 3** | **1.45 s** | 35.26 s | **1.26 s** | 61.60 s |

The autoscaler took about 15 s to notice the load in every run, forked or cold. For this, pods of the virtual node
report their CPU and memory to `metrics-server`.

See it without a cluster: from a checkout, open `web/dist/replay.html` (the race) or `web/spike.html` (the spike) and
press "Play".

## More measurements

All from [run 52256747513](results/fork-2026-12-28-run52256747513.txt), 28 December, one server unless said:

- The repository's demo app ([`vx-warm`](cmd/vx-warm), builds a search index in memory before it is Ready), one
  replica: **1.66 s forked, 31.93 s cold** (median of 3).
- A burst of 11 more demo replicas at once (one run): all Ready in **2.54 s forked, 207.43 s cold**. The cold figure is
  eleven CPU-bound warm-ups sharing one server, not what one cold start takes.
- Host memory those 11 took (one run): **253 MiB forked (23 a replica), 4274 MiB cold (389 a replica)**; after 200
  requests to each, 295 MiB forked. The first replica and the point are not counted.
- A point of one replica cost 117 MiB of host disk and 26 MiB of available memory (one run).
- A hibernated AI server answered a request through its Service in **4.08 s** (median of 3).
- PetClinic's copy gave the same list of 6 vets as the pod it was forked from.

Older runs of 25 December, on a slower runner, are in [Tests and numbers](docs/tested.md) and `results/`.

## And we changed virtax itself

virtax waits for all of a machine's memory before it runs it. [Our patch](virtax-change/README.md) runs it while the
memory is still arriving ([run 51868195856](virtax-change/results/run51868195856.txt), one server, GitHub runner,
virtax 0.1.21):

| A machine holding 2 GB | Stock virtax | **Changed** |
|---|---|---|
| Wake from hibernation to first command (median) | 11.87 s (3 wakes) | **1.45 s** (15 wakes) |
| Start from a point to first command | 11.57 s (one) | **1.39 s** (median of 4) |

All memory checksums matched. It is experimental, and hibernating right after a wake gets slower (35.75 s against
0.34 s). It does not make the forks above faster on one server, because the worker already holds the memory; the
numbers above this section are from stock virtax. [Details, limits and licence](virtax-change/README.md).
[Early Riser](https://github.com/edycutjong/earlyriser), another entry in the same hackathon, works on the same idea of
letting a virtax machine run before its memory has arrived.

## When not to use this

- **The memory must not be copied.** A copy has the first pod's memory: secrets, keys, tokens, sessions and
  seeded random state. Use the after-fork command to reseed, and draw from the kernel where randomness matters.
- **The app registers itself once at start**, holds a lease or lock, or keeps a queue subscription: every copy would
  hold the same one.
- **Untrusted images.** Every pod on the virtual node can read one shared token for the relay that carries traffic to
  Services, so any such pod can reach any Service in the cluster, whatever NetworkPolicy says.
- **More than one server, arm64, or a cluster that is not k3s.** It has only run on a one-server virtax cluster.
- **The app warms up in under a few seconds**, or takes longer than 10 minutes to be Ready (it is not captured then).
- **It needs a GPU, volumes, init containers or more than one container.** Those pods are refused and start cold.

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

**Know before you use it** (details in [Forked pods](docs/forking.md) and [Limits](docs/limits.md)): an admission
policy in `deploy/install.yaml` lets only the ReplicaSet controller make pods that ask to be forked, so creating pods
is not enough to be handed a replica's memory. Who may edit the Deployment, `exec` into a replica or change the policy
still can read it. It is off unless a pod asks for it.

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

Tested with virtax 0.1.25 (the Headstart numbers; the patch was measured on 0.1.21) and k3s v1.37.4+k3s1, as
`e2e/lib.sh` sets it. The workflows install the latest virtax release.

**Uninstall:** delete the Deployments that fork first, so that `vx-kubelet` removes their points with their last
pods, then the manifests. Check virtax for anything left, and remove it there.

```sh
kubectl delete deployment NAME                     # each forked Deployment; its point goes with its last pod
kubectl delete -f deploy/storage.yaml -f deploy/install.yaml   # and deploy/karpenter.yaml if you installed it
vx machine list; vx point list                     # anything left of this cluster
```

## Layout

`cmd/` the four programs and the demo `vx-warm`; `web/` the console's page; `internal/` the server, provider, pods and
virtax calls; `deploy/` manifests; `proto/` virtax's API definitions (see `proto/LICENSE`; `hack/gen.sh` generates from them).

## License

Apache-2.0, see [`LICENSE`](LICENSE).

The patch in [`virtax-change/`](virtax-change/README.md#licence) is under virtax's own licences, not Apache-2.0.
