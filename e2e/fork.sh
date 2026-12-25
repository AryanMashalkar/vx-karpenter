#!/usr/bin/env bash
# Forked pods: a slow-starting program is started once; its later replicas are restored from a point of it.
# Then as many replicas as the host holds are forked at once and, for comparison, started cold, with the host's memory
# read around both; one replica is timed cold and forked, several times over; an idle pod is hibernated and woken by a
# request to its Service; then the same is done with a public application this repository did not write; and, last
# (e2e/apps.sh), it and an AI model server are timed from kubectl scale to their first answered request.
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
if [[ ${ONLY:-} == apps ]]; then
  source <(sed -n '/^[a-z_]*() *{.*}$/p; /^[a-z_]*() *{\( *#.*\)\?$/,/^}/p' e2e/fork.sh)
  eval "$(grep '^PETCLINIC=' e2e/fork.sh)"
  failed=0
  source e2e/apps.sh
  exit "$failed"
fi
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
  [[ $(field "$r" .born) == "$(field "$first" .born)" && $(field "$r" .started) == "$(field "$first" .started)" &&
    $(field "$r" .warmSeconds) == "$(field "$first" .warmSeconds)" ]] || fail "$p is not a copy of $source's memory: it started by itself"
  [[ $(field "$r" .nearest) == "$(field "$first" .nearest)" ]] || fail "$p's index answers otherwise"
  [[ $(field "$r" '.addresses | index("'"$(address "$p")"'") != null') == true ]] || fail "$p does not have its pod's address inside"
done
for f in .fresh .hostname '.addresses[0]'; do
  [[ $(jq -r "$f" <<<"$reports" | sort -u | wc -l) == 4 ]] || fail "replicas share a $f: $(jq -r "$f" <<<"$reports" | tr '\n' ' ')"
done
say "3 copies answered with the source's start time, born number and warm-up of $(field "$first" .warmSeconds) s; the 4 replicas have distinct addresses, host names and fresh numbers"

# The agent that reaches Services works in a copy, and its name server is the cluster's again.
fork=$(events Forked | head -1)
# (The name server's own address, 10.43.0.10, is in what nslookup prints as well.)
resolves() { grep -Eq 'Address:? +10\.43\.0\.1$' <<<"$(kubectl exec "$fork" -- nslookup kubernetes.default.svc.cluster.local 2>&1)"; }
until_ok 90 resolves || fail "$fork cannot resolve a Service: $(kubectl exec "$fork" -- cat /etc/resolv.conf)"
say "a copy resolves Services through the mesh"

# Whoever may create pods cannot write the ReplicaSet in as a pod's owner and so be given a replica's memory
# (deploy/install.yaml's admission policy). Tried as the cluster's admin, with a replica's own labels and owner; a dry
# run goes through admission and makes nothing.
forged=$(kubectl get pod "$source" -o json | jq '{apiVersion, kind, spec,
  metadata: {name: "forged", labels: .metadata.labels, annotations: .metadata.annotations, ownerReferences: .metadata.ownerReferences}}')
