#!/usr/bin/env bash
# End to end on a real virtax cluster: pending pods make Karpenter restore nodes from a point, and empty nodes go.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, go.
set -euo pipefail
cd "$(dirname "$0")/.."
IMAGE=${IMAGE:-docker.io/rancher/k3s:v1.37.4-k3s1}
TOKEN=vxk-test-token # throwaway test cluster only

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.2f", b-a}'; }
say() { echo "$*" | tee -a e2e/results.txt; }
until_ok() { # seconds, command...
  local end=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < end)) || { echo "TIMEOUT: $*" >&2; "$@" 2>&1 | tail -20 >&2; return 1; }
    sleep 0.2
  done
}
node_ready() { [[ $(kubectl get node "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') == True ]]; }
running() { [[ $(kubectl get pods -l app=work -o json | jq '[.items[] | select(.status.phase == "Running")] | length') == "$1" ]]; }
karpenter_nodes() { kubectl get nodes -l karpenter.sh/nodepool=default -o name | wc -l; }
machines() { vx machine list --json | jq "[.machines[] | select(.labels[\"vx-karpenter\"] == \"e2e\")] | length"; }

start() { # name memory mode server
  local disk id
  disk=$(vx disk copy "$BASE" --name "$1-boot" --json | jq -r .id)
  vx disk wait "$disk" >/dev/null
  id=$(vx machine create "$disk" --name "$1" --cpus 2 --memory "$2" --net "eth0=$NET" --json \
    --command /bin/sh --command -c -- 'while [ ! -f /vxk-go ]; do sleep 0.1; done; /bin/sh /vxk-node.sh "$@"; echo "node.sh ended with $?"; sleep 3600' vxk "$3" "$4" "${JOIN:-$TOKEN}" | jq -r .id)
  timeout 180 vx machine wait "$id" running >/dev/null
  vx machine fs write "$id" /vxk-node.sh --input killtest/node.sh >/dev/null
  vx machine exec "$id" -- touch /vxk-go
  echo "$id"
}

: >e2e/results.txt
go build -o e2e/vx-karpenter ./cmd/vx-karpenter
NET=$(vx network create --name e2e --json | jq -r .id)
BASE=$(vx disk from-image "$IMAGE" --name e2e-base --json | jq -r .id)
vx disk wait "$BASE" >/dev/null

SERVER=$(start e2e-server 2G server e2e-server)
vx machine tunnel "$SERVER" 6443 --listen 127.0.0.1:6443 >e2e/tunnel.log 2>&1 &
TUNNEL=$!
export KUBECONFIG=$PWD/e2e/kubeconfig
until_ok 300 vx machine exec "$SERVER" -- test -f /etc/rancher/k3s/k3s.yaml
(umask 077; vx machine exec "$SERVER" -- cat /etc/rancher/k3s/k3s.yaml >"$KUBECONFIG")
until_ok 300 node_ready e2e-server
until_ok 120 kubectl get serviceaccount default
ADDRESS=$(kubectl get node e2e-server -o 'jsonpath={.status.addresses[?(@.type=="InternalIP")].address}')
say "server ready at $ADDRESS"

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
