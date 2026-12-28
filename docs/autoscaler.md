# Headstart: the autoscaler (`vx-karpenter`)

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