refused=$(kubectl create --dry-run=server -f - <<<"$forged" 2>&1) && fail "a forged pod was accepted: $refused"
[[ $refused == *"ValidatingAdmissionPolicy 'vx-karpenter-fork'"* ]] || fail "the forged pod was refused for another reason: $refused"
say "a forged pod that names warm's ReplicaSet as its owner is refused by the API server"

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
# 200 queries of the index, one after another, from another machine of the network.
load() { # pod
  vx machine exec "$SERVER" -- sh -c 'i=0; while [ $i -lt 200 ]; do wget -qO /dev/null -T 30 "$0" || exit 1; i=$((i+1)); done' \
    "http://$(address "$1"):8080/?search"
}
burst() { # app: scales it from 1 to 1+N, and says how long it took and what memory it took
  local a0 a1 a2 n0 p0 r0 n1 p1 r1 old p
  old=$(ready_pods "$1")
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
  # And once the new replicas have done some work: the memory a copy writes to is no longer shared.
  for p in $(ready_pods "$1" | grep -vxF "$old"); do load "$p" || fail "$p does not answer under load"; done
  a2=$(kib_available)
  say "$1 burst: after load (200 requests to each of the $N new replicas): host memory available is down $(mib $((a0 - a2))) MiB from before the burst, $(mib $(((a0 - a2) / N))) MiB a replica"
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
forked_one() { grep -qx "$1" <<<"$(events Forked)"; }
until_ok 30 forked_count || fail "$(events Forked | wc -l) replicas were restored in all, wanted $((3 + N))"

kubectl delete deployment warm --wait=true >/dev/null
# (The point that point_cost takes, should it have stayed, is not one of a template.)
gone() { [[ $(vx point list --json | jq '[.points[] | select(.name != "cost")] | length') == 0 ]]; }
until_ok 240 gone || fail "the point stayed after its template had no pods"
say "the point was removed with its template's last pod"

until_ok 240 only 1 || fail "$(machines) machines are left, wanted the server's alone"
deployment cold ''
until_ok 600 readied cold 1 || fail "the first cold replica is not Ready"
ask_all cold
burst cold
say "the same $N replicas took $(mib "$forked_used") MiB of the host's memory forked and $(mib "$used") MiB cold (the first replica of each, and the point, not counted)"
# What a point of one warm replica costs the server. virtax reports no size for a point, so the host is read: its disk
# and its available memory, before and after. Other things write to the disk too. Nothing else depends on this.
disk_mib() { sync; df -B1M --output=used / | tail -1 | tr -d ' '; }
point_cost() {
  local m a0 a1 d0 d1 point
  m=$(vx machine list --json | jq -er '[.machines[] | select(.name | startswith("default-cold-"))][0].id') || return 1
  a0=$(kib_available) && d0=$(disk_mib) || return 1
  point=$(vx machine capture "$m" --name cost --json | jq -er .id) || return 1
  timeout 300 vx point wait "$point" >/dev/null || return 1
  d1=$(disk_mib) && a1=$(kib_available) || return 1
  say "point cost: host disk used grew by $((d1 - d0)) MiB, $( ((a0 > a1)) && echo "memory available fell by $(mib $((a0 - a1))) MiB" || echo "its effect on available memory was too small to read") (one cold replica of 768 MiB, captured with vx machine capture; read from the host)"
  vx point remove "$point" >/dev/null || return 1
}
kubectl scale deployment cold --replicas 1 >/dev/null
until_ok 180 only 2 || fail "$(machines) machines are left, wanted 2"
until_ok 60 readied cold 1 || fail "the cold replica left over is not Ready"
point_cost || say "point cost: not measured"

kubectl delete deployment cold --wait=true >/dev/null
until_ok 300 only 1 || fail "$(machines) machines are left, wanted the server's alone"

# --- One replica alone, cold and forked, several times over: each time a new Deployment, whose first replica is booted
# from the image (which virtax has) and whose second is restored from the first one's point.
# Median and range of the numbers given.
spread() {
  printf '%s\n' "$@" | sort -g | awk -v all="$*" '{v[NR]=$1} END{m = NR%2 ? v[(NR+1)/2] : (v[NR/2]+v[NR/2+1])/2
    printf "median %g s, range %g to %g s over %d runs (%s)", m, v[1], v[NR], NR, all}'
}
pointed_of() { grep -qx "$1" <<<"$(events ForkPointReady)"; }
colds=() forks=()
for i in 1 2 3; do
  t=$(now)
  deployment "one$i" 'vx-karpenter.dev/fork: "true"'
  until_ok 600 readied "one$i" 1 || fail "run $i: the cold replica is not Ready"
  colds+=("$(since "$t")")
  one=$(ready_pods "one$i")
  until_ok 300 pointed_of "$one" || fail "run $i: no point of $one"
  t=$(now)
  kubectl scale deployment "one$i" --replicas 2 >/dev/null
  until_ok 300 readied "one$i" 2 || fail "run $i: the second replica is not Ready"
  forks+=("$(since "$t")")
  other=$(ready_pods "one$i" | grep -vx "$one")
  until_ok 30 forked_one "$other" || fail "run $i: $other was not restored from the point"
  say "run $i: one replica cold in ${colds[-1]} s, one forked in ${forks[-1]} s"
  kubectl delete deployment "one$i" --wait=true >/dev/null
  until_ok 300 only 1 || fail "$(machines) machines are left, wanted the server's alone"
  until_ok 240 gone || fail "the point of run $i stayed"
