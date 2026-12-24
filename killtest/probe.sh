#!/usr/bin/env bash
# Finds which images' machines answer. Temporary.
set -uo pipefail
NET=$(vx network create --name probe --json | jq -r .id)
try() { # label image command...
  local label=$1 image=$2 base id t; shift 2
  echo "=== $label ($image)"
  base=$(timeout 200 vx disk from-image "$image" --name "probe-$label" --json | jq -r .id)
  timeout 200 vx disk wait "$base" >/dev/null || { echo "$label: disk not ready"; return; }
  id=$(timeout 60 vx machine create "$base" --name "$label" --cpus 2 --memory 2G --net "eth0=$NET" --json -- "$@" | jq -r .id)
  t=$SECONDS
  until timeout 10 vx machine exec "$id" -- true >/dev/null 2>&1; do
    if ((SECONDS - t > 90)); then
      echo "$label: NO ANSWER after 90 s"; timeout 20 vx machine get "$id"
      sudo journalctl --since "-2min" --no-pager | grep -E "virtax-(worker|vmm)|kernel:" | grep -v network | tail -30 | cut -c1-400
      sudo dmesg | grep -iE "kvm|virtax|vmx|segfault|oom" | tail -30
      break
    fi
    sleep 1
  done
  ((SECONDS - t > 90)) || { echo "$label: answered after $((SECONDS - t)) s"; timeout 20 vx machine exec "$id" -- uname -a; }
  timeout 60 vx machine stop "$id" --force --wait >/dev/null; timeout 60 vx machine remove "$id" --disks all >/dev/null
}
try alpine docker.io/library/alpine:3.22 sleep 3600
try k3s docker.io/rancher/k3s:v1.37.4-k3s1 -c 'sleep 3600'
