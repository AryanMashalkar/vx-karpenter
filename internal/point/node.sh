#!/bin/sh
# Runs inside a machine as its main command. Arguments: MODE SERVER_NAME TOKEN
# MODE: server | cold | template | image
# template: waits to be captured, then joins as it is. image: the same, joining as a node Karpenter waits for.
# A virtax machine's init leaves cgroups unmounted; k3s needs them, as k3d sets them up in Docker.
if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  mkdir -p /sys/fs/cgroup && mount -t cgroup2 none /sys/fs/cgroup
fi
mkdir -p /sys/fs/cgroup/init
for p in $(cat /sys/fs/cgroup/cgroup.procs); do echo "$p" >/sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true; done
for c in $(cat /sys/fs/cgroup/cgroup.controllers); do echo "+$c" >/sys/fs/cgroup/cgroup.subtree_control || true; done
mount --make-rshared /
mkdir -p /var/log
mode=$1 server=$2 token=$3
export PATH="$PATH:/bin/aux"

join() {
  exec k3s agent --server "https://$server:6443" --token "$token" --node-name "$(hostname)" "$@"
}

case $mode in
server)
  exec k3s server --token "$token" --tls-san "$server" \
    --disable traefik --disable servicelb --disable metrics-server --disable-network-policy --egress-selector-mode=disabled
  ;;
cold)
  join
  ;;
template | image)
  born=$(hostname)
  # 1. Join once, so images are pulled and on disk.
  # Tainted, so that the cluster's work does not come here and end up in every node.
  k3s agent --server "https://$server:6443" --token "$token" --node-name "$born" \
    --node-taint=karpenter.vx-karpenter.dev/template:NoSchedule >/var/log/prime.log 2>&1 &
  agent=$!
  while [ ! -e /run/vxk-stop ]; do sleep 0.2; done
  # Some pods come all the same, as a DaemonSet's that tolerates every taint. Their containers, and what they wrote,
  # are removed while containerd still runs.
  k3s crictl rmp -f -a >/var/log/removed.log 2>&1
  # 2. Stop k3s and every container it started.
  kill "$agent"
  wait "$agent" 2>/dev/null
  for p in /proc/[0-9]*; do
    if tr '\0' ' ' <"$p/cmdline" 2>/dev/null | grep -q 'containerd-shim'; then
      for c in $(cat "$p"/task/*/children 2>/dev/null); do kill -9 "$c" 2>/dev/null; done
      kill -9 "${p#/proc/}" 2>/dev/null
    fi
  done
  awk '$2 ~ "^/run/k3s|^/var/lib/kubelet|^/run/netns" {print $2}' /proc/mounts | sort -r |
    while read -r m; do umount -l "$m" 2>/dev/null; done
  ip link del flannel.1 2>/dev/null
  ip link del cni0 2>/dev/null
  # 3. Forget who this node was, and what any pod left: volumes, logs, local-path volumes.
  grep -q ' /var/lib/kubelet/' /proc/mounts && exit 1
  rm -rf /var/lib/kubelet/pods /var/log/pods /var/log/containers /var/lib/rancher/k3s/storage /var/log/prime.log /var/log/removed.log
  echo 3 >/proc/sys/vm/drop_caches 2>/dev/null
  rm -rf /etc/rancher/node /var/lib/kubelet/pki /var/lib/rancher/k3s/agent/*.crt \
    /var/lib/rancher/k3s/agent/*.key /var/lib/rancher/k3s/agent/*.kubeconfig /etc/machine-id
  sync
  touch /run/vxk-ready
  # 4. Wait here. The snapshot is taken now. A fork gets a new host name.
  while [ "$(hostname)" = "$born" ]; do sleep 0.05; done
  tr -d '-' </proc/sys/kernel/random/uuid >/etc/machine-id
  if [ "$mode" = image ]; then
    # The point holds no token that still works. The controller writes this node's own here.
    while [ ! -s /run/vxk-token ]; do sleep 0.05; done
    token=$(cat /run/vxk-token)
    rm -f /run/vxk-token
    # The provider id is how Karpenter knows its node; the taint keeps pods off until it has set the node up.
    join --kubelet-arg="provider-id=virtax://$(hostname)" --node-taint=karpenter.sh/unregistered:NoExecute
  fi
  join
  ;;
esac