done
say "single replica, cold: $(spread "${colds[@]}")"
say "single replica, forked: $(spread "${forks[@]}")"

# --- Sleep and wake, of one replica, so that which one answers is never in question. A request is timed while it is
# awake, and then one that has to wake it: both to the Service's own address, so that no name is looked up.
kubectl rollout status -n vx-system ds/vx-watch --timeout=120s >/dev/null || fail "the watcher does not run"
deployment sleepy 'vx-karpenter.dev/sleep-after: "20s"'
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
sleeper=$(ready_pods sleepy)
until_ok 60 readied caller 1 || fail "the calling pod is not Ready"
service=$(kubectl get service sleepy -o 'jsonpath={.spec.clusterIP}')
# One line: the seconds before and after, and the answer.
call() {
  kubectl exec caller -- sh -c 'read a x </proc/uptime; r=$(wget -qO- -T 60 "http://$0:8080/") || exit 1
    read b x </proc/uptime; echo "$a $b $r"' "$service"
}
took() { awk '{printf "%.2f", $2-$1}' <<<"$1"; }
# The pod whose address an answer says it came from.
answered_by() {
  kubectl get pods -o json | jq -r --arg ip "$(cut -d' ' -f3- <<<"$1" | jq -r '.addresses[0]')" '.items[] | select(.status.podIP == $ip) | .metadata.name'
}

