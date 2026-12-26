#!/usr/bin/env bash
# How long does virtax make a wake, or a machine from a point, wait for its memory?
set -euo pipefail
SUFFIX=${SUFFIX:-}
now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.2f", b-a}'; }
say() { echo "$*" | tee -a virtax-change/results.txt; }
in_guest() { timeout 120 vx machine exec "$1" -- "${@:2}"; }
logs_since() { sudo journalctl --since "$1" -o cat --no-pager | grep -E 'layer of memory (was brought|is given up)' | sed 's/\x1b\[[0-9;]*m//g' | cut -c1-400 || true; }
cold_caches() { sync; echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null; }
# A program that holds $MB MiB of random bytes and keeps their checksum in a file, to be computed again after a wake.
FILL='import hashlib,os,signal,time
d=[os.urandom(1<<20) for _ in range(int(os.environ.get("MB","1024")))]
def check(*_):
    h=hashlib.sha256()
    for c in d: h.update(c)
    open("/root/sum.new","w").write(h.hexdigest()); os.rename("/root/sum.new","/root/sum")
signal.signal(signal.SIGUSR1,check); check(); open("/root/pid","w").write(str(os.getpid()))
while True: signal.pause()'

: > virtax-change/results.txt
say "virtax $(vx version 2>&1 | head -1); $(uname -r); $(date -u +%FT%TZ)"
BASE=$(vx disk from-image docker.io/library/python:3.13-slim --name "py-base$SUFFIX" --json | jq -er .id); vx disk wait "$BASE" >/dev/null
copy() { local d; d=$(vx disk copy "$1" --name "$2" --json | jq -er .id); vx disk wait "$d" >/dev/null; echo "$d"; }
for MB in 512 2048; do
  say "== $MB MiB of random memory, machine of $((MB + 1024)) MiB"
  id=$(vx machine create "$(copy "$BASE" "d$MB$SUFFIX")" --name "m$MB$SUFFIX" --cpus 2 --memory "$((MB + 1024))M" --json \
    --command python3 --command -c -- "import os; os.environ['MB']='$MB'; exec($(python3 -c 'import sys; print(repr(sys.argv[1]))' "$FILL"))" | jq -er .id)
  timeout 180 vx machine wait "$id" running >/dev/null
  for _ in $(seq 180); do in_guest "$id" test -s /root/pid 2>/dev/null && break; sleep 1; done
  want=$(in_guest "$id" cat /root/sum)
  for round in 1 2 3; do
    t=$(now); vx machine hibernate "$id" >/dev/null; timeout 300 vx machine wait "$id" hibernated >/dev/null
    say "round $round hibernate: $(since "$t") s"
    sleep 20; cold_caches
    mark=$(date '+%F %T'); t=$(now); vx machine wake "$id" >/dev/null
    timeout 300 vx machine wait "$id" running >/dev/null
    in_guest "$id" true; say "round $round wake to first command: $(since "$t") s"
    t=$(now); in_guest "$id" sh -c 'rm /root/sum; kill -USR1 $(cat /root/pid); while [ ! -f /root/sum ]; do sleep 0.05; done'
    got=$(in_guest "$id" cat /root/sum)
    say "round $round whole memory read back: $(since "$t") s, checksum $([ "$got" = "$want" ] && echo same || echo DIFFERENT)"
    logs_since "$mark" | tee -a virtax-change/results.txt
  done
  # Hibernate again at once, while the memory is still arriving, then check all of it.
  vx machine hibernate "$id" >/dev/null; timeout 300 vx machine wait "$id" hibernated >/dev/null; sleep 20; cold_caches
  vx machine wake "$id" >/dev/null; timeout 300 vx machine wait "$id" running >/dev/null
  t=$(now); vx machine hibernate "$id" >/dev/null 2>virtax-change/err.txt && timeout 300 vx machine wait "$id" hibernated >/dev/null && say "hibernate right after wake: $(since "$t") s" || say "hibernate right after wake: FAILED $(head -c 300 virtax-change/err.txt)"
  cold_caches
  vx machine wake "$id" >/dev/null; timeout 300 vx machine wait "$id" running >/dev/null
  in_guest "$id" sh -c 'rm /root/sum; kill -USR1 $(cat /root/pid); while [ ! -f /root/sum ]; do sleep 0.05; done'
  say "after that, checksum $([ "$(in_guest "$id" cat /root/sum)" = "$want" ] && echo same || echo DIFFERENT)"
  point=$(vx machine capture "$id" --name "p$MB$SUFFIX" --json | jq -er .id); vx point wait "$point" >/dev/null
  vx machine stop "$id" --force --wait >/dev/null
  pdisk=$(vx point get "$point" --json | jq -er '.disks[0].disk'); fdisk=$(copy "$pdisk" "fd$MB$SUFFIX")
  sleep 30; cold_caches
  mark=$(date '+%F %T'); t=$(now)
  f=$(vx machine create "$fdisk" --point "$point" --name "f$MB$SUFFIX" --json | jq -er .id)
  timeout 300 vx machine wait "$f" running >/dev/null
  in_guest "$f" true && say "from point, source stopped, to first command: $(since "$t") s" || say "from point: exec FAILED after $(since "$t") s"
  logs_since "$mark" | tee -a virtax-change/results.txt
  vx machine stop "$f" --force --wait >/dev/null; vx machine remove "$f" --disks all >/dev/null
  vx machine remove "$id" --disks all >/dev/null
  # Points and spare disks would fill the pool over repeated runs.
  vx point remove "$point" >/dev/null 2>&1 || true
  vx disk remove "$fdisk" >/dev/null 2>&1 || true
done
vx disk remove "$BASE" >/dev/null 2>&1 || true
say "all worker log lines about bringing memory:"
sudo journalctl -o cat --no-pager | grep -ciE 'layer of memory was brought' | tee -a virtax-change/results.txt
