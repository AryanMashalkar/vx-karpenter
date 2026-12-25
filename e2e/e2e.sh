#!/usr/bin/env bash
# End to end on a real virtax cluster, installed as a user would: vx-karpenter makes the point, runs inside the cluster
# from deploy/, and pending pods make it restore nodes from that point; empty nodes go. Then console.sh: the console.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, curl, kubectl, go, docker; IP, the server's address, with [cluster.api] there.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/results.txt
source e2e/lib.sh
karpenter_nodes() { kubectl get nodes -l karpenter.sh/nodepool=default -o name | wc -l; }
# Nothing sets CLUSTER_NAME, so the machines carry the kube-system namespace's UID.
machines() { vx machine list --json | jq "[.machines[] | select(.labels[\"vx-karpenter\"] == \"$CLUSTER\")] | length"; }


: >"$RESULTS"
go build -o e2e/vx-karpenter ./cmd/vx-karpenter
server
trap 'kubectl logs -n vx-system deploy/vx-karpenter >e2e/controller.log 2>&1 || true; kill $TUNNEL 2>/dev/null || true' EXIT
CLUSTER=$(kubectl get namespace kube-system -o 'jsonpath={.metadata.uid}')

# The point: a node that has joined once, has the workload's image, and has forgotten who it was. The command revokes
# the token the node joined with, and captures only once the API server refuses it.
t=$(now)
POINT=$(VIRTAX_API="$VIRTAX_API:7400" e2e/vx-karpenter point --network "$NET" --memory 1Gi --image docker.io/library/busybox:1.37)
say "point made by vx-karpenter point in $(since "$t") s: $POINT"

K=$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)
kubectl apply --server-side -f "$K/pkg/apis/crds/" -f deploy/virtaxnodeclass.yaml >/dev/null
until_ok 60 kubectl get virtaxnodeclasses
load_image
virtax_secret
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/karpenter.yaml |
  kubectl apply -f - >/dev/null
kubectl rollout status deployment vx-karpenter -n vx-system --timeout=180s >/dev/null ||
  { kubectl get pods -n vx-system -o wide; kubectl describe pods -n vx-system | tail -30; exit 1; }
say "vx-karpenter installed inside the cluster from deploy/karpenter.yaml"
sed "s/POINT/$POINT/; s/NETWORK/$NET/" deploy/example.yaml | kubectl apply -f - >/dev/null

ready() { [[ $(kubectl get virtaxnodeclass "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') == "$2" ]]; }
until_ok 60 ready default True
say "node class Ready: its point and network are there"
kubectl apply -f - >/dev/null <<YAML
apiVersion: karpenter.vx-karpenter.dev/v1alpha1
kind: VirtaxNodeClass
metadata: {name: broken}
spec: {point: pnt_00000000000000000000, network: $NET}
YAML
until_ok 60 ready broken False
say "a node class that names no point is not Ready"
kubectl delete virtaxnodeclass broken >/dev/null

# Two pods that each need most of a node, and may only run on Karpenter's nodes.
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: work}
spec:
  replicas: 0
  selector: {matchLabels: {app: work}}
  template:
    metadata: {labels: {app: work}}
    spec:
      nodeSelector: {karpenter.sh/nodepool: default}
      terminationGracePeriodSeconds: 1
      containers:
        - name: work
          image: docker.io/library/busybox:1.37
          command: [sleep, "3600"]
          resources: {requests: {cpu: 1200m, memory: 200Mi}}
YAML
gone() { [[ $(karpenter_nodes) == 0 && $(machines) == 0 ]]; }
ups=()
for round in $(seq 1 "${ROUNDS:-5}"); do
  t=$(now)
  kubectl scale deployment work --replicas=2 >/dev/null
  until_ok 240 running 2
  up=$(since "$t"); ups+=("$up")
  say "round $round: 2 pending pods to 2 Running on new nodes: $up s"
  kubectl get nodes,nodeclaims -o wide
  # The template joins tainted; what is restored from its point must not be.
  [[ $(kubectl get nodes -l karpenter.sh/nodepool=default -o json | jq '[.items[].spec.taints[]? | select(.key == "karpenter.vx-karpenter.dev/template")] | length') == 0 ]] ||
    { say "FAILED: a restored node has the template's taint"; exit 1; }
  [[ $(karpenter_nodes) == 2 && $(machines) == 2 ]] || { say "FAILED: $(karpenter_nodes) nodes, $(machines) machines"; exit 1; }
  t=$(now)
  kubectl scale deployment work --replicas=0 >/dev/null
  until_ok 300 gone
  say "round $round: empty nodes and their machines removed: $(since "$t") s"
done
sorted=($(printf '%s\n' "${ups[@]}" | sort -n))
say "scale-up over ${#ups[@]} rounds: median ${sorted[${#sorted[@]} / 2]} s, fastest ${sorted[0]} s, slowest ${sorted[-1]} s"
source e2e/console.sh
say "PASSED"
