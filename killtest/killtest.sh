#!/usr/bin/env bash
# Make-or-break test: can a k3s node restored from a virtax point join as a NEW node, and how fast?
# Needs: vx (signed in, or VIRTAX_API and VIRTAX_API_KEY set), jq. Run: ./killtest.sh  |  ./killtest.sh clean
set -euo pipefail
cd "$(dirname "$0")"
IMAGE=${IMAGE:-docker.io/rancher/k3s:v1.37.4-k3s1}
FORKS=${FORKS:-3}
TOKEN=vxk-test-token   # throwaway test cluster only
OUT=results.txt

clean() {
  for m in $(vx machine list --json | jq -r '.machines[] | select(.name | startswith("vxk-")) | .id'); do
    vx machine stop "$m" --force --wait >/dev/null 2>&1 || true
    vx machine remove "$m" --disks all >/dev/null || true
  done
  echo "Machines removed. Remove leftover vxk points, disks and the network with: vx point list, vx disk list --unused, vx network list"
}
if [[ ${1:-} == clean ]]; then clean; exit; fi

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.2f", b-a}'; }
say() { echo "$*" | tee -a "$OUT"; }
k() { vx machine exec "$SERVER" -- kubectl "$@"; }
until_ok() { # seconds, command...
  local end=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < end)) || { echo "TIMEOUT: $*" >&2; "$@" 2>&1 | tail -20 >&2; return 1; }
    sleep 0.2
  done
}
node_ready() { [[ $(k get node "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') == True ]]; }
pod_running() { [[ $(k get pod "$1" -o 'jsonpath={.status.phase}') == Running ]]; }
pod_on() { k run "$2" --image=docker.io/library/busybox:1.37 --overrides="{\"spec\":{\"nodeName\":\"$1\"}}" --command -- sleep 86400 >/dev/null; }

drop() { vx machine stop "$1" --force --wait >/dev/null && vx machine remove "$1" --disks all >/dev/null; }
start() { # name disk mode
  local id
  id=$(vx machine create "$2" --name "$1" --cpus 2 --memory "${MEM:-1G}" --net "eth0=$NET" --json \
    --command /bin/sh --command -c -- 'while [ ! -f /vxk-go ]; do sleep 0.1; done; /bin/sh /vxk-node.sh "$@"; echo "node.sh ended with $?"; sleep 3600' vxk "$3" "${SRV:-vxk-server}" "$TOKEN" | jq -r .id)
  timeout 180 vx machine wait "$id" running >/dev/null
  vx machine fs write "$id" /vxk-node.sh --input ../internal/point/node.sh >/dev/null
  vx machine exec "$id" -- touch /vxk-go
  echo "$id"
}

: >"$OUT"
say "k3s image: $IMAGE   date: $(date -u +%FT%TZ)"
NET=$(vx network create --name "vxk-net-$$" --json | jq -r .id)
BASE=$(vx disk from-image "$IMAGE" --name "vxk-base-$$" --json | jq -r .id)
vx disk wait "$BASE" >/dev/null
disk() { local d; d=$(vx disk copy "$BASE" --name "$1-boot-$$" --json | jq -r .id); vx disk wait "$d" >/dev/null; echo "$d"; }

d=$(disk vxk-server)
SERVER=$(MEM=2G start vxk-server "$d" server)
until_ok 300 k get node vxk-server
until_ok 300 node_ready vxk-server
until_ok 120 k get serviceaccount default
say "server ready"
# Join by address: whether a machine's name resolves from another machine is not something to rely on here.
SRV=$(k get node vxk-server -o 'jsonpath={.status.addresses[?(@.type=="InternalIP")].address}')
say "server address: $SRV"
pod_on vxk-server anchor
until_ok 180 pod_running anchor
ANCHOR_IP=$(k get pod anchor -o 'jsonpath={.status.podIP}')

# Baseline: a cold node, from "create" to Ready and to a running pod.
d=$(disk vxk-cold)
t=$(now); COLD=$(start vxk-cold "$d" cold)
until_ok 300 node_ready vxk-cold; say "cold node Ready: $(since "$t") s"
pod_on vxk-cold cold-pod; until_ok 180 pod_running cold-pod; say "cold pod Running: $(since "$t") s"
k delete pod cold-pod --wait=false >/dev/null; k delete node vxk-cold >/dev/null; drop "$COLD"

# Template: join once, wipe identity, snapshot.
TPL=$(start vxk-template "$(disk vxk-template)" template)
until_ok 300 node_ready vxk-template
pod_on vxk-template prime; until_ok 180 pod_running prime
k delete pod prime --wait=true >/dev/null
vx machine exec "$TPL" -- touch /run/vxk-stop
until_ok 120 vx machine exec "$TPL" -- test -f /run/vxk-ready
k delete node vxk-template >/dev/null
POINT=$(vx machine capture "$TPL" --name "vxk-point-$$" --json | jq -r .id)
vx point wait "$POINT" >/dev/null
PDISK=$(vx point get "$POINT" --json | jq -r '.disks[] | select(.name == "boot") | .disk')
say "point ready: $POINT"
vx machine stop "$TPL" --force --wait >/dev/null

ids=""
for i in $(seq 1 "$FORKS"); do
  # The fair comparison: a node booted from a disk that already has the images, as a prepared cloud image would.
  # Its disk holds the script and the start file, so it is timed from "create", like the restored node.
  b=$(vx disk copy "$PDISK" --name "vxk-baked$i-boot-$$" --json | jq -r .id); vx disk wait "$b" >/dev/null
  t=$(now)
  B=$(vx machine create "$b" --name "vxk-baked$i" --cpus 2 --memory 1G --net "eth0=$NET" --json \
    --command /bin/sh --command -c -- '/bin/sh /vxk-node.sh "$@"; sleep 3600' vxk cold "$SRV" "$TOKEN" | jq -r .id)
  until_ok 300 node_ready "vxk-baked$i"; say "baked$i node Ready: $(since "$t") s"
  pod_on "vxk-baked$i" "baked$i-pod"; until_ok 180 pod_running "baked$i-pod"; say "baked$i pod Running: $(since "$t") s"
  k delete pod "baked$i-pod" --wait=false >/dev/null; k delete node "vxk-baked$i" >/dev/null; drop "$B"

  d=$(vx disk copy "$PDISK" --name "vxk-fork$i-boot-$$" --json | jq -r .id); vx disk wait "$d" >/dev/null
  t=$(now)
  F=$(vx machine create "$d" --point "$POINT" --name "vxk-fork$i" --net "eth0=$NET" --json | jq -r .id)
  until_ok 300 node_ready "vxk-fork$i"; say "fork$i node Ready: $(since "$t") s"
  pod_on "vxk-fork$i" "fork$i-pod"; until_ok 180 pod_running "fork$i-pod"; say "fork$i pod Running: $(since "$t") s"
  until_ok 30 k exec "fork$i-pod" -- ping -c 1 -W 2 "$ANCHOR_IP" && say "fork$i pod network across nodes: ok" || say "fork$i pod network across nodes: FAILED"
  id=$(vx machine exec "$F" -- cat /etc/machine-id); ids+="$id"$'\n'
  k delete pod "fork$i-pod" --wait=false >/dev/null; k delete node "vxk-fork$i" >/dev/null; drop "$F"
done
unique=$(printf '%s' "$ids" | sort -u | wc -l)
say "distinct machine-ids: $unique of $FORKS"
say "DONE. Send results.txt. Clean up with ./killtest.sh clean"
