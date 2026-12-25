// The numbers of the race, read from what e2e/fork.sh printed on a real cluster. Nothing is typed in by hand: a
// line that is missing or worded otherwise is an error, not a guess.

export function parseResults(text) {
  const find = (re, what) => {
    const m = re.exec(text);
    if (!m) throw new Error(`the results do not say ${what}`);
    return m.slice(1);
  };
  const num = (re, what) => find(re, what).map(Number);
  const [run, date, host] = find(/GitHub Actions run (\d+), ([^(]+?) \(([^)]+)\)/, 'which run this was');
  const burst = (kind) => {
    const [replicas, seconds] = num(new RegExp(`^${kind} burst: (\\d+) more replicas all Ready ([\\d.]+) s`, 'm'), `when the ${kind} burst was Ready`);
    const [mib, each] = num(new RegExp(`^${kind} burst: host memory available fell by (\\d+) MiB, (\\d+) MiB a replica`, 'm'), `what the ${kind} burst took`);
    return { replicas, seconds, mib, mibEach: each };
  };
  const forked = [...text.matchAll(/^forked replica \S+ Ready ([\d.]+) s after the scale/gm)].map((m) => Number(m[1]));
  if (!forked.length) throw new Error('the results name no forked replica');
  // Lines that later versions of the script print. A results file without them is read all the same.
  const spread = (re, count) => {
    const m = re.exec(text);
    return m ? { median: Number(m[1]), min: Number(m[2]), max: Number(m[3]), [count]: Number(m[4]) } : null;
  };
  const single = (kind) => spread(new RegExp(`^single replica, ${kind}: median ([\\d.]+) s, range ([\\d.]+) to ([\\d.]+) s over (\\d+) runs`, 'm'), 'runs');
  const [cold, fork] = [single('cold'), single('forked')];
  if (!cold !== !fork) throw new Error('the results give only one of the single-replica times');
  const awake = spread(/^awake: (?:request answered in )?median ([\d.]+) s, range ([\d.]+) to ([\d.]+) s over (\d+) requests/m, 'requests');
  const [ran, unit] = find(/ running ([\d.]+)(ms|s) after it was asked for/, 'how soon the machine ran');
  const data = {
    run, date, host,
    coldStart: num(/^cold start: the first replica Ready after ([\d.]+) s/m, 'how long a cold start took')[0],
    pointAfter: num(/^point of \S+ ready ([\d.]+) s after it was seen Ready/m, 'when the point was ready')[0],
    forkedReady: forked,
    warm: burst('warm'),
    cold: burst('cold'),
    sleep: {
      after: num(/asleep after (\d+) s idle/, 'after how long idle pods sleep')[0],
      answered: num(/^request to the sleeping Service answered in ([\d.]+) s/m, 'how long a sleeping Service took')[0],
      next: num(/^the next request answered in ([\d.]+) s/m, 'how long the next request took')[0],
      running: Math.round(Number(ran) * (unit === 's' ? 1000 : 1)),
    },
    ...(cold && { single: { cold, forked: fork } }),
    ...(awake && { awake }),
  };
  if (data.warm.replicas !== data.cold.replicas) throw new Error('the two bursts were not of the same size');
  if (!/^PASSED$/m.test(text)) throw new Error('the run did not pass');
  return data;
}
