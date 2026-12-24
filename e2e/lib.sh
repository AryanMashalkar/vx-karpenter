# Shared by the end-to-end scripts: a virtax machine running a k3s server, reached through a tunnel.
IMAGE=${IMAGE:-docker.io/rancher/k3s:v1.37.4-k3s1}
TOKEN=vxk-test-token # throwaway test cluster only

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.2f", b-a}'; }
say() { echo "$*" | tee -a "$RESULTS"; }
until_ok() { # seconds, command...
  local end=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < end)) || { echo "TIMEOUT: $*" >&2; "$@" 2>&1 | tail -20 >&2; return 1; }
    sleep 0.2
  done
}
node_ready() { [[ $(kubectl get node "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') == True ]]; }
running() { [[ $(kubectl get pods -l app=work -o json | jq '[.items[] | select(.status.phase == "Running")] | length') == "$1" ]]; }
start() { # name memory mode server
  local disk id
  disk=$(vx disk copy "$BASE" --name "$1-boot" --json | jq -r .id)
  vx disk wait "$disk" >/dev/null
  id=$(vx machine create "$disk" --name "$1" --cpus 2 --memory "$2" --net "eth0=$NET" --json \
    --command /bin/sh --command -c -- 'while [ ! -f /vxk-go ]; do sleep 0.1; done; /bin/sh /vxk-node.sh "$@"; echo "node.sh ended with $?"; sleep 3600' vxk "$3" "$4" "$TOKEN" | jq -r .id)
  timeout 180 vx machine wait "$id" running >/dev/null
  vx machine fs write "$id" /vxk-node.sh --input internal/point/node.sh >/dev/null
  vx machine exec "$id" -- touch /vxk-go
  echo "$id"
}

# Builds this repository's image and puts it in the server's containerd, as docker.io/library/vx-kubelet:dev.
load_image() {
  docker build -q -t docker.io/library/vx-kubelet:dev . >/dev/null
  docker save -o /tmp/vx-kubelet.tar docker.io/library/vx-kubelet:dev
  vx machine fs write "$SERVER" /tmp/vx-kubelet.tar --input /tmp/vx-kubelet.tar >/dev/null
  vx machine exec "$SERVER" -- ctr -n k8s.io images import /tmp/vx-kubelet.tar >/dev/null
}
# The Secret the programs read, for use inside the cluster: needs IP, with [cluster.api] in virtax's cluster.toml.
virtax_secret() {
  kubectl create namespace vx-system >/dev/null
  kubectl create secret generic virtax -n vx-system --from-literal=api="https://api.${IP//./-}.sslip.io" \
    --from-literal=key="$VIRTAX_API_KEY" --from-literal=network="$NET" --from-file=ca="$HOME/virtax/.virtax-state/ca.pem" >/dev/null
}

# Sets NET, BASE, SERVER, TUNNEL, ADDRESS and KUBECONFIG.
server() {
  NET=$(vx network create --name e2e --json | jq -r .id)
  BASE=$(vx disk from-image "$IMAGE" --name e2e-base --json | jq -r .id)
  vx disk wait "$BASE" >/dev/null
  SERVER=$(start e2e-server 2G server e2e-server)
  vx machine tunnel "$SERVER" 6443 --listen 127.0.0.1:6443 >e2e/tunnel.log 2>&1 &
  TUNNEL=$!
  export KUBECONFIG=$PWD/e2e/kubeconfig
  until_ok 300 vx machine exec "$SERVER" -- test -f /etc/rancher/k3s/k3s.yaml
  (umask 077; vx machine exec "$SERVER" -- cat /etc/rancher/k3s/k3s.yaml >"$KUBECONFIG")
  until_ok 300 node_ready e2e-server
  until_ok 120 kubectl get serviceaccount default
  ADDRESS=$(kubectl get node e2e-server -o 'jsonpath={.status.addresses[?(@.type=="InternalIP")].address}')
  say "server ready at $ADDRESS"
}
