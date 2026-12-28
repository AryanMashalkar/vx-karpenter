#!/usr/bin/env bash
# Stock virtax, pushed the way Headstart uses it and a little harder: many machines from one point at once, and
# operations that overlap. Every step that fails or gives wrong memory is a line starting FOUND.
set -uo pipefail
OUT=e2e/stress-results.txt
: >"$OUT"
say() { echo "$*" | tee -a "$OUT"; }
found() { say "FOUND: $*"; vx machine list 2>&1 | head -20; sudo journalctl --since "3 min ago" -o cat --no-pager | grep -E 'WARN|ERROR|panic' | tail -25; sudo dmesg | grep -iE 'BUG:|Oops|virtax|hung|lockup' | tail -10; }
FILL='import hashlib,os,signal,time
d=[os.urandom(1<<20) for _ in range(int(os.environ.get("MB","1024")))]
def check(*_):
    h=hashlib.sha256()
    for c in d: h.update(c)
    open("/root/sum.new","w").write(h.hexdigest()); os.rename("/root/sum.new","/root/sum")
signal.signal(signal.SIGUSR1,check); check(); open("/root/pid","w").write(str(os.getpid()))
while True: signal.pause()'

run() { timeout 120 vx machine exec "$1" -- "${@:2}"; }
checksum() { run "$1" sh -c 'rm -f /root/sum; kill -USR1 $(cat /root/pid); while [ ! -f /root/sum ]; do sleep 0.05; done; cat /root/sum'; }
check() { local got; got=$(checksum "$1" 2>&1) || { found "$2: no answer from the machine: ${got:0:300}"; return 1; }
  [[ $got == "$want" ]] || { found "$2: memory differs"; return 1; }; }
is() { timeout 200 vx machine wait "$1" "$2" >/dev/null 2>&1; }
phase() { vx machine get "$1" --json | jq -r .phase; }
gone() { vx machine stop "$1" --force --wait >/dev/null 2>&1; vx machine remove "$1" --disks all >/dev/null 2>&1; }

say "virtax $(vx version 2>&1 | head -1); $(uname -r); $(date -u +%FT%TZ)"
BASE=$(vx disk from-image docker.io/library/python:3.13-slim --name stress-base --json | jq -er .id); vx disk wait "$BASE" >/dev/null
disk=$(vx disk copy "$BASE" --name stress-disk --json | jq -er .id); vx disk wait "$disk" >/dev/null
id=$(vx machine create "$disk" --name stress --cpus 2 --memory 768M --json \
  --command python3 --command -c -- "import os; os.environ['MB']='384'; exec($(python3 -c 'import sys; print(repr(sys.argv[1]))' "$FILL"))" | jq -er .id)
is "$id" running
for _ in $(seq 180); do run "$id" test -s /root/pid 2>/dev/null && break; sleep 1; done
want=$(run "$id" cat /root/sum)

say "== 1. hibernate and wake, 25 times, the wake asked for at once, sometimes before it has finished going to sleep"
for i in $(seq 25); do
  e=$(vx machine hibernate "$id" 2>&1 >/dev/null) || { found "1.$i hibernate refused: $e"; break; }
  if ((i % 2)); then is "$id" hibernated || { found "1.$i did not hibernate, it is $(phase "$id")"; break; }
  else sleep "0.$((RANDOM % 9))"; fi
  e=$(vx machine wake "$id" 2>&1 >/dev/null) || { say "1.$i wake while going to sleep refused: ${e:0:200}"; is "$id" hibernated; vx machine wake "$id" >/dev/null; }
  is "$id" running || { found "1.$i did not wake, it is $(phase "$id")"; break; }
  sleep 1; [[ $(phase "$id") == *[Hh]ibernat* ]] && say "1.$i it went back to sleep after it was woken: $(phase "$id")" && vx machine wake "$id" >/dev/null && is "$id" running
  check "$id" "1.$i after waking" || break
done
say "== 2. eight machines from one point at once, five times"
for r in $(seq 5); do
  point=$(vx machine capture "$id" --name "stress-p$r" --json | jq -er .id) && vx point wait "$point" >/dev/null || { found "2.$r capture failed"; break; }
  pdisk=$(vx point get "$point" --json | jq -er '.disks[0].disk')
  made=()
  for n in $(seq 8); do
    ( d=$(vx disk copy "$pdisk" --name "s$r-$n-d" --json | jq -er .id) && vx disk wait "$d" >/dev/null &&
      vx machine create "$d" --point "$point" --name "s$r-$n" --json | jq -er .id >"/tmp/s$r-$n" ) 2>"/tmp/s$r-$n.err" &
  done
  # And the source is captured again and put to sleep while they are being made.
  vx machine hibernate "$id" >/dev/null 2>&1; wait
  for n in $(seq 8); do
    c=$(cat "/tmp/s$r-$n" 2>/dev/null) || { found "2.$r copy $n was not made: $(head -c 300 "/tmp/s$r-$n.err")"; continue; }
    is "$c" running || { found "2.$r copy $n is $(phase "$c"), not running"; gone "$c"; continue; }
    made+=("$c")
  done
  # The point is removed while its copies have only just started.
  vx point remove "$point" >/dev/null 2>&1 || say "2.$r the point cannot be removed while in use"
  for c in "${made[@]}"; do check "$c" "2.$r copy $c"; done
  say "2.$r $(echo ${#made[@]}) of 8 copies answered"
  for c in "${made[@]}"; do gone "$c" & done; wait
  is "$id" hibernated; vx machine wake "$id" >/dev/null 2>&1; is "$id" running || { found "2.$r the source did not wake"; break; }
  check "$id" "2.$r source" || break
done
say "== 3. capture, then hibernate before the point is complete; then the machine is removed and a copy made of it"
for r in $(seq 6); do
  point=$(vx machine capture "$id" --name "stress-q$r" --json | jq -er .id) || { found "3.$r capture refused"; continue; }
  e=$(vx machine hibernate "$id" 2>&1 >/dev/null) || say "3.$r hibernate during a capture refused: ${e:0:200}"
  timeout 200 vx point wait "$point" >/dev/null || found "3.$r the point never became ready"
  # A hibernation that was accepted is waited for: waking first would race it.
  [[ -z $e ]] && { is "$id" hibernated || found "3.$r did not hibernate, it is $(phase "$id")"; }
  [[ $(phase "$id") == *[Hh]ibernat* ]] && vx machine wake "$id" >/dev/null 2>&1
  is "$id" running || { found "3.$r the source is $(phase "$id")"; break; }
  check "$id" "3.$r source after capture and hibernate" || break
  vx point remove "$point" >/dev/null 2>&1
done
say "== end: $(grep -c '^FOUND' "$OUT") found"