# The phases virtax has the sleepy machines in, sorted, on one line.
phases() {
  vx machine list --json | jq -r '.machines[] | select(.name | startswith("default-sleepy-"))
    | (.phase // "stopped") | tostring | ascii_downcase | sub("^phase_"; "")' | sort | tr '\n' ' '
}
in_phases() { [[ $(phases) == "$1" ]]; }
endpoints() { kubectl get endpointslices -l kubernetes.io/service-name=sleepy -o json | jq '[.items[].endpoints[]? | select(.conditions.ready)] | length'; }

until_ok 90 call || fail "the calling pod cannot reach the Service"
awake=()
for i in 1 2 3 4 5; do
  answer=$(call) || fail "no answer while awake"
  [[ $(answered_by "$answer") == "$sleeper" ]] || fail "not answered by $sleeper: $answer"
  awake+=("$(took "$answer")")
done
say "awake: $(spread "${awake[@]}" | sed 's/ runs / requests /'), answered by $sleeper"

t=$(now)
until_ok 180 in_phases 'hibernated ' || fail "not asleep: virtax has it $(phases)"
say "$sleeper hibernated $(since "$t") s after it was last asked (asleep after 20 s idle); virtax: $(phases)"
read -r n p r <<<"$(vmms)"
say "asleep: $n virtax-vmm processes on the host"
sleep 15
in_phases 'hibernated ' || fail "something woke it: virtax has it $(phases)"
[[ $(ready_pods sleepy | wc -l) == 1 && $(endpoints) == 1 ]] ||
  fail "asleep, $(ready_pods sleepy | wc -l) pods are Ready and $(endpoints) endpoints"
say "15 s later: still hibernated, the pod Ready and among the Service's endpoints"

answer=$(call) || fail "no answer through the Service from a sleeping pod"
[[ $(answered_by "$answer") == "$sleeper" ]] || fail "not answered by $sleeper: $answer"
say "request to the sleeping Service answered in $(took "$answer") s by $sleeper: $(cut -d' ' -f3- <<<"$answer")"
say "after the request virtax has it: $(phases)"
[[ $(phases) == 'running ' ]] || fail "it is not running after the request"
woken() { [[ -n $(events Woken) ]]; }
until_ok 30 woken || fail "no Woken event"
kubectl get events --field-selector reason=Woken -o json | jq -r '.items[] | .involvedObject.name + " " + .message' | tee -a "$RESULTS"
answer=$(call) || fail "no second answer"
say "the next request answered in $(took "$answer") s by $(answered_by "$answer")"

# A sleeping pod whose annotation is taken off is woken, and one that is deleted asleep is woken to be stopped.
until_ok 180 in_phases 'hibernated ' || fail "not asleep again: virtax has it $(phases)"
kubectl annotate pod "$sleeper" vx-karpenter.dev/sleep-after- >/dev/null
until_ok 60 in_phases 'running ' || fail "not woken when its annotation was removed: virtax has it $(phases)"
say "$sleeper was woken when its sleep annotation was removed"
kubectl annotate pod "$sleeper" vx-karpenter.dev/sleep-after=20s >/dev/null
until_ok 180 in_phases 'hibernated ' || fail "not asleep a third time: virtax has it $(phases)"
kubectl delete deployment sleepy --wait=true >/dev/null
kubectl delete service sleepy >/dev/null
kubectl delete pod caller --wait=true >/dev/null
until_ok 300 only 1 || fail "$(machines) machines are left after a sleeping pod was deleted: $(phases)"
say "the pod deleted while asleep is gone with its machine"
say "PASSED"

# --- A real application, unmodified: Spring PetClinic's REST server from its public image, a JVM with an in-memory
# database. It is in a shell of its own: whatever happens to it, what is above stands.
PETCLINIC=docker.io/springcommunity/spring-petclinic-rest:3.4.3
petclinic() {
  local t p source copy a b prime
  prime=$(vx disk from-image "$PETCLINIC" --name prime-petclinic --json | jq -r .id)
  timeout 300 vx disk wait "$prime" >/dev/null || fail "virtax cannot fetch $PETCLINIC"
  vx disk remove "$prime" >/dev/null || true
  t=$(now)
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: petclinic}
spec:
  replicas: 1
  selector: {matchLabels: {app: petclinic}}
  template:
    metadata:
      labels: {app: petclinic}
      annotations: {vx-karpenter.dev/fork: "true"}
    spec:
      nodeName: virtax
      tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
      enableServiceLinks: false
      automountServiceAccountToken: false
      terminationGracePeriodSeconds: 5
      containers:
        - name: petclinic
          image: $PETCLINIC
          resources: {limits: {cpu: "2", memory: 1Gi}}
          readinessProbe: {httpGet: {path: /petclinic/actuator/health, port: 9966}, periodSeconds: 1, timeoutSeconds: 5, failureThreshold: 600}
YAML
  until_ok 300 readied petclinic 1 || fail "petclinic is not Ready"
  say "petclinic: cold replica Ready after $(since "$t") s (one run)"
  source=$(ready_pods petclinic)
  until_ok 120 pointed_of "$source" || fail "no point was captured of $source"
  t=$(now)
  kubectl scale deployment petclinic --replicas 2 >/dev/null
  until_ok 180 readied petclinic 2 || fail "the second petclinic replica is not Ready"
  say "petclinic: forked replica Ready after $(since "$t") s (one run)"
  copy=$(ready_pods petclinic | grep -vx "$source")
  until_ok 30 forked_one "$copy" || fail "$copy was not restored from the point"
  vets() { vx machine exec "$SERVER" -- wget -qO- -T 10 "http://$(address "$1"):9966/petclinic/api/vets"; }
  until_ok 60 vets "$copy" || fail "$copy does not answer"
  # A JVM restored a moment ago can take longer than one request's patience.
  answered() { local try; for try in 1 2 3 4 5 6; do vets "$1" && return; sleep 5; done; return 1; }
  a=$(answered "$source") || fail "$source does not answer"
  b=$(answered "$copy") || fail "$copy does not answer"
  # The server keeps each vet's specialties in a set, so their order can differ between two machines with the same data.
  same() { jq -S 'walk(if type == "array" then sort else . end)' <<<"$1"; }
  [[ -n $a && "$(same "$a")" == "$(same "$b")" ]] || fail "$copy answers otherwise than $source: $(diff <(same "$a") <(same "$b") | head -20)"
  say "petclinic: $source and $copy give the same list of $(jq length <<<"$b") vets"
  kubectl delete deployment petclinic --wait=true --timeout=120s >/dev/null
  until_ok 120 only 1 || fail "$(machines) machines are left after petclinic was deleted"
}
set +e
(set -e; petclinic)
real=$?
set -e
failed=0
if ((real == 0)); then say "real app: PASSED"; else say "REAL APP FAILED (the results above do not depend on it)"; failed=1; fi
kubectl delete deployment petclinic --ignore-not-found --wait=true --timeout=120s >/dev/null || true
until_ok 240 only 1 || true
until_ok 240 gone || true

# --- Time to the first answered request, for an AI model server and PetClinic, and the AI server woken by a request.
source e2e/apps.sh
exit "$failed"
