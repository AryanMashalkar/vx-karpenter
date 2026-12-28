# Headstart: pods as machines (`vx-kubelet`)

```sh
kubectl apply -f deploy/install.yaml -f deploy/storage.yaml
```

On k3s, start the server with `--egress-selector-mode=disabled`, or `kubectl logs` and `kubectl exec` answer 502.
Schedule a pod there with `nodeName: virtax` (or a matching selector) and a toleration of
`virtual-kubelet.io/provider`. A StorageClass `virtax` makes volume claims into virtax disks; a Service of type
LoadBalancer (with no class, or `vx-karpenter.dev/virtax`) gets a virtax public port that sends to its NodePort.

### Probes

`readinessProbe` and `livenessProbe` work with `exec`, `httpGet` and `tcpSocket`, with their delays, periods, timeouts
and thresholds. `httpGet` and `tcpSocket` go to the pod's address inside its machine through virtax's API, so
`vx-kubelet` needs no route to it. `startupProbe`, `grpc` and a probe's `host` are refused: the pod is Failed,
`Unsupported`, with a message saying which.

A failed liveness probe removes the machine and makes another from the image, as a new container would be: a fresh file
system, the same volumes, possibly another address. `restartCount` and the last state say so, and repeated failures wait
longer each time (up to 5 minutes). A pod with `restartPolicy: Never` is Failed instead. While virtax's API cannot be
reached, probe failures are not acted on. `restartCount` counts only these restarts: a program that ends by itself is
restarted by virtax inside its machine, which does not say so.

### Restarting `vx-kubelet`

At start it takes up its pods from the API server and from virtax, so running pods are not created again and keep their
Ready state. A pod whose machine is missing for a minute is Failed (`MachineLost`); its machine, should it come back, is
left until the pod is deleted.

## How pod machines reach Services (`vx-mesh`)

A pod machine has no kube-proxy. `vx-kubelet` writes a small agent into each one. The agent redirects the machine's
TCP connections to Service addresses, and its DNS queries to the cluster's name server, to `vx-relay`, a pod on a real
node, where kube-proxy does the rest. It sets the machine's `/etc/resolv.conf`, so `name`, `name.namespace` and the
full name resolve.

- **TCP and DNS only.** Other UDP to a Service does not get there, and neither do connections to the pod addresses of
  ordinary nodes (so headless Services over such pods do not work).
- `SERVICE_CIDR` in `deploy/install.yaml`, and the relay's `-services`, must be your cluster's Service range (k3s:
  `10.43.0.0/16`, the default; kubeadm: `10.96.0.0/12`).
- The relay listens on its node's internal address, port 15002, dials only Service addresses, and asks for a token
  derived from the virtax API key. It is given the token, never the key. The connection is not encrypted.
