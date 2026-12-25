#!/usr/bin/env bash
# Forked pods: a slow-starting program is started once; its later replicas are restored from a point of it.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, docker; IP, the server's address, with [cluster.api] there.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/fork-results.txt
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

diagnose() {
  set +e
  echo "=== DIAGNOSTICS"
  kubectl get pods -A -o wide
  kubectl get events --sort-by=.lastTimestamp | tail -40
  kubectl describe pods -l app=warm | tail -60
  kubectl logs -n vx-system deploy/vx-kubelet -c vx-kubelet --tail=60
  vx point list
  vx machine list
  for p in $(kubectl get pods -l app=warm -o name); do echo "--- $p"; kubectl logs "$p" --tail=15; done
  free -h
}
fail() { say "FAILED: $*"; diagnose; exit 1; }
until_ok 120 node_ready virtax || fail "the virtual node is not ready"

# virtax fetches the image before anything is timed: the cold start below is a start, not a pull.
prime=$(vx disk from-image "$REGISTRY/vx-warm:dev" --name prime --json | jq -r .id)
vx disk wait "$prime" >/dev/null || fail "virtax cannot fetch $REGISTRY/vx-warm:dev"
vx disk remove "$prime" >/dev/null || true

ready_pods() {
  kubectl get pods -l app=warm -o json | jq -r '.items[] | select(.metadata.deletionTimestamp == null)
    | select(any(.status.conditions[]?; .type == "Ready" and .status == "True")) | .metadata.name'
}
one_ready() { [[ -n $(ready_pods) ]]; }
events() { kubectl get events --field-selector "reason=$1" -o json | jq -r '.items[].involvedObject.name' | sort -u; }
pointed() { [[ -n $(events ForkPointReady) ]]; }

t=$(now)
kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: warm}
spec:
  replicas: 1
  selector: {matchLabels: {app: warm}}
  template:
    metadata:
      labels: {app: warm}
      annotations: {vx-karpenter.dev/fork: "true"}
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
          readinessProbe: {httpGet: {path: /ready, port: 8080}, periodSeconds: 1, failureThreshold: 600}
YAML
until_ok 600 one_ready || fail "the first replica is not Ready"
say "cold start: the first replica Ready after $(since "$t") s"
source=$(ready_pods)
t=$(now)
until_ok 300 pointed || fail "no point was captured of $source"
say "point of $source ready $(since "$t") s after it was seen Ready"
[[ $(vx point list --json | jq '.points | length') -ge 1 ]] || fail "virtax lists no point"

t=$(now)
kubectl scale deployment warm --replicas 4 >/dev/null
declare -A seen=([$source]=1)
end=$((SECONDS + 300))
while ((${#seen[@]} < 4)); do
  ((SECONDS < end)) || fail "only ${#seen[@]} of 4 replicas Ready"
  for p in $(ready_pods); do
    [[ -n ${seen[$p]:-} ]] && continue
    seen[$p]=1
    say "forked replica $p Ready $(since "$t") s after the scale"
  done
  sleep 0.2
done
forked_all() { [[ $(events Forked | wc -l) == 3 ]]; }
until_ok 30 forked_all || fail "$(events Forked | wc -l) replicas were restored from the point, wanted 3"

# Asked from another machine of the network, at the pod's own address.
address() { kubectl get pod "$1" -o 'jsonpath={.status.podIP}'; }
report() { vx machine exec "$SERVER" -- wget -qO- -T 5 "http://$(address "$1"):8080/"; }
field() { jq -r "$2" <<<"$1"; }

first=$(report "$source") || fail "$source does not answer after the capture"
say "source  $source $(address "$source") $first"
reports="$first"
for p in "${!seen[@]}"; do
  [[ $p == "$source" ]] && continue
  until_ok 30 report "$p" || fail "$p does not answer at $(address "$p")"
  r=$(report "$p")
  say "forked  $p $(address "$p") $r"
  reports+=$'\n'"$r"
  [[ $(field "$r" .born) == $(field "$first" .born) && $(field "$r" .started) == $(field "$first" .started) &&
    $(field "$r" .warmSeconds) == $(field "$first" .warmSeconds) ]] || fail "$p is not a copy of $source's memory: it started by itself"
  [[ $(field "$r" .nearest) == $(field "$first" .nearest) ]] || fail "$p's index answers otherwise"
  [[ $(field "$r" '.addresses | index("'"$(address "$p")"'") != null') == true ]] || fail "$p does not have its pod's address inside"
done
for f in .fresh .hostname '.addresses[0]'; do
  [[ $(jq -r "$f" <<<"$reports" | sort -u | wc -l) == 4 ]] || fail "replicas share a $f: $(jq -r "$f" <<<"$reports" | tr '\n' ' ')"
done
say "3 copies answer, each warm without having warmed up ($(field "$first" .warmSeconds) s in the source), with its own address, host name and random number"

# The agent that reaches Services works in a copy, and its name server is the cluster's again.
fork=$(events Forked | head -1)
# (The name server's own address, 10.43.0.10, is in what nslookup prints as well.)
resolves() { grep -Eq 'Address:? +10\.43\.0\.1$' <<<"$(kubectl exec "$fork" -- nslookup kubernetes.default.svc.cluster.local 2>&1)"; }
until_ok 90 resolves || fail "$fork cannot resolve a Service: $(kubectl exec "$fork" -- cat /etc/resolv.conf)"
say "a copy resolves Services through the mesh"

kubectl delete deployment warm --wait=true >/dev/null
gone() { [[ $(vx point list --json | jq '.points | length') == 0 ]]; }
until_ok 240 gone || fail "the point stayed after its template had no pods"
say "the point was removed with its template's last pod"
say "PASSED"
