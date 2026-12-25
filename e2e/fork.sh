#!/usr/bin/env bash
# Forked pods: a slow-starting program is started once; its later replicas are restored from a point of it.
# Then as many replicas as the host holds are forked at once and, for comparison, started cold, with the host's memory
# read around both; and idle pods are hibernated and woken by a request to their Service.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, docker; IP, the server's address, with [cluster.api] there.
# It is run on the one server virtax is on, with sudo: that is where memory is read. BURST sets the number of replicas.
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
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/sleep.yaml |
  kubectl apply -f - >/dev/null

diagnose() {
  set +e
  echo "=== DIAGNOSTICS"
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
one_ready() { [[ -n $(ready_pods) ]]; }
events() { kubectl get events --field-selector "reason=$1" -o json | jq -r '.items[].involvedObject.name' | sort -u; }
pointed() { [[ -n $(events ForkPointReady) ]]; }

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
t=$(now)
deployment warm 'vx-karpenter.dev/fork: "true"'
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

# --- Burst. As many replicas as the host's memory safely holds, were they all to start cold: forked, then cold, and
# the host's memory read before and after each. Both count what N replicas add to one that already runs.
kib_available() {
  sync
  echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null
  sleep 15
  for _ in 1 2 3 4 5; do awk '/^MemAvailable:/{print $2}' /proc/meminfo; sleep 1; done | awk '{sum+=$1} END{printf "%d", sum/NR}'
}
# virtax runs each machine in a process of its own; Pss divides a page between those that map it, Rss does not.
vmms() { # count Pss Rss, in KiB
  local pid
  for pid in $(pgrep -x virtax-vmm); do sudo cat "/proc/$pid/smaps_rollup"; echo "End:"; done |
    awk '/^Pss:/{p+=$2} /^Rss:/{r+=$2} /^End:/{n++} END{printf "%d %d %d", n, p, r}'
}
machines() { vx machine list --json | jq '.machines | length'; }
only() { [[ $(machines) == "$1" ]]; }
readied() { [[ $(ready_pods "$1" | wc -l) == "$2" ]]; }
mib() { awk -v k="$1" 'BEGIN{printf "%.0f", k/1024}'; }
# Each replica has answered once, so that each has done the same work when its memory is read.
ask_all() { # app
  for p in $(ready_pods "$1"); do until_ok 30 report "$p" || fail "$p does not answer"; done
}
burst() { # app: scales it from 1 to 1+N, and says how long it took and what memory it took
  local a0 a1 n0 p0 r0 n1 p1 r1
  a0=$(kib_available)
  read -r n0 p0 r0 <<<"$(vmms)"
  t=$(now)
  kubectl scale deployment "$1" --replicas $((N + 1)) >/dev/null
  until_ok 900 readied "$1" $((N + 1)) || fail "only $(ready_pods "$1" | wc -l) of $((N + 1)) $1 replicas Ready"
  say "$1 burst: $N more replicas all Ready $(since "$t") s after the scale"
  ask_all "$1"
  a1=$(kib_available)
  read -r n1 p1 r1 <<<"$(vmms)"
  say "$1 burst: host memory available fell by $(mib $((a0 - a1))) MiB, $(mib $(((a0 - a1) / N))) MiB a replica"
  say "$1 burst: virtax-vmm processes $n0 -> $n1, their Pss $(mib "$p0") -> $(mib "$p1") MiB, Rss $(mib "$r0") -> $(mib "$r1") MiB"
  used=$((a0 - a1))
}

kubectl scale deployment warm --replicas 1 >/dev/null
# The server's machine and one replica's.
until_ok 180 only 2 || fail "$(machines) machines are left, wanted 2"
until_ok 60 readied warm 1 || fail "the replica left over is not Ready"
free -m
if [[ -z ${BURST:-} ]]; then
  # 3 GiB are left alone, and 700 MiB allowed for each replica: more than one has been seen to need.
  BURST=$(awk '/^MemAvailable:/{n=int(($2/1024-3000)/700); print (n<4 ? 4 : (n>12 ? 12 : n))}' /proc/meminfo)
fi
N=$BURST
say "burst of $N replicas; each may use 768 MiB, the host has $(free -m | awk '/^Mem:/{print $7" of "$2}') MiB available"
burst warm
forked_used=$used
forked_count() { [[ $(events Forked | wc -l) -ge $((3 + N)) ]]; }
until_ok 30 forked_count || fail "$(events Forked | wc -l) replicas were restored in all, wanted $((3 + N))"

kubectl delete deployment warm --wait=true >/dev/null
gone() { [[ $(vx point list --json | jq '.points | length') == 0 ]]; }
until_ok 240 gone || fail "the point stayed after its template had no pods"
say "the point was removed with its template's last pod"

until_ok 240 only 1 || fail "$(machines) machines are left, wanted the server's alone"
deployment cold ''
until_ok 600 readied cold 1 || fail "the first cold replica is not Ready"
ask_all cold
burst cold
say "the same $N replicas took $(mib "$forked_used") MiB of the host's memory forked and $(mib "$used") MiB cold (the first replica of each, and the point, not counted)"
kubectl delete deployment cold --wait=true >/dev/null
until_ok 300 only 1 || fail "$(machines) machines are left, wanted the server's alone"

# --- Sleep and wake. Idle pods are hibernated; they stay among their Service's endpoints; a request wakes one.
kubectl rollout status -n vx-system ds/vx-watch --timeout=120s >/dev/null || fail "the watcher does not run"
deployment sleepy 'vx-karpenter.dev/fork: "true", vx-karpenter.dev/sleep-after: "20s"'
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: sleepy}
spec: {selector: {app: sleepy}, ports: [{port: 8080}]}
---
apiVersion: v1
kind: Pod
metadata: {name: caller, labels: {app: caller}}
spec:
  nodeName: virtax
  tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
  enableServiceLinks: false
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 1
  containers:
    - name: caller
      image: $REGISTRY/vx-warm:dev
      command: [/bin/sleep, "3600"]
      resources: {limits: {cpu: "1", memory: 256Mi}}
