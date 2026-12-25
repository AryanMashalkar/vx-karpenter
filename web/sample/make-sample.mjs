// Writes sample.jsonl: an INVENTED run, for working on the page and showing it before a real one is recorded. Nothing in
// it was measured, its header says so, and every name in it says "sample".
import { writeFileSync } from 'node:fs';

const start = Date.UTC(2026, 0, 1, 12, 0, 0);
const state = {
  cluster: { namespace: 'vx-demo', deployment: 'work', replicas: 0, maxReplicas: 4, virtualNode: 'virtax' },
  points: [{ class: 'default', point: 'pnt_sample', network: 'net_sample', ready: true }],
  nodes: [], claims: [], pods: [], services: [], events: [],
};
const entries = [];
let now = 0;
const clone = (x) => JSON.parse(JSON.stringify(x));
const mark = (at = now) => ({ at: start + at, src: 'seen' });
const tell = (at) => { now = at; entries.push({ at, event: 'state', data: { now: start + at, state: clone(state) } }); };
const did = (at, a) => { now = at; entries.push({ at, event: 'action', data: { at: start + at, code: 0, ms: 0, ...a } }); };
let events = 0;
const event = (object, reason, message, type = 'Normal') => state.events.push({ id: `e${++events}`, at: start + now, type, reason, object, message });
const node = (name, kind, ready) => ({ name, kind, ready, cpu: kind === 'virtual' ? '64' : '2', memory: kind === 'virtual' ? '256Gi' : '2Gi', marks: { created: mark(), ...(ready ? { ready: mark() } : {}) } });
const pod = (ns, name, where, extra = {}) => ({ ns, name, uid: `uid-${name}`, node: where, phase: where ? 'Running' : 'Pending', ready: Boolean(where), image: 'docker.io/library/busybox:1.37',
  machine: where === 'virtax', actions: ns === 'vx-demo', marks: { created: mark(), ...(where ? { scheduled: mark(), running: mark(), ready: mark() } : {}) }, ...extra });
const run = (name, at) => { const p = state.pods.find((x) => x.name === name); now = at; Object.assign(p, { phase: 'Running', ready: true, ip: `10.42.${state.pods.indexOf(p)}.7` }); p.marks.running = mark(); p.marks.ready = mark(); };
const service = () => { state.services[0].pods = state.pods.filter((p) => p.name.startsWith('work-') && p.ready).map((p) => `vx-demo/${p.name}`); };

state.nodes.push(node('sample-server', 'server', true), node('virtax', 'virtual', true));
for (const n of ['coredns-sample', 'relay-sample', 'vx-karpenter-sample', 'vx-kubelet-sample']) state.pods.push(pod(n.startsWith('vx') || n.startsWith('relay') ? 'vx-system' : 'kube-system', n, 'sample-server'));
state.services.push({ ns: 'vx-demo', name: 'work', type: 'LoadBalancer', ports: [8080], ingress: ['203.0.113.10:8080'], pods: [] });
tell(0);

state.cluster.replicas = 2;
did(3500, { kind: 'scale', replicas: 2 });
tell(3600);
state.pods.push(pod('vx-demo', 'work-sample-a'), pod('vx-demo', 'work-sample-b'));
event('Pod/work-sample-a', 'FailedScheduling', 'sample: no node has room', 'Warning');
tell(4000);

const claims = [['default-sample1', 'work-sample-a', 4800, 7600, 10900, 12400, 14600], ['default-sample2', 'work-sample-b', 7400, 10500, 14200, 15900, 18000]];
const steps = [];
for (const [name, podName, made, launched, registered, ready, running] of claims) {
  steps.push([made, () => { state.claims.push({ name, node: '', marks: { created: mark() } }); event(`NodeClaim/${name}`, 'Nominated', 'sample: a pod should schedule here'); }]);
  steps.push([launched, () => { const c = state.claims.find((x) => x.name === name); c.marks.launched = mark(); c.node = name; event(`NodeClaim/${name}`, 'Launched', 'sample: status condition Launched'); }]);
  steps.push([registered, () => { state.claims.find((x) => x.name === name).marks.registered = mark(); state.nodes.push(node(name, 'restored', false)); }]);
  steps.push([ready, () => {
    state.claims.find((x) => x.name === name).marks.ready = mark();
    const n = state.nodes.find((x) => x.name === name);
    n.ready = true; n.marks.ready = mark();
    Object.assign(state.pods.find((p) => p.name === podName), { node: name }).marks.scheduled = mark();
    event(`Node/${name}`, 'NodeReady', 'sample: node is ready');
  }]);
  steps.push([running, () => { run(podName, now); service(); }]);
}
for (const [at, change] of steps.sort((a, b) => a[0] - b[0])) { now = at; change(); tell(at); }

did(21500, { kind: 'machine', pod: 'vx-demo/vm-sample' });
state.pods.push(pod('vx-demo', 'vm-sample', '', { node: 'virtax', machine: true }));
tell(21600);
run('vm-sample', 24800); tell(24800);
did(28500, { kind: 'exec', pod: 'vx-demo/vm-sample', command: 'uname -sr; hostname', output: 'Linux (sample output)\nvm-sample\n' });
did(33000, { kind: 'logs', pod: 'vx-demo/vm-sample', output: 'sample: a virtax machine is up\nsample: Thu Jan  1 12:00:30 UTC 2026\n' });

state.cluster.replicas = 0;
did(37500, { kind: 'scale', replicas: 0 });
state.pods.filter((p) => p.name.startsWith('work-')).forEach((p) => { p.deleting = true; p.ready = false; });
service(); tell(37700);
state.pods = state.pods.filter((p) => !p.name.startsWith('work-')); tell(40000);
state.claims[0].deleting = true; tell(44000);
state.claims[1].deleting = true; tell(45500);
for (const [i, at] of [[0, 49000], [0, 50500]]) { const [c] = state.claims.splice(i, 1); state.nodes = state.nodes.filter((n) => n.name !== c.name); tell(at); }
tell(54000);

const header = { format: 'vx-console-recording', version: 1, sample: true };
writeFileSync(new URL('sample.jsonl', import.meta.url), [header, ...entries].map((x) => JSON.stringify(x)).join('\n') + '\n');
