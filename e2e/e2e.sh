#!/usr/bin/env bash
# End to end on a real virtax cluster: pending pods make Karpenter restore nodes from a point, and empty nodes go.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, go.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/results.txt
source e2e/lib.sh
karpenter_nodes() { kubectl get nodes -l karpenter.sh/nodepool=default -o name | wc -l; }
machines() { vx machine list --json | jq "[.machines[] | select(.labels[\"vx-karpenter\"] == \"e2e\")] | length"; }


: >"$RESULTS"
go build -o e2e/vx-karpenter ./cmd/vx-karpenter
server

# The point: a node that has joined once, has the workload's image, and has forgotten who it was.
# The template joins with a token of its own, which is revoked before the snapshot: what the point holds is useless.
PRIME=$(vx machine exec "$SERVER" -- sh -c 'k3s token create --ttl 15m' | tr -d '\r\n')
TPL=$(JOIN=$PRIME start e2e-template 1G image "$ADDRESS")
until_ok 300 node_ready e2e-template
kubectl run prime --image=docker.io/library/busybox:1.37 --overrides='{"spec":{"nodeName":"e2e-template"}}' --command -- sleep 600 >/dev/null
until_ok 180 kubectl wait --for=condition=Ready pod/prime --timeout=1s
kubectl delete pod prime --wait=true >/dev/null
vx machine exec "$TPL" -- touch /run/vxk-stop
until_ok 120 vx machine exec "$TPL" -- test -f /run/vxk-ready
kubectl delete node e2e-template >/dev/null
id=${PRIME##*::}
kubectl delete secret -n kube-system "bootstrap-token-${id%%.*}" >/dev/null
refused() { [[ $(curl -sk -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $id" https://127.0.0.1:6443/api) == 401 ]]; }
until_ok 30 refused
say "the token the point was made with is refused"
POINT=$(vx machine capture "$TPL" --name e2e-point --json | jq -r .id)
vx point wait "$POINT" >/dev/null
vx machine stop "$TPL" --force --wait >/dev/null
say "point ready: $POINT"

K=$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)
kubectl apply --server-side -f "$K/pkg/apis/crds/" -f deploy/virtaxnodeclass.yaml >/dev/null
until_ok 60 kubectl get virtaxnodeclasses
sed "s/POINT/$POINT/; s/NETWORK/$NET/" deploy/example.yaml | kubectl apply -f - >/dev/null

VIRTAX_API="$VIRTAX_API:7400" CLUSTER_NAME=e2e DISABLE_LEADER_ELECTION=true SYSTEM_NAMESPACE=kube-system \
  e2e/vx-karpenter >e2e/controller.log 2>&1 &
CONTROLLER=$!
trap 'kill $CONTROLLER $TUNNEL 2>/dev/null || true' EXIT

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
  [[ $(karpenter_nodes) == 2 && $(machines) == 2 ]] || { say "FAILED: $(karpenter_nodes) nodes, $(machines) machines"; exit 1; }
  t=$(now)
  kubectl scale deployment work --replicas=0 >/dev/null
  until_ok 300 gone
  say "round $round: empty nodes and their machines removed: $(since "$t") s"
done
sorted=($(printf '%s\n' "${ups[@]}" | sort -n))
say "scale-up over ${#ups[@]} rounds: median ${sorted[${#sorted[@]} / 2]} s, fastest ${sorted[0]} s, slowest ${sorted[-1]} s"
say "PASSED"
