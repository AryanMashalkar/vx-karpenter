#!/usr/bin/env bash
# End to end on a real virtax cluster: pods on the virtual node run as machines of their own.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, go.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/pods-results.txt
source e2e/lib.sh

: >"$RESULTS"
go build -o e2e/vx-kubelet ./cmd/vx-kubelet
mkdir -p /tmp/vx-csi
server

VIRTAX_API="$VIRTAX_API:7400" VIRTAX_NETWORK=$NET CLUSTER_NAME=e2e CSI_SOCKET=/tmp/vx-csi/csi.sock e2e/vx-kubelet >e2e/kubelet.log 2>&1 &
KUBELET=$!
trap 'docker rm -f csi-provisioner >/dev/null 2>&1; kill $KUBELET $TUNNEL 2>/dev/null || true' EXIT
until_ok 60 node_ready virtax
say "virtual node ready"

pod() { # name restartPolicy, then the container as YAML on stdin
  { printf 'apiVersion: v1\nkind: Pod\nmetadata: {name: %s, labels: {app: %s}}\nspec:\n  restartPolicy: %s\n' "$1" "$1" "$2"
    printf '  nodeName: virtax\n  tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]\n  containers:\n'
    cat; } | kubectl apply -f - >/dev/null
}
field() { kubectl get pod "$1" -o "jsonpath={$2}"; }
phase() { [[ $(field "$1" .status.phase) == "$2" ]]; }
machines() { vx machine list --json | jq '[.machines[] | select(.labels["vx-kubelet"] == "e2e")] | length'; }

# Kubernetes' own provisioner, asking the CSI driver inside vx-kubelet.
kubectl apply -f deploy/storage.yaml >/dev/null
docker run -d --name csi-provisioner --network host --user "$(id -u)" -v /tmp/vx-csi:/csi -v "$KUBECONFIG:/kubeconfig:ro" \
  registry.k8s.io/sig-storage/csi-provisioner:v6.4.1 --csi-address=/csi/csi.sock --kubeconfig=/kubeconfig >/dev/null

t=$(now)
pod web Always <<'YAML'
    - name: web
      image: docker.io/library/nginx:1.29
      resources: {limits: {cpu: "1", memory: 256Mi}}
YAML
until_ok 300 phase web Running
say "nginx pod Running as a machine, image not yet on the cluster: $(since "$t") s"
[[ $(machines) == 1 ]] || { say "FAILED: $(machines) machines"; exit 1; }
IP=$(field web .status.podIP)
page() { vx machine exec "$SERVER" -- wget -qO- -T 2 "http://$1" | grep -q 'Welcome to nginx'; }
until_ok 60 page "$IP"
say "a cluster node reaches the pod at its address $IP"

# A Service finds the pod like any other, and an ordinary pod reaches it by the Service's address.
kubectl expose pod web --port 80 >/dev/null
CLUSTER_IP=$(kubectl get service web -o 'jsonpath={.spec.clusterIP}')
until_ok 60 page "$CLUSTER_IP"
say "the Service address $CLUSTER_IP reaches the pod"

pod ends Never <<'YAML'
    - name: ends
      image: docker.io/library/busybox:1.37
      command: [sh, -c]
      args: ['echo "hello $WHO"; [ "$WHO" = judges ] && exit 3; exit 1']
      env: [{name: WHO, value: judges}]
YAML
until_ok 300 phase ends Failed
code=$(field ends '.status.containerStatuses[0].state.terminated.exitCode')
[[ $code == 3 ]] || { say "FAILED: exit code $code, wanted 3"; exit 1; }
say "command, args, env and exit code carried over (exit 3)"
# Freed just after the job's end is told.
freed() { [[ $(machines) == 1 ]]; }
until_ok 30 freed || { say "FAILED: $(machines) machines, the finished job's should be freed"; exit 1; }
say "the finished job's machine is freed"

t=$(now)
pod works Never <<'YAML'
    - name: works
      image: docker.io/library/busybox:1.37
      command: [sh, -c, "echo done"]
YAML
until_ok 300 phase works Succeeded
say "a job that succeeds: Succeeded after $(since "$t") s"

# A LoadBalancer Service gets a public port of virtax, on the host's own address.
# It is asked from a machine: on a single server the host's own connections never pass the card the public ports
# are on, and there is no second computer.
t=$(now)
kubectl expose pod web --name web-public --port 8080 --target-port 80 --type LoadBalancer >/dev/null
public() { [[ -n $(kubectl get service web-public -o 'jsonpath={.status.loadBalancer.ingress[0].ip}') ]]; }
until_ok 60 public
OUT=$(kubectl get service web-public -o 'jsonpath={.status.loadBalancer.ingress[0].ip}:{.status.loadBalancer.ingress[0].ports[0].port}')
[[ $OUT == *:8080 ]] || { say "FAILED: published at $OUT, wanted port 8080"; exit 1; }
until_ok 60 page "$OUT"
say "LoadBalancer: the public address http://$OUT answers after $(since "$t") s"
kubectl delete service web-public >/dev/null
released() { [[ $(vx port list --json | jq '.ports | length') == 0 ]]; }
until_ok 30 released
say "the Service is deleted, its public port given back"

# A volume claim is a virtax disk, and what one pod writes there the next one reads.
t=$(now)
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data}
spec:
  storageClassName: virtax
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
YAML
bound() { [[ $(kubectl get pvc data -o 'jsonpath={.status.phase}') == Bound ]]; }
until_ok 120 bound || { docker logs csi-provisioner 2>&1 | tail -40; exit 1; }
say "volume claim bound to a new virtax disk after $(since "$t") s"
with_volume() { # pod name, command
  pod "$1" Always <<YAML
    - name: c
      image: docker.io/library/busybox:1.37
      command: [sh, -c, "$2"]
      volumeMounts: [{name: data, mountPath: /data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: data}}]
YAML
  until_ok 180 phase "$1" Running
}
said() { vx machine logs "$(vx machine list --json | jq -r --arg p "$1" '.machines[] | select(.labels.pod == $p) | .id')" | grep -q "$2"; }
with_volume writer 'echo written-by-the-first-pod >/data/note; echo wrote; sleep 3600'
until_ok 60 said writer wrote
kubectl delete pod writer --wait=true --timeout=120s >/dev/null
with_volume reader 'cat /data/note; sleep 3600'
until_ok 60 said reader written-by-the-first-pod
say "the second pod reads what the first wrote"
kubectl delete pod reader --wait=true --timeout=120s >/dev/null
kubectl delete pvc data --wait=true --timeout=120s >/dev/null
no_volumes() { [[ $(vx disk list --json | jq '[.disks[] | select(.labels["vx-csi"] == "e2e")] | length') == 0 ]]; }
until_ok 60 no_volumes
say "claim deleted, its disk removed"

t=$(now)
pod web2 Always <<'YAML'
    - name: web
      image: docker.io/library/nginx:1.29
YAML
until_ok 300 phase web2 Running
say "second nginx pod, image already on the cluster: $(since "$t") s"

t=$(now)
kubectl delete pod web web2 ends works --wait=true --timeout=120s >/dev/null
gone() { [[ $(machines) == 0 && $(vx disk list --json | jq '[.disks[] | select(.labels["vx-kubelet"] == "e2e")] | length') == 0 ]]; }
until_ok 60 gone
say "pods deleted, their machines and disks removed: $(since "$t") s"
say "PASSED"
