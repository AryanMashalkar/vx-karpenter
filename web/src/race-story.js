// The race as a function of film time: what is on screen t seconds in. It draws nothing, so that it can be tested.
// Measured times are shown on a clock that runs in real time at first and then, labelled as such, FAST times faster.

export const INTRO = 2.6; // film seconds before the scale
export const NEAR = 3; // measured seconds shown in real time
export const FAST = 40;
const HOLD = 2.2; // on the finished race
const MEMORY = 5.6;
const ASLEEP = 2.2; // before the request is sent
const SLEEP = 5.6;
const NEXT = 2.6; // the card that says what follows is another run
export const CUBE = 10; // MiB a cube of memory stands for

export function acts(data, { next = false } = {}) {
  const race = INTRO + NEAR + Math.max(0, data.cold.seconds - NEAR) / FAST;
  const memory = race + HOLD;
  const sleep = memory + MEMORY;
  const request = sleep + ASLEEP;
  const end = sleep + SLEEP;
  return { scale: INTRO, fast: INTRO + NEAR, coldReady: race, memory, sleep, request, answered: request + data.sleep.answered, end, duration: end + (next ? NEXT : 0) };
}

// measured gives the seconds since the scale that the race's clock shows at film time t.
export function measured(data, t) {
  const since = Math.max(0, t - INTRO);
  const s = since <= NEAR ? since : NEAR + (since - NEAR) * FAST;
  // The last frame of the fast part must land on the measured value, not a rounding short of it.
  return s > data.cold.seconds - 1e-6 ? data.cold.seconds : s;
}

const clamp = (x) => Math.min(1, Math.max(0, x));

export function frameAt(data, t, options) {
  const a = acts(data, options);
  const n = data.warm.replicas;
  const clock = measured(data, t);
  const act = t >= a.end && options?.next ? 'next' : t >= a.sleep ? 'sleep' : t >= a.memory ? 'memory' : 'race';
  const out = { act, t: Math.min(t, a.duration), done: t >= a.duration, replicas: n };
  if (act === 'race') {
    const speed = t < a.scale || t >= a.coldReady ? null : t < a.fast ? 1 : FAST;
    const lane = (seconds) => ({ seconds: Math.min(clock, seconds), ready: t >= a.scale && clock >= seconds, progress: t < a.scale ? 0 : clamp(clock / seconds) });
    out.speed = speed;
    out.forked = lane(data.warm.seconds);
    out.cold = lane(data.cold.seconds);
    out.caption = t < a.scale ? `The same warmed-up app gets ${n} more replicas. Left: cold starts. Right: forked from the running pod.`
      : !out.forked.ready ? 'kubectl scale. This is real time.'
        : !out.cold.ready ? (speed === 1 ? `Forked: all ${n} Ready. Cold: still warming up.` : `The same clock, now ${FAST}× faster. Cold is still warming up.`)
          : `Forked: ${data.warm.seconds} s. Cold: ${data.cold.seconds} s.`;
    out.note = `${alone(data)} The ${n} cold ones warm up at once and share one server’s CPU.`;
  } else if (act === 'memory') {
    const grow = clamp((t - a.memory - 0.4) / 2.6);
    out.grow = grow;
    out.cold = { mib: Math.round(data.cold.mib * grow), each: data.cold.mibEach };
    out.forked = { mib: Math.round(data.warm.mib * grow), each: data.warm.mibEach };
    out.ratio = data.cold.mib / data.warm.mib;
    out.caption = grow < 1 ? `What did those ${n} replicas cost the host’s memory?`
      : `Right after the restore, while idle, the forked replicas took ${Math.round(out.ratio)}× less of the host’s memory.`;
    out.note = `One cube is ${CUBE} MiB. Excluding the point, and the first replica of each.`;
  } else if (act === 'sleep') {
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
    const awake = data.awake ? `Awake, a request took ${data.awake.median} s (median of ${data.awake.requests}).` : `The next request took ${data.sleep.next} s.`;
    out.note = `${awake} virtax had the machine running ${data.sleep.running} ms after it was asked for.`;
  } else {
    out.caption = '';
    out.note = '';
  }
  return out;
}

// alone says what one replica by itself took, beside the burst of several.
export function alone(data) {
  if (data.single) return `One replica alone (median of ${data.single.cold.runs}): cold ${data.single.cold.median} s, forked ${data.single.forked.median} s.`;
  return `One cold start alone took ${data.coldStart} s; the replicas forked beside it, ${Math.min(...data.forkedReady)} to ${Math.max(...data.forkedReady)} s.`;
}

// cubes gives the cubes that stand for so much memory: whole ones, and the part of one that is left.
export function cubes(mib) {
  const whole = Math.floor(mib / CUBE);
  const part = mib / CUBE - whole;
  return { whole, part, count: whole + (part > 0 ? 1 : 0) };
}
