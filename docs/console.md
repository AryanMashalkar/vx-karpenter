# Headstart: the console (`vx-console`)

A web page that shows the cluster as a 3D world: the point as a crystal, nodes restored from it flying out and thawing
as they join, pods on them, pod machines in a ring of their own, Services sending to their pods, and each restore timed
step by step. It can scale the demo deployment, start a pod as a machine, delete a pod, read logs and run commands.

```sh
kubectl apply -f deploy/console.yaml
kubectl logs -n vx-system deploy/vx-console            # the address, with this run's token
kubectl port-forward -n vx-system deploy/vx-console 8484:8484
# or, from a checkout with a kubeconfig:  go run ./cmd/vx-console
```

Keys: arrows choose, `+` `-` scale, `M` new machine, `L` logs, `E` command, `X X` delete, `T` tour, `C` camera, `V` flat
board (also what is shown where there is no WebGL), `?` all of them. With reduced motion set, nothing flies.

**The race.** The replay opens on forking: one replica cold against one forked (median of 3), then a burst of 4 and
its memory, then Spring PetClinic REST cold against forked (one run), then a sleeping pod woken, and it stays there
(`?race` goes straight to it). The PetClinic pair is shown only when the results say its whole part passed. The numbers are read from
`results/fork-2026-12-25-run51784570124.txt` into `web/src/race-data.json` at every build; the clock runs in real time
for 3 s and then 40× faster, and says so. The flight and the glow are illustration. The recorded tour of the console is
an optional second part, a separate run.

**Replay.** `?replay` plays the race and, if asked, a recording with a guided tour; `web/dist/replay.html` is the same in one file that opens
without a server. Record one from a running console, then build it in:

```sh
VX_CONSOLE_TOKEN=TOKEN go run ./cmd/vx-console record -out run.jsonl        # Ctrl-C to end
cd web && npm ci && node build.mjs --data ../run.jsonl                      # dist/replay.html
```

The recording committed here, `web/recording/run-2026-12-25.jsonl`, is a real run of `e2e/console.sh` on the
one-server virtax cluster on a GitHub runner, 25 December 2026 (UTC). `web/sample/` holds an invented one, used by
the tests and labelled SAMPLE on screen.

What the times are: from the NodeClaim's creation to each of its conditions, and to its Node being Ready (earlier than
the claim's own Ready), as the console saw them by reading the cluster twice a second; for what existed before it started, the API's own times, to the second (marked `≈`). The flight,
the thaw and the lights along Services are illustration, not measurement.

**Safety.** It listens on loopback only unless told `-allow-remote`; everything under `/api/` needs a random token made
at each start; requests from other pages and other host names are refused; it holds no virtax key. Actions reach only
the namespace `vx-demo` (`deploy/console.yaml` gives it no more), at most 4 replicas and 6 pod machines, with images
named at start. Whoever has the token can run commands in that namespace's pods.

The page is built from `web/src` into `web/dist`, which is committed: `cd web && npm ci && npm test && npm run build`.
