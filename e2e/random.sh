#!/usr/bin/env bash
# Do machines restored from one virtax point, which is how Headstart makes a forked replica, draw the same random
# numbers? The program draws from every source before the capture, so that whatever keeps state has it already.
# Then, in each copy, the command a pod would give as vx-karpenter.dev/after-fork is run the way vx-kubelet runs it
# (/bin/sh -c, in the copy): it asks the program to reseed, and the copies are drawn from again.
set -euo pipefail
OUT=e2e/random-results.txt
: >"$OUT"
say() { echo "$*" | tee -a "$OUT"; }
DRAW='import os,random,signal,ssl,uuid
def draw():
    return {"kernel, os.urandom": os.urandom(8).hex(), "uuid4": uuid.uuid4().hex[:16],
            "OpenSSL, ssl.RAND_bytes": ssl.RAND_bytes(8).hex(), "Python random module": "%.12f" % random.random(),
            "kernel boot_id": open("/proc/sys/kernel/random/boot_id").read().strip()}
def reseed(*_):
    random.seed()  # from os.urandom
    ssl.RAND_add(os.urandom(32), 32.0)
def write(*_):
    with open("/root/draw.new","w") as f:
        for k,v in draw().items(): f.write(k+"|"+v+"\n")
    os.rename("/root/draw.new","/root/draw")
draw(); signal.signal(signal.SIGUSR1,write); signal.signal(signal.SIGUSR2,reseed); open("/root/pid","w").write(str(os.getpid()))
while True: signal.pause()'

run() { timeout 120 vx machine exec "$1" -- "${@:2}"; }
say "virtax $(vx version 2>&1 | head -1); $(uname -r); $(date -u +%FT%TZ)"
base=$(vx disk from-image docker.io/library/python:3.13-slim --name random-base --json | jq -er .id); vx disk wait "$base" >/dev/null
disk=$(vx disk copy "$base" --name random-disk --json | jq -er .id); vx disk wait "$disk" >/dev/null
id=$(vx machine create "$disk" --name source --cpus 1 --memory 512M --json \
  --command python3 --command -c --command "$DRAW" | jq -er .id)
timeout 200 vx machine wait "$id" running >/dev/null
for _ in $(seq 180); do run "$id" test -s /root/pid 2>/dev/null && break; sleep 1; done
point=$(vx machine capture "$id" --name random-point --json | jq -er .id); vx point wait "$point" >/dev/null
pdisk=$(vx point get "$point" --json | jq -er '.disks[0].disk')
rm -f /tmp/draw.* /tmp/after.*
# The after-fork command: the program reseeds what it keeps itself on SIGUSR2.
HOOK='kill -USR2 $(cat /root/pid) && sleep 0.2'
for n in 1 2 3 4; do
  d=$(vx disk copy "$pdisk" --name "copy-$n-d" --json | jq -er .id); vx disk wait "$d" >/dev/null
  c=$(vx machine create "$d" --point "$point" --name "copy-$n" --json | jq -er .id)
  timeout 200 vx machine wait "$c" running >/dev/null
  run "$c" sh -c 'rm -f /root/draw; kill -USR1 $(cat /root/pid); while [ ! -f /root/draw ]; do sleep 0.05; done; cat /root/draw' >"/tmp/draw.$n"
  run "$c" /bin/sh -c "$HOOK"
  run "$c" sh -c 'rm -f /root/draw; kill -USR1 $(cat /root/pid); while [ ! -f /root/draw ]; do sleep 0.05; done; cat /root/draw' >"/tmp/after.$n"
  say "copy $n: kernel reseeded for a VM fork $(run "$c" sh -c "dmesg | grep -c 'reseeded due to virtual machine fork' || true") times"
done
count() {
  while IFS='|' read -r name _; do
    values=$(for n in 1 2 3 4; do grep -F "$name|" "/tmp/$1.$n" | cut -d'|' -f2; done)
    say "$name: $(sort -u <<<"$values" | wc -l) different values ($(tr '\n' ' ' <<<"$values"))"
  done <"/tmp/$1.1"
}
say "First draw in each of 4 copies of one point:"
count draw
say "After the after-fork command ($HOOK) in each copy:"
count after
# The test: with the command, OpenSSL and the random module differ in every copy.
for name in "OpenSSL, ssl.RAND_bytes" "Python random module"; do
  n=$(for c in 1 2 3 4; do grep -F "$name|" "/tmp/after.$c" | cut -d'|' -f2; done | sort -u | wc -l)
  [ "$n" -eq 4 ] || { say "FAILED: $name has $n different values after the command"; exit 1; }
done
say PASSED
