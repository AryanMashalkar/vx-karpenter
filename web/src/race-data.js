// The numbers of the race, read from what e2e/fork.sh printed on a real cluster. Nothing is typed in by hand: a
// line that is missing or worded otherwise is an error, not a guess.

// The AI server: kubectl scale to its first answered request, from what e2e/apps.sh printed. Its wake of a sleeping
// server failed in the same run; that is no part of these numbers and is told in docs/tested.md.
export function parseAi(text) {
  const find = (re, what) => {
    const m = re.exec(text);
    if (!m) throw new Error(`the results do not say ${what}`);
    return m.slice(1);
  };
  const [run, date] = find(/GitHub Actions run (\d+), (\d+ \w+ \d{4})/, 'which run this was');
  const side = (kind) => {
    const [median, runs] = find(new RegExp(`^ai, kubectl scale to first answer, ${kind}: median ([\\d.]+) s, range [\\d.]+ to [\\d.]+ s over (\\d+) runs`, 'm'), `when the ${kind} AI server first answered`).map(Number);
    return { median, runs };
  };
  if (!/^ai first answer: PASSED$/m.test(text)) throw new Error('the AI server’s first-answer comparison did not pass');
  return { run, date, cold: side('cold'), forked: side('forked') };
}

export function parseResults(text) {
  const find = (re, what) => {
    const m = re.exec(text);
    if (!m) throw new Error(`the results do not say ${what}`);
    return m.slice(1);
  };
  const num = (re, what) => find(re, what).map(Number);
  const [run, date] = find(/GitHub Actions run (\d+), (\d+ \w+ \d{4})/, 'which run this was');
  // One replica alone, several times over.
  const single = (kind) => {
    const [median, runs] = num(new RegExp(`^single replica, ${kind}: median ([\\d.]+) s, range [\\d.]+ to [\\d.]+ s over (\\d+) runs`, 'm'), `how long one replica took ${kind}`);
    return { median, runs };
  };
  const burst = (kind) => {
    const [replicas, seconds] = num(new RegExp(`^${kind} burst: (\\d+) more replicas all Ready ([\\d.]+) s`, 'm'), `when the ${kind} burst was Ready`);
    const [mib, each] = num(new RegExp(`^${kind} burst: host memory available fell by (\\d+) MiB, (\\d+) MiB a replica`, 'm'), `what the ${kind} burst took`);
    return { replicas, seconds, mib, mibEach: each };
  };
  // The public application is last in the script and may fail: it is told only if all of it is there and passed.
  const app = () => {
    const [cold, forked, vets] = [/^petclinic: cold replica Ready after ([\d.]+) s \(one run\)$/m,
      /^petclinic: forked replica Ready after ([\d.]+) s \(one run\)$/m,
      /^petclinic: \S+ and \S+ give the same list of (\d+) vets$/m].map((re) => re.exec(text)?.[1]);
    if (!cold || !forked || !vets || /^REAL APP FAILED/m.test(text)) return null;
    return { cold: Number(cold), forked: Number(forked), vets: Number(vets) };
  };
  const awake = /^awake: median ([\d.]+) s, range [\d.]+ to [\d.]+ s over (\d+) requests/m.exec(text);
  const [ran, unit] = find(/ running ([\d.]+)(ms|s) after it was asked for/, 'how soon the machine ran');
  const petclinic = app();
  const data = {
    run, date,
    single: { cold: single('cold'), forked: single('forked') },
    warm: burst('warm'),
    cold: burst('cold'),
    sleep: {
      after: num(/asleep after (\d+) s idle/, 'after how long idle pods sleep')[0],
      answered: num(/^request to the sleeping Service answered in ([\d.]+) s/m, 'how long a sleeping Service took')[0],
      next: num(/^the next request answered in ([\d.]+) s/m, 'how long the next request took')[0],
      running: Math.round(Number(ran) * (unit === 's' ? 1000 : 1)),
    },
    ...(awake && { awake: { median: Number(awake[1]), requests: Number(awake[2]) } }),
    ...(petclinic && { petclinic }),
  };
  if (data.warm.replicas !== data.cold.replicas) throw new Error('the two bursts were not of the same size');
  if (!/^PASSED$/m.test(text)) throw new Error('the run did not pass');
  return data;
}
