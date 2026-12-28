#!/usr/bin/env bash
# Autoscaling on load: a HorizontalPodAutoscaler, fed by vx-kubelet's pod metrics, adds replicas of a slow-starting
# program while it is queried hard. Once with forked replicas, once with cold ones.
# Needs what e2e/fork.sh needs.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/scale-results.txt
source e2e/lib.sh

: >"$RESULTS"
TUNNEL=
cleanup() {
  kill $TUNNEL 2>/dev/null || true
  docker rm -f vx-registry >/dev/null 2>&1 || true
}
trap cleanup EXIT

# Pod machines are made from images that virtax pulls itself, so the demo's image is served by a registry here.
# virtax fetches from a private address only for a registry it keeps a sign-in for; this one asks for none.
# (At a private address a registry is asked over plain HTTP.)
REGISTRY=$IP:5000
docker run -d --name vx-registry -p 5000:5000 docker.io/library/registry:2 >/dev/null
docker build -q -f e2e/warm.Dockerfile -t 127.0.0.1:5000/vx-warm:dev . >/dev/null
until_ok 60 docker push -q 127.0.0.1:5000/vx-warm:dev
echo anonymous | vx registry-credential create "$REGISTRY" --username anonymous --password-stdin >/dev/null

server
load_image
virtax_secret
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/install.yaml |
  kubectl apply -f - -f deploy/storage.yaml >/dev/null
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/sleep.yaml |
  kubectl apply -f - >/dev/null

diagnose() {
  set +e
  echo "=== DIAGNOSTICS"
  echo "--- metrics"
  kubectl logs -n kube-system deploy/metrics-server --tail=40
  kubectl get --raw /api/v1/nodes/virtax/proxy/metrics/resource | head -40
  kubectl get pods -A -o wide
  kubectl get events --sort-by=.lastTimestamp | tail -40
  kubectl describe pods -l app=warm | tail -60
  kubectl logs -n vx-system deploy/vx-kubelet -c vx-kubelet --tail=60
  kubectl logs -n vx-system ds/vx-watch --tail=20
  vx point list
  vx machine list
  for p in $(kubectl get pods -o name); do echo "--- $p"; kubectl logs "$p" --tail=15; done
  free -h
}
fail() { say "FAILED: $*"; diagnose; exit 1; }
until_ok 120 node_ready virtax || fail "the virtual node is not ready"

# virtax fetches the image before anything is timed: the cold start below is a start, not a pull.
prime=$(vx disk from-image "$REGISTRY/vx-warm:dev" --name prime --json | jq -r .id)
vx disk wait "$prime" >/dev/null || fail "virtax cannot fetch $REGISTRY/vx-warm:dev"
vx disk remove "$prime" >/dev/null || true

ready_pods() { # [app]
  kubectl get pods -l "app=${1:-warm}" -o json | jq -r '.items[] | select(.metadata.deletionTimestamp == null)
    | select(any(.status.conditions[]?; .type == "Ready" and .status == "True")) | .metadata.name'
}
one_ready() { [[ -n $(ready_pods "$1") ]]; }
pointed() { [[ -n $(kubectl get events --field-selector reason=ForkPointReady -o name) ]]; }
deployment() { # name annotations
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: $1}
spec:
  replicas: 1
  selector: {matchLabels: {app: $1}}
  template:
    metadata:
      labels: {app: $1}
      annotations: {$2}
    spec:
      nodeName: virtax
      tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
      enableServiceLinks: false
      automountServiceAccountToken: false
      terminationGracePeriodSeconds: 1
      containers:
        - name: warm
          image: $REGISTRY/vx-warm:dev
          resources: {limits: {cpu: "2", memory: 768Mi}}
          readinessProbe: {httpGet: {path: /ready, port: 8080}, periodSeconds: 1, failureThreshold: 900}
YAML
}

# The cluster's packaged metrics-server is left out of e2e's server; this is upstream's.
METRICS=https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.8.0/components.yaml
curl -fsSL "$METRICS" | sed 's/- --metric-resolution=15s/- --metric-resolution=15s\n        - --kubelet-insecure-tls/' |
  kubectl apply -f - >/dev/null
kubectl rollout status -n kube-system deploy/metrics-server --timeout=300s >/dev/null || fail "metrics-server is not ready"

measured() { kubectl top pod -l "app=$1" --no-headers 2>/dev/null | grep -q .; }
replicas() { kubectl get deploy "$1" -o 'jsonpath={.status.readyReplicas}'; }
# Four loops on the server ask the Service for searches, each of which reads the whole index.
load_on() { # app
  vx machine exec "$SERVER" -- sh -c 'touch /tmp/load; for i in 1 2 3 4; do (while [ -f /tmp/load ]; do wget -qO /dev/null -T 30 "$0" || sleep 0.2; done) >/dev/null 2>&1 & done' \
    "http://$(kubectl get svc "$1" -o 'jsonpath={.spec.clusterIP}'):8080/?search"
}
load_off() { vx machine exec "$SERVER" -- rm -f /tmp/load >/dev/null || true; }

run() { # app, annotations, what it is called
  local t first=0 seen
  deployment "$1" "$2"
  kubectl expose deployment "$1" --port 8080 >/dev/null
  until_ok 600 one_ready "$1" || fail "the first $3 replica is not Ready"
  [[ -z $2 ]] || until_ok 300 pointed || fail "no point was captured"
  until_ok 180 measured "$1" || fail "no metrics for the $3 replica"
  # The warm-up's own CPU must be out of the readings, or the autoscaler scales on it and not on the load.
  idle() { [[ $(kubectl top pod -l "app=$1" --no-headers | awk '{sub("m","",$2); print $2}') -lt 300 ]]; }
  until_ok 300 idle "$1" || fail "the $3 replica does not come to rest: $(kubectl top pod -l "app=$1")"
  say "$3: idle, $(kubectl top pod -l "app=$1" --no-headers | awk '{print $2" CPU, "$3}')"
  kubectl autoscale deployment "$1" --cpu=50% --min=1 --max=4 >/dev/null
  t=$(now)
  load_on "$1"
  scaled() { [[ $(kubectl get deploy "$1" -o 'jsonpath={.spec.replicas}') -gt 1 ]]; }
  until_ok 300 scaled "$1" || fail "the autoscaler added nothing: $(kubectl describe hpa "$1" | tail -15)"
  say "$3: the autoscaler asked for more replicas $(since "$t") s after the load began"
  local asked
  asked=$(now)
  more() { [[ $(replicas "$1") -gt 1 ]]; }
  until_ok 900 more "$1" || fail "no added $3 replica became Ready"
  say "$3: an added replica was Ready $(since "$asked") s after that"
  kubectl get pods -l "app=$1" --no-headers
  kubectl top pod -l "app=$1" || true
  kubectl get hpa "$1"
  load_off
  kubectl delete hpa "$1" >/dev/null
  kubectl delete svc "$1" >/dev/null
  kubectl delete deployment "$1" --wait=true >/dev/null
}
run warm 'vx-karpenter.dev/fork: "true"' forked
[[ $(kubectl get events --field-selector reason=Forked -o name | wc -l) -ge 1 ]] || fail "no replica was forked"
alone() { [[ $(vx machine list --json | jq '.machines | length') == 1 ]]; }
until_ok 300 alone || fail "machines are left"
run cold '' cold
say "PASSED"
