# Sourced last by e2e/fork.sh, and uses its functions. For an AI model server and for PetClinic, both public images
# run unmodified: the seconds from kubectl scale to the first answered real request, cold and forked; then the AI
# server asleep, woken by a request. Each section is a shell of its own, so that one that fails hides nothing.

# Kokoro-FastAPI, text to speech on CPU: PyTorch with the Kokoro-82M model baked into the image. It listens only once
# the model is loaded and warmed up. (https://github.com/remsky/Kokoro-FastAPI)
AI=ghcr.io/remsky/kokoro-fastapi-cpu:v0.9.0

# The real request of each, as a script for busybox sh whose $0 is host:port. It prints only if answered properly.
AI_ASK='wget -qO /tmp/answer -T 120 --header "Content-Type: application/json" \
  --post-data "{\"model\":\"kokoro\",\"voice\":\"af_heart\",\"input\":\"The quick brown fox jumps over the lazy dog.\",\"response_format\":\"wav\",\"stream\":false}" \
  "http://$0/v1/audio/speech" && [ "$(head -c 4 /tmp/answer)" = RIFF ] && [ "$(wc -c </tmp/answer)" -gt 10000 ] &&
  echo "a WAV of $(wc -c </tmp/answer) bytes"'
PC_ASK='wget -qO /tmp/answer -T 30 "http://$0/petclinic/api/vets" && grep -q firstName /tmp/answer &&
  echo "the vets, $(wc -c </tmp/answer) bytes"'

prime_image() { # image name
  local id
  id=$(vx disk from-image "$1" --name "$2" --json | jq -r .id)
  timeout 900 vx disk wait "$id" >/dev/null || fail "virtax cannot fetch $1"
  vx disk remove "$id" >/dev/null || true
}

app_deployment() { # name replicas annotations image port health memory
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: $1, labels: {vx-test: app}}
spec:
  replicas: $2
  selector: {matchLabels: {app: $1}}
  template:
    metadata:
      labels: {app: $1, vx-test: app}
      annotations: {$3}
    spec:
      nodeName: virtax
      tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
      enableServiceLinks: false
      automountServiceAccountToken: false
      terminationGracePeriodSeconds: 1
      containers:
        - name: app
          image: $4
          resources: {limits: {cpu: "2", memory: $7}}
          readinessProbe: {httpGet: {path: $6, port: $5}, periodSeconds: 1, timeoutSeconds: 5, failureThreshold: 900}
YAML
}

# The address of the app's pod that is not the one named.
new_address() { # app old
  kubectl get pods -l "app=$1" -o json | jq -r --arg old "$2" '[.items[] | select(.metadata.deletionTimestamp == null
    and .metadata.name != $old) | .status.podIP // empty][0] // empty'
}
# Waits, from another machine of the network, for the new pod to answer its health path, and then asks it the real
# request. One method for cold and forked. Prints the seconds since t, taken when the answer is back.
first_answer() { # t app old port health ask
  local end=$((SECONDS + 420)) ip
  while ((SECONDS < end)); do
    ip=$(new_address "$2" "$3")
    if [[ -n $ip ]] && vx machine exec "$SERVER" -- sh -c "n=0
      until wget -qO /dev/null -T 5 \"http://\$0$5\" 2>/dev/null; do n=\$((n+1)); [ \$n -lt 100 ] || exit 1; sleep 0.1; done
      $6" "$ip:$4" >/dev/null 2>&1; then
      since "$1"
      return
    fi
    sleep 0.1
  done
  return 1
}

# What the AI server's machines say, when one does not answer.
why() {
  set +e
  kubectl get pods -o wide
  for p in $(kubectl get pods -l vx-test=app -o name); do echo "--- $p"; kubectl logs "$p" --tail=400 | grep -v '/health' | tail -30; done
  vx machine list
  for m in $(vx machine list --json | jq -r '.machines[] | select(.name | startswith("default-")) | .name'); do
    echo "=== $m"
    vx machine exec "$m" -- sh -c 'dmesg | tail -20; free -m; ps -o pid,stat,time,comm 2>/dev/null || ps ax' 2>&1
  done
  for ip in $(kubectl get pods -l vx-test=app -o 'jsonpath={.items[*].status.podIP}'); do
    echo "=== asking $ip"
    vx machine exec "$SERVER" -- sh -c 'wget -S -qO- -T 10 "http://$0/health"; echo; time wget -S -qO /tmp/why -T 90 --header "Content-Type: application/json" --post-data "{\"model\":\"kokoro\",\"voice\":\"af_heart\",\"input\":\"Hi.\",\"response_format\":\"wav\",\"stream\":false}" "http://$0/v1/audio/speech"; wc -c /tmp/why' "$ip:8880" 2>&1
  done
  set -e
}
# Three times over, each a new Deployment at no replicas: scaled to 1 (booted from the image, which virtax has), and,
# once that replica's point is there, to 2 (restored from it).
timed() { # label image port health memory ask
  local i d t c f source copy colds=() forks=()
  prime_image "$2" "prime-$1"
  for i in 1 2 3; do
    d=$1-$i
    app_deployment "$d" 0 'vx-karpenter.dev/fork: "true"' "$2" "$3" "$4" "$5"
    t=$(now)
    kubectl scale deployment "$d" --replicas 1 >/dev/null
    c=$(first_answer "$t" "$d" "" "$3" "$4" "$6") || fail "$1 run $i: the cold replica does not answer"
    say "$1 run $i: cold, first answer after kubectl scale: $c s"
    until_ok 600 readied "$d" 1 || fail "$1 run $i: the cold replica is not Ready"
    source=$(ready_pods "$d")
    until_ok 600 pointed_of "$source" || fail "$1 run $i: no point of $source"
    t=$(now)
    kubectl scale deployment "$d" --replicas 2 >/dev/null
    f=$(first_answer "$t" "$d" "$source" "$3" "$4" "$6") || { why; fail "$1 run $i: the second replica does not answer"; }
    until_ok 300 readied "$d" 2 || fail "$1 run $i: the second replica is not Ready"
    copy=$(ready_pods "$d" | grep -vx "$source")
    until_ok 30 forked_one "$copy" || fail "$1 run $i: $copy was not restored from the point"
    colds+=("$c") forks+=("$f")
    say "$1 run $i: first answer after kubectl scale: cold $c s, forked $f s"
    kubectl delete deployment "$d" --wait=true >/dev/null
    until_ok 300 only 1 || fail "$(machines) machines are left, wanted the server's alone"
    until_ok 240 gone || fail "the point of $1 run $i stayed"
  done
  say "$1, kubectl scale to first answer, cold: $(spread "${colds[@]}")"
  say "$1, kubectl scale to first answer, forked: $(spread "${forks[@]}")"
}
ai_timed() { timed ai "$AI" 8880 /health 1536Mi "$AI_ASK"; }
petclinic_timed() { timed petclinic "$PETCLINIC" 9966 /petclinic/actuator/health 1Gi "$PC_ASK"; }

