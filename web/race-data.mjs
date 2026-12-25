// Writes src/race-data.json from the results file: node race-data.mjs. build.mjs does it too.
import { readFileSync, writeFileSync } from 'node:fs';
import { parseResults } from './src/race-data.js';

export const RESULTS = 'results/fork-2026-12-25-run51779916678.txt';
export function raceData() {
  return { source: RESULTS, ...parseResults(readFileSync(new URL(`../${RESULTS}`, import.meta.url), 'utf8')) };
}
export function writeRaceData() {
  writeFileSync(new URL('src/race-data.json', import.meta.url), `${JSON.stringify(raceData(), null, 2)}\n`);
}
if (import.meta.url === `file://${process.argv[1]}`) writeRaceData();
