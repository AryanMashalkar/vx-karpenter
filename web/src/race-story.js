// The race as a function of film time: what is on screen t seconds in. It draws nothing, so that it can be tested.
// Measured times are shown on a clock that runs in real time at first and then, labelled as such, FAST times faster.
// First an AI server, timed to its first answer, real time until the fork has answered; then one replica of the demo
// app, cold against forked; then several at once and their memory; then the public application, if the
// results have it; then a sleeping pod woken.

export const INTRO = 2.6; // film seconds before the first scale
export const AGAIN = 1.4; // and before each later one
export const NEAR = 3; // measured seconds shown in real time, unless a race says otherwise
export const FAST = 40;
const HOLD = 2.2; // on a finished race
const MEMORY = 5.6;
const ASLEEP = 2.2; // before the request is sent
const SLEEP = 5.6;
export const CUBE = 10; // MiB a cube of memory stands for

// The races, in order: how many replicas, and what each side was measured at.
export function rounds(data) {
  return [
    // Its forked server is shown answering in real time.
    ...(data.ai ? [{ id: 'ai', replicas: 1, cold: data.ai.cold.median, forked: data.ai.forked.median, near: Math.ceil(data.ai.forked.median) }] : []),
    { id: 'race', replicas: 1, cold: data.single.cold.median, forked: data.single.forked.median },
    { id: 'burst', replicas: data.warm.replicas, cold: data.cold.seconds, forked: data.warm.seconds },
    ...(data.petclinic ? [{ id: 'app', replicas: 1, cold: data.petclinic.cold, forked: data.petclinic.forked }] : []),
  ];
}

export function acts(data) {
  const out = {};
  let t = 0;
  for (const r of rounds(data)) {
    if (r.id === 'app') { out.memory = t; t += MEMORY; }
    const intro = t ? AGAIN : INTRO;
    const near = r.near ?? NEAR;
    const coldReady = t + intro + near + Math.max(0, r.cold - near) / FAST;
    out[r.id] = { ...r, near, start: t, scale: t + intro, fast: t + intro + near, coldReady, end: coldReady + HOLD };
    t = out[r.id].end;
  }
  if (out.memory === undefined) { out.memory = t; t += MEMORY; }
  const request = t + ASLEEP;
  return { ...out, sleep: t, request, answered: request + data.sleep.answered, duration: t + SLEEP };
}

// measured gives the seconds since the scale that a race's clock shows at film time t.
export function measured(round, t) {
  const since = Math.max(0, t - round.scale);
  const near = round.near ?? NEAR;
  const s = since <= near ? since : near + (since - near) * FAST;
  // The last frame of the fast part must land on the measured value, not a rounding short of it.
  return s > round.cold - 1e-6 ? round.cold : s;
}

const clamp = (x) => Math.min(1, Math.max(0, x));
const WORDS = ['no', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight', 'nine', 'ten', 'eleven', 'twelve'];
const count = (n) => WORDS[n] ?? String(n);
const capital = (s) => s[0].toUpperCase() + s.slice(1);

function words(data, r) {
  if (r.id === 'ai') {
    return ['An AI text-to-speech server, unmodified: one more replica. Each clock stops at its first answered request.',
      `Kokoro-FastAPI, image already fetched, 2 CPUs, 1.5 GiB. Median of ${data.ai.cold.runs} runs each.`];
  }
  if (r.id === 'race') {
    return ['One more replica of a warmed-up app. Left: a cold start. Right: forked from the running pod.',
      `One replica alone. Median of ${data.single.cold.runs} runs each.`];
  }
  if (r.id === 'burst') {
    return [`Now ${count(r.replicas)} more replicas at once.`,
      `${capital(count(r.replicas))} CPU-bound warm-ups sharing one server: not what one cold start takes. One run.`];
  }
  return ['Now an application this project did not write: Spring PetClinic REST, from its public image.',
    `One run each. The copy gave the same list of ${data.petclinic.vets} vets.`];
}

export function frameAt(data, t) {
  const a = acts(data);
  const all = [a.ai, a.race, a.burst, a.app].filter(Boolean);
  const r = all.find((x) => t >= x.start && t < x.end);
  const act = r?.id ?? (t >= a.sleep ? 'sleep' : 'memory');
  const out = { act, t: Math.min(t, a.duration), done: t >= a.duration, replicas: r?.replicas ?? data.warm.replicas };
  if (r) {
    const clock = measured(r, t);
    const scaled = t >= r.scale;
    const lane = (seconds) => ({ seconds: Math.min(clock, seconds), ready: scaled && clock >= seconds, progress: scaled ? clamp(clock / seconds) : 0 });
    Object.assign(out, { local: t - r.start, scaleAt: r.scale - r.start, readyAt: r.coldReady - r.start, took: r.forked });
    out.speed = !scaled || t >= r.coldReady ? null : t < r.fast ? 1 : FAST;
    out.forked = lane(r.forked);
    out.cold = lane(r.cold);
    const [before, note] = words(data, r);
    out.caption = !scaled ? before
      : !out.forked.ready ? 'kubectl scale. This is real time.'
        : !out.cold.ready ? (out.speed === 1 ? `Forked: ${act === 'ai' ? 'answered' : 'Ready'}. Cold: still warming up.` : `The same clock, now ${FAST}× faster. Cold is still warming up.`)
          : `Forked: ${r.forked} s. Cold: ${r.cold} s.`;
    out.note = note;
  } else if (act === 'memory') {
    const grow = clamp((t - a.memory - 0.4) / 2.6);
    out.grow = grow;
    out.cold = { mib: Math.round(data.cold.mib * grow), each: data.cold.mibEach };
    out.forked = { mib: Math.round(data.warm.mib * grow), each: data.warm.mibEach };
    out.ratio = data.cold.mib / data.warm.mib;
    out.caption = grow < 1 ? `What did those ${data.warm.replicas} replicas cost the host’s memory?`
      : `Right after the restore, while idle, the forked replicas took ${Math.round(out.ratio)}× less of the host’s memory.`;
    out.note = `One cube is ${CUBE} MiB. Excluding the point, and the first replica of each.`;
  } else {
    const since = t - a.request;
    out.sent = since >= 0;
    out.answered = since >= data.sleep.answered;
    out.seconds = Math.min(data.sleep.answered, Math.max(0, since));
    // 0 to 1 is the way to the pod, 1 to 2 the way back.
    out.travel = since < 0 ? 0 : clamp(since / data.sleep.answered) * 2;
    out.speed = since >= 0 && !out.answered ? 1 : null;
    out.caption = !out.sent ? `Idle for ${data.sleep.after} s, a pod is hibernated: still Ready, but no machine is running.`
      : !out.answered ? 'A request arrives at its Service. Real time.'
        : `The sleeping pod woke and answered in ${data.sleep.answered} s.`;
    const awake = data.awake ? `Awake, a request took ${data.awake.median || 'under 0.01'} s (median of ${data.awake.requests}).` : `The next request took ${data.sleep.next} s.`;
    out.note = `${awake} virtax had the machine running ${data.sleep.running} ms after it was asked for.`;
  }
  return out;
}

// cubes gives the cubes that stand for so much memory: whole ones, and the part of one that is left.
export function cubes(mib) {
  const whole = Math.floor(mib / CUBE);
  const part = mib / CUBE - whole;
  return { whole, part, count: whole + (part > 0 ? 1 : 0) };
}