# A hibernated replica of the AI server is asked the real request through its Service. It is still one replica of its
# Deployment, asleep: this is not a start from no replicas.
ai_wake() {
  local i pod service answer cold took=()
  prime_image "$AI" prime-ai-wake
  app_deployment dozing 1 'vx-karpenter.dev/sleep-after: "20s"' "$AI" 8880 /health 1536Mi
  kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: dozing, labels: {vx-test: app}}
spec: {selector: {app: dozing}, ports: [{port: 8880}]}
---
apiVersion: v1
kind: Pod
metadata: {name: asker, labels: {app: asker, vx-test: app}}
spec:
  nodeName: virtax
  tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]
  enableServiceLinks: false
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 1
  containers:
    - name: asker
      image: $REGISTRY/vx-warm:dev
      command: [/bin/sleep, "3600"]
      resources: {limits: {cpu: "1", memory: 256Mi}}
YAML
  until_ok 900 readied dozing 1 || fail "the AI replica that is to sleep is not Ready"
  until_ok 120 readied asker 1 || fail "the calling pod is not Ready"
  pod=$(ready_pods dozing)
  service=$(kubectl get service dozing -o 'jsonpath={.spec.clusterIP}')
  ask() { kubectl exec asker -- sh -c "$AI_ASK" "$service:8880"; }
  until_ok 180 ask || fail "the calling pod gets no answer through the Service"
  dozing() { [[ $(vx machine list --json | jq -r '[.machines[] | select(.name | startswith("default-dozing-"))
    | (.phase // "stopped") | tostring | ascii_downcase | sub("^phase_"; "")] | join(" ")') == hibernated ]]; }
  for i in 1 2 3; do
    until_ok 300 dozing || fail "the AI replica did not hibernate"
    # One line: the seconds before and after, and what came back. Both clock readings are inside the calling pod.
    answer=$(kubectl exec asker -- sh -c 'read a x </proc/uptime; r=$(sh -c "$1" "$0") || exit 1
      read b x </proc/uptime; echo "$a $b $r"' "$service:8880" "$AI_ASK") || { why; fail "no answer from the sleeping AI replica"; }
    took+=("$(awk '{printf "%.2f", $2-$1}' <<<"$answer")")
    say "ai wake $i: the hibernated replica $pod was sent a request and answered in ${took[-1]} s: $(cut -d' ' -f3- <<<"$answer")"
    dozing && fail "virtax still has it hibernated after it answered"
    [[ $(ready_pods dozing) == "$pod" ]] || fail "another replica is there: $(ready_pods dozing)"
  done
  cold=$(sed -n 's/^ai, kubectl scale to first answer, cold: \(median [0-9.]* s\).*/\1/p' "$RESULTS")
  say "ai, request to a hibernated replica (woken, not started from zero replicas) to its answer: $(spread "${took[@]}")"
  say "ai, for comparison, cold from kubectl scale to first answer: ${cold:-not measured}"
}

# A section's leftovers are removed, so that the next one starts with the server's machine alone.
section() { # name function
  local ok
  set +e
  (set -e; "$2")
  ok=$?
  set -e
  if ((ok == 0)); then say "$1: PASSED"; else say "$1: FAILED (the other results do not depend on it)"; failed=1; fi
  kubectl delete deployment,service,pod -l vx-test=app --ignore-not-found --wait=true --timeout=180s >/dev/null || true
  until_ok 240 only 1 || true
  until_ok 240 gone || true
}
section "ai first answer" ai_timed
[[ ${ONLY:-} == apps ]] || section "petclinic first answer" petclinic_timed
section "ai wake" ai_wake
