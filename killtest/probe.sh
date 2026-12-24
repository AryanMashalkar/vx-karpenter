#!/usr/bin/env bash
# Finds which part of a machine's set-up keeps init from answering. Temporary.
set -uo pipefail
K3S=docker.io/rancher/k3s:v1.37.4-k3s1
NET=$(vx network create --name probe --json | jq -r .id)
try() { # label, create arguments...
  local label=$1 id t=$SECONDS; shift
  echo "=== $label"
  id=$(vx machine create "$@" --name "$label" --cpus 2 --memory 2G --net "eth0=$NET" --json --command /bin/sleep --command 3600 | jq -r .id)
  until vx machine exec "$id" -- true >/dev/null 2>&1; do
    if ((SECONDS - t > 90)); then
      echo "$label: NO ANSWER after 90 s"; vx machine get "$id"
      timeout 15 script -qc "vx machine console $id" /dev/null </dev/null | tail -60
      sudo journalctl --since "-3min" --no-pager | grep -iE "vmm|init|$id|panic|kvm" | tail -60
      break
    fi
    sleep 1
  done
  ((SECONDS - t > 90)) || echo "$label: answered after $((SECONDS - t)) s"
  vx machine stop "$id" --force --wait >/dev/null; vx machine remove "$id" --disks all >/dev/null
}
try alpine-image docker.io/library/alpine:3.22
try k3s-image "$K3S"
BASE=$(vx disk from-image "$K3S" --name probe-base --json | jq -r .id); vx disk wait "$BASE" >/dev/null
try k3s-disk "$BASE"
