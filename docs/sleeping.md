# Headstart: sleeping pods

A pod annotated `vx-karpenter.dev/sleep-after: "30s"` (at least 5s) is hibernated once nothing has been sent to it for
that long, and woken by what is sent to it next. It needs `kubectl apply -f deploy/sleep.yaml`.

While it sleeps its machine holds no memory and no processor on any server. The pod stays `Running` and `Ready`, so it
stays among its Service's endpoints, and it is not probed. Events: `Hibernated`, `Woken`, `HibernateFailed`,
`WakeFailed`. Removing the annotation wakes it. Deleting it, or scaling it away, wakes it first and then stops it as
any pod, since virtax's stop of a hibernated machine discards its memory, with no SIGTERM and with volume writes not yet
written. A pod that cannot be woken within a minute is not deleted yet; it is tried again.

virtax wakes a machine by itself only for a public host name of its ingress, not for traffic on a virtual network. So a
DaemonSet, `vx-watch`, counts on every real node (with nftables) what is sent to those pods' addresses, after
kube-proxy has picked one, and `vx-kubelet` wakes the pod. The sender's first packet is lost and sent again by its
TCP: the first request is slower, not refused. It also reads the node's connection tracking: **a pod with a TCP
connection open to it is not hibernated**, so a request that takes longer than `sleep-after` is not frozen. Without a
watcher on every Ready real node nothing is put to sleep, and pods already asleep are woken. The watchers take a token
of their own, which no pod machine is given.

- A connection held open keeps the pod awake even when nothing is sent over it (a client's keep-alive or connection
  pool), and so does one whose other end vanished, until the node forgets it (by default, days).
- Only what passes a real node is seen. That is all traffic through a Service, from anywhere in the cluster. A pod
  machine that connects straight to another's pod IP does not pass one: it neither wakes the pod nor keeps it awake,
  and a long request made that way can be frozen.
- Anything sent to the pod counts, health checkers and metrics scrapers too: a scraped pod never sleeps. Work the pod
  does without being sent anything (a timer, a queue it polls while the answers pass no real node) is not seen.
- Only `restartPolicy: Always`.

**Seen once, cause unknown.** With an AI model server (Kokoro-FastAPI, 1.5 GiB), in a run on 25 December, the request
that woke it the second time failed (`wget: error getting response`). In a run on 28 December all three wakes answered
([output](../results/fork-2026-12-28-run52256747513.txt)). The demo app has not shown it.