YAML
until_ok 600 readied sleepy 1 || fail "the pod that is to sleep is not Ready"
pointed_again() { [[ $(vx point list --json | jq '.points | length') -ge 1 ]]; }
until_ok 120 pointed_again || fail "no point of the pod that is to sleep"
kubectl scale deployment sleepy --replicas 2 >/dev/null
until_ok 300 readied sleepy 2 || fail "the second replica that is to sleep is not Ready"
declare -A born=()
for p in $(ready_pods sleepy); do
  until_ok 30 report "$p" || fail "$p does not answer"
  born[$p]=$(report "$p" | jq -r .born)
done
until_ok 60 readied caller 1 || fail "the calling pod is not Ready"
# One line: the answer, and the seconds it took.
call() {
  kubectl exec caller -- sh -c 'read a x </proc/uptime; r=$(wget -qO- -T 60 http://sleepy.default.svc.cluster.local:8080/) || exit 1
    read b x </proc/uptime; echo "$a $b $r"'
}
took() { awk '{printf "%.2f", $2-$1}' <<<"$1"; }
until_ok 90 kubectl exec caller -- nslookup sleepy.default.svc.cluster.local || fail "the calling pod cannot resolve the Service"

# The phases virtax has the sleepy machines in, sorted, on one line.
phases() {
  vx machine list --json | jq -r '.machines[] | select(.name | startswith("default-sleepy-"))
    | (.phase // "stopped") | tostring | ascii_downcase | sub("^phase_"; "")' | sort | tr '\n' ' '
}
in_phases() { [[ $(phases) == "$1" ]]; }
endpoints() { kubectl get endpointslices -l kubernetes.io/service-name=sleepy -o json | jq '[.items[].endpoints[]? | select(.conditions.ready)] | length'; }
t=$(now)
until_ok 180 in_phases 'hibernated hibernated ' || fail "not asleep: virtax has them $(phases)"
say "both replicas hibernated $(since "$t") s after they were last asked (asleep after 20 s idle); virtax: $(phases)"
read -r n p r <<<"$(vmms)"
say "asleep: $n virtax-vmm processes (the server's and the calling pod's); the sleepy pods have none"
sleep 15
in_phases 'hibernated hibernated ' || fail "something woke them: virtax has them $(phases)"
[[ $(ready_pods sleepy | wc -l) == 2 && $(endpoints) == 2 ]] ||
  fail "asleep, $(ready_pods sleepy | wc -l) pods are Ready and $(endpoints) endpoints"
say "15 s later: still hibernated, both pods Ready and both among the Service's endpoints"

answer=$(call) || fail "no answer through the Service from a sleeping pod"
say "request to the sleeping Service answered in $(took "$answer") s: $(cut -d' ' -f3- <<<"$answer")"
woke=
for p in "${!born[@]}"; do [[ $(cut -d' ' -f3- <<<"$answer" | jq -r .born) == "${born[$p]}" ]] && woke=$p; done
[[ -n $woke ]] || fail "the answer is not from a pod's memory as it was before it slept"
say "after the request virtax has them: $(phases)"
[[ $(phases) == *running* ]] || fail "no replica is running after the request"
woken() { [[ -n $(events Woken) ]]; }
until_ok 30 woken || fail "no Woken event"
kubectl get events --field-selector reason=Woken -o json | jq -r '.items[] | .involvedObject.name + " " + .message' | tee -a "$RESULTS"
answer=$(call) || fail "no second answer"
say "the next request answered in $(took "$answer") s"
kubectl delete deployment sleepy --wait=true >/dev/null
kubectl delete service sleepy >/dev/null
kubectl delete pod caller --wait=true >/dev/null
# Hibernated machines are removed like any.
until_ok 300 only 1 || fail "$(machines) machines are left after sleeping pods were deleted: $(phases)"
say "sleeping and awake pods were deleted with their machines"
say "PASSED"
