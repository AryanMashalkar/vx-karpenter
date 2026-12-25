// Reading a recording and playing it on a clock of its own.

export const FORMAT = 'vx-console-recording';

export function parseRecording(text) {
  const lines = text.split('\n').filter((l) => l.trim());
  if (!lines.length) throw new Error('the recording is empty');
  const header = JSON.parse(lines[0]);
  if (header.format !== FORMAT || header.version !== 1) throw new Error('this is not a vx-console recording of version 1');
  return { header, entries: lines.slice(1).map((l) => JSON.parse(l)) };
}

// schedule gives when each entry is played: as recorded, but no wait is longer than longest. Durations shown on the
// page come from the data, never from this clock.
export function schedule(entries, longest = 3000) {
  let t = 0;
  return entries.map((e, i) => (t += i ? Math.min(e.at - entries[i - 1].at, longest) : 0));
}

// indexAt is the last entry due at time t, or -1.
export function indexAt(times, t) {
  let lo = -1;
  let hi = times.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (times[mid] <= t) lo = mid; else hi = mid - 1;
  }
  return lo;
}
