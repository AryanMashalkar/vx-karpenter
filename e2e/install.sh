#!/usr/bin/env bash
# The install as a user does it: vx-kubelet runs inside the cluster from deploy/, and kubectl logs and exec work.
# Needs: vx (VIRTAX_API, VIRTAX_API_KEY), jq, kubectl, docker; IP, the server's address, with [cluster.api] there.
set -euo pipefail
cd "$(dirname "$0")/.."
RESULTS=e2e/install-results.txt
source e2e/lib.sh

: >"$RESULTS"
docker build -q -t docker.io/library/vx-kubelet:dev . >/dev/null
docker save -o /tmp/vx-kubelet.tar docker.io/library/vx-kubelet:dev
server
vx machine fs write "$SERVER" /tmp/vx-kubelet.tar --input /tmp/vx-kubelet.tar >/dev/null
vx machine exec "$SERVER" -- ctr -n k8s.io images import /tmp/vx-kubelet.tar >/dev/null
trap 'kill $TUNNEL 2>/dev/null || true' EXIT

kubectl create namespace vx-system >/dev/null
kubectl create secret generic virtax -n vx-system --from-literal=api="https://api.${IP//./-}.sslip.io" \
  --from-literal=key="$VIRTAX_API_KEY" --from-literal=network="$NET" --from-file=ca="$HOME/virtax/.virtax-state/ca.pem" >/dev/null
t=$(now)
sed 's|ghcr.io/aryanmashalkar/vx-kubelet:latest|docker.io/library/vx-kubelet:dev|' deploy/install.yaml |
  kubectl apply -f - -f deploy/storage.yaml >/dev/null
until_ok 120 node_ready virtax || { kubectl get pods -n vx-system -o wide; kubectl logs -n vx-system deploy/vx-kubelet -c vx-kubelet | tail -30; exit 1; }
say "installed inside the cluster, virtual node ready after $(since "$t") s"

field() { kubectl get pod "$1" -o "jsonpath={$2}"; }
phase() { [[ $(field "$1" .status.phase) == "$2" ]]; }
pod() { # name restartPolicy, then the container as YAML on stdin
  { printf 'apiVersion: v1\nkind: Pod\nmetadata: {name: %s, labels: {app: %s}}\nspec:\n  restartPolicy: %s\n' "$1" "$1" "$2"
    printf '  nodeName: virtax\n  tolerations: [{key: virtual-kubelet.io/provider, operator: Exists}]\n  containers:\n'
    cat; } | kubectl apply -f - >/dev/null
}

pod web Always <<'YAML'
    - name: web
      image: docker.io/library/nginx:1.29
YAML
until_ok 300 phase web Running
logged() { kubectl logs "$1" | grep -q "$2"; }
diagnose() {
  set +e
  ip=$(kubectl get pod -n vx-system -l app=vx-kubelet -o 'jsonpath={.items[0].status.podIP}')
  echo "DIAG pod $ip"; kubectl get pods -n vx-system -o wide; kubectl get node virtax -o 'jsonpath={.status.addresses}{.status.daemonEndpoints}'; echo
  kubectl logs -n vx-system deploy/vx-kubelet -c vx-kubelet --tail=40
  vx machine exec "$SERVER" -- sh -c "wget -S -O- -T 3 https://$ip:10250/pods 2>&1; grep -i ':280A' /proc/net/tcp /proc/net/tcp6; ps | grep -v grep | grep -c vx-kubelet"
  kubectl get csr
}
until_ok 60 logged web 'start worker process' || { diagnose; exit 1; }
say "kubectl logs shows the pod's output"
kubectl exec web -- nginx -v 2>&1 | grep -q 'nginx/1.29'
[[ $(echo typed-here | kubectl exec -i web -- cat) == typed-here ]]
code=0
kubectl exec web -- sh -c 'exit 7' >/dev/null 2>&1 || code=$?
[[ $code == 7 ]] || { say "FAILED: kubectl exec gave exit code $code, wanted 7"; exit 1; }
say "kubectl exec runs commands, takes input and returns the exit code"

pod job Never <<'YAML'
    - name: job
      image: docker.io/library/busybox:1.37
      command: [sh, -c, "echo the-job-ran"]
YAML
until_ok 300 phase job Succeeded
logged job the-job-ran
say "a finished job keeps its logs"

# Services by name from a pod machine: one backed by a pod of the real node, whose address a machine cannot reach, on a
# port other than the container's, and one backed by a pod machine.
kubectl create deployment api --image=docker.io/library/nginx:1.29 >/dev/null
kubectl expose deployment api --port 8000 --target-port 80 >/dev/null
kubectl expose pod web --name web-inside --port 80 >/dev/null
kubectl rollout status deployment api --timeout=180s >/dev/null
pod client Always <<'YAML'
    - name: c
      image: docker.io/library/busybox:1.37
      command: [sleep, "3600"]
YAML
until_ok 180 phase client Running
calls() { kubectl exec client -- wget -qO- -T 3 "http://$1" | grep -q 'Welcome to nginx'; }
mesh_diagnose() {
  set +e
  kubectl get pods,svc -A -o wide
  kubectl logs -n vx-system deploy/vx-kubelet -c vx-kubelet --tail=20
  kubectl logs -n vx-system deploy/vx-relay --tail=20
  kubectl exec client -- sh -c 'cat /etc/resolv.conf; ls -l /.vx-mesh-*; ps; nslookup api.default.svc.cluster.local'
}
t=$(now)
until_ok 60 calls api:8000 || { mesh_diagnose; exit 1; }
say "a pod machine calls a Service by name, $(since "$t") s after it was Running"
calls api.default.svc.cluster.local:8000
calls web-inside
say "by full name too, and a Service whose pod is a machine"
kubectl delete deployment api >/dev/null
kubectl delete service api web-inside >/dev/null
kubectl delete pod client --wait=false >/dev/null

kubectl apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data}
spec: {storageClassName: virtax, accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
YAML
bound() { [[ $(kubectl get pvc data -o 'jsonpath={.status.phase}') == Bound ]]; }
until_ok 120 bound || { kubectl logs -n vx-system deploy/vx-kubelet -c csi-provisioner | tail -30; exit 1; }
pod keeper Always <<'YAML'
    - name: c
      image: docker.io/library/busybox:1.37
      command: [sh, -c, "echo kept >/data/note; sleep 3600"]
      volumeMounts: [{name: data, mountPath: /data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: data}}]
YAML
until_ok 180 phase keeper Running
kept() { [[ $(kubectl exec keeper -- cat /data/note) == kept ]]; }
until_ok 60 kept
say "a volume claim is made by the provisioner in the cluster, and mounted"

kubectl expose pod web --port 8080 --target-port 80 --type LoadBalancer >/dev/null
public() { [[ -n $(kubectl get service web -o 'jsonpath={.status.loadBalancer.ingress[0].ip}') ]]; }
until_ok 60 public
OUT=$(kubectl get service web -o 'jsonpath={.status.loadBalancer.ingress[0].ip}:{.status.loadBalancer.ingress[0].ports[0].port}')
page() { vx machine exec "$SERVER" -- wget -qO- -T 2 "http://$1" | grep -q 'Welcome to nginx'; }
until_ok 60 page "$OUT"
say "LoadBalancer: http://$OUT answers"

kubectl delete service web >/dev/null
kubectl delete pod web job keeper --wait=true --timeout=120s >/dev/null
kubectl delete pvc data --wait=true --timeout=120s >/dev/null
say "PASSED"
