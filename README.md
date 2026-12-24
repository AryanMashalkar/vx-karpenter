# vx-karpenter

Kubernetes capacity from [virtax](https://docs.virtax.dev) machines, in two parts that can be used apart or together:

- **`vx-karpenter`**: a [Karpenter](https://karpenter.sh) provider. A new node is not booted: it is restored from a
  *point*, a virtax snapshot of a node that has joined once, has its images, and is waiting to be told who it is.
- **`vx-kubelet`**: a virtual node on which every pod is a virtax machine of its own, booted from the pod's OCI image,
  with `kubectl logs` and `exec`, ClusterIP Services, volumes and load balancers.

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

The image is not published: build it and push it where your cluster can pull it. It holds both programs.

```sh
docker build -t REGISTRY/vx-kubelet . && docker push REGISTRY/vx-kubelet
sed -i 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|REGISTRY/vx-kubelet|' deploy/install.yaml deploy/karpenter.yaml
kubectl create namespace vx-system
kubectl create secret generic virtax -n vx-system --from-literal=api=https://NAME --from-literal=key=API_KEY \
  --from-literal=network=NETWORK_ID --from-file=ca=ca.pem
```

`NETWORK_ID` is the virtax network the cluster's nodes are on. `api` must be reachable from pods: `https://NAME` (port
443, set up with `[cluster.api]` in virtax's `cluster.toml`), or `HOST:7400` (plaintext) where that is reachable. Leave
out `ca` unless virtax's own CA signed the certificate.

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
stops k3s and wipes the node's identity, deletes the node, revokes the token, and captures only once the API server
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

## What was tested

Unit tests: `go test ./internal/... ./cmd/...`.

On virtax, on one GitHub-hosted runner with a one-server cluster, 24 December 2026:

| Script | What it showed |
|---|---|
| `killtest/killtest.sh` | a k3s node restored from a point joins as a new node; three restores, three machine ids, pod network across nodes |
| `e2e/e2e.sh` | Karpenter adds two nodes for two pending pods and removes them when empty (autoscaler run **outside** the cluster, point made by shell steps) |
| `e2e/pods.sh` | pods as machines: job exit codes, a LoadBalancer, a volume read by a second pod, machines and disks removed |
| `e2e/install.sh` | `vx-kubelet` installed from `deploy/`: logs, exec, a volume claim, a LoadBalancer, and Services called by name from a pod machine |

**Not yet run on virtax:** `vx-karpenter` installed in the cluster (`deploy/karpenter.yaml`), `vx-karpenter point`, the
node class status, and `e2e/e2e.sh` as it now is, which uses all three. The install's RBAC and one node claim's life
were tried once against a real Kubernetes 1.37 API server with a stand-in for virtax; that harness is not committed.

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

Also not committed, printed by the scripts in runs of 24 December (they write `e2e/*results.txt`):

- `e2e/e2e.sh`, 5 rounds: 2 pending pods to 2 Running on 2 new nodes, median 14.5 s (13.6 to 15.7 s), with the
  autoscaler outside the cluster.
- `e2e/install.sh`: a pod machine called a Service by name 0.32 s after it was Running.

## Limits

Both parts:

- x86-64 and k3s only; run on a one-server virtax cluster only.
- The programs hold a virtax API key. Machines are given unrestricted egress.

Autoscaler:

- One node shape per point, so one per node class. No spot, zones or real prices.
- The point must be remade to change the k3s version or the images in it.
- Each new node's join token expires after 10 minutes but is not limited to one use.
- `vx-karpenter` may create Secrets in `kube-system` (that is how bootstrap tokens are made), which is a strong right.
- One replica. Node repair is Karpenter's alpha feature, off unless you turn it on.

Pods as machines:

- One container a pod; no init containers or probes. The only volumes are claims: ReadWriteOnce, whole, writable,
  mounted in pod machines only; no snapshots or resizing.
- `kubectl attach`, `kubectl port-forward` and pod metrics are not built.
- virtax does not report how a machine's program ended, so a job's command is run by `/bin/sh`, which keeps the exit
  code (and hands SIGTERM on). A job that gives no command, or whose image has no shell, is reported Failed
  (ExitCodeUnknown).
- LoadBalancers need the cluster's nodes to be virtax machines; TCP only. A Service is published on its own port when
  the virtax range gives it out, otherwise on its NodePort's number. The public port was checked from a machine of the
  cluster, not from a second computer.
- `vx-kubelet` can read the cluster's Secrets and ConfigMaps, to fill pods' environments.

## Upgrading

`CLUSTER_NAME`, which labels this cluster's machines, disks and ports on virtax, used to default to `default`. It now
defaults to the UID of the `kube-system` namespace, so that two clusters on one virtax account cannot remove each
other's. An install made before this and without `CLUSTER_NAME` must set `CLUSTER_NAME=default` to keep managing what it
made.

## Layout

`cmd/` the three programs; `internal/provider` Karpenter's CloudProvider; `internal/point` making a point;
`internal/nodeclass` the class's status; `internal/pods`, `internal/mesh`, `internal/lb`, `internal/csi` the second
part; `internal/virtax` the virtax calls; `deploy/` manifests. `proto/` holds virtax's API definitions (Apache-2.0, see
`proto/LICENSE`); `hack/gen.sh` generates `internal/pb` from them.
