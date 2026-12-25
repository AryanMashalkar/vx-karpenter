# Sourced by e2e.sh once the autoscaler's rounds have passed: installs vx-kubelet and vx-console from deploy/, then
# does through the console's API what its page does, while recording what the page would be shown. So the console runs
# with its own ServiceAccount's rights and no others.
echo "--- console"
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/install.yaml |
  kubectl apply -f - >/dev/null
until_ok 180 node_ready virtax || { kubectl get pods -n vx-system -o wide; exit 1; }
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/console.yaml |
  kubectl apply -f - >/dev/null
kubectl rollout status deployment vx-console -n vx-system --timeout=180s >/dev/null ||
  { kubectl describe pods -n vx-system -l app=vx-console | tail -30; exit 1; }
kubectl port-forward -n vx-system deploy/vx-console 8484:8484 >e2e/port-forward.log 2>&1 &
FORWARD=$!
TUNNEL="$TUNNEL $FORWARD" # so that the exit trap ends it too
console_token() { kubectl logs -n vx-system deploy/vx-console | sed -n 's/.*#token=\([0-9a-f]*\).*/\1/p' | grep .; }
until_ok 60 console_token
VX_CONSOLE_TOKEN=$(console_token)
export VX_CONSOLE_TOKEN
echo "::add-mask::$VX_CONSOLE_TOKEN"
api() { # path, body
  curl -fsS --max-time 60 -H "X-VX-Token: $VX_CONSOLE_TOKEN" ${2:+-H 'Content-Type: application/json' --data "$2"} "http://127.0.0.1:8484/$1"
}
until_ok 60 curl -fsS -o /dev/null http://127.0.0.1:8484/
[[ $(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8484/api/stream) == 401 ]] ||
  { say "FAILED: the console's stream is open without a token"; exit 1; }

go build -o e2e/vx-console ./cmd/vx-console
e2e/vx-console record -out e2e/console-recording.jsonl &
RECORD=$!
sleep 3

demo_running() { [[ $(kubectl get pods -n vx-demo -l app=work -o json | jq '[.items[] | select(.status.phase == "Running")] | length') == "$1" ]]; }
demo_pods() { [[ $(kubectl get pods -n vx-demo -l "$1" -o name | wc -l) == "$2" ]]; }
t=$(now)
api api/scale '{"replicas":2}' >/dev/null
until_ok 240 demo_running 2
say "console: scaled up through its API, 2 pods Running on restored nodes in $(since "$t") s"

t=$(now)
VM=$(api api/machines '{}' | jq -r '.pod' | cut -d/ -f2)
vm_running() { [[ $(kubectl get pod -n vx-demo "$VM" -o 'jsonpath={.status.phase}') == Running ]]; }
until_ok 240 vm_running
say "console: a pod machine made through its API was Running in $(since "$t") s"
vm_exec() { api api/exec "{\"pod\":\"$VM\",\"command\":\"echo from-the-console; uname -r\"}" | jq -e '.output | contains("from-the-console")'; }
until_ok 60 vm_exec
vm_logs() { api "api/logs?pod=$VM" | jq -e '.output | contains("a virtax machine is up")'; }
until_ok 60 vm_logs
say "console: exec and logs work with the console's own rights"
sleep 5
api api/delete "{\"pod\":\"$VM\"}" >/dev/null
until_ok 120 demo_pods app.kubernetes.io/managed-by=vx-console 0

t=$(now)
api api/scale '{"replicas":0}' >/dev/null
until_ok 300 gone
say "console: scaled to 0 through its API, nodes and machines removed in $(since "$t") s"
sleep 3
kill -INT "$RECORD"
wait "$RECORD"
entries=$(wc -l <e2e/console-recording.jsonl)
((entries > 10)) || { say "FAILED: the recording has only $entries lines"; exit 1; }
say "console: recorded $entries lines to e2e/console-recording.jsonl"
