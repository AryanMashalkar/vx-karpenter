// Writes src/race-data.json from the results files: node race-data.mjs. build.mjs does it too.
import { readFileSync, writeFileSync } from 'node:fs';
import { parseAi, parseResults } from './src/race-data.js';

export const RESULTS = 'results/fork-2026-12-25-run51784570124.txt';
export const AI_RESULTS = 'results/ai-2026-12-25-run51812761646.txt';
const read = (file) => readFileSync(new URL(`../${file}`, import.meta.url), 'utf8');
export function raceData() {
  return { source: RESULTS, ...parseResults(read(RESULTS)), ai: { source: AI_RESULTS, ...parseAi(read(AI_RESULTS)) } };
}
export function writeRaceData() {
  writeFileSync(new URL('src/race-data.json', import.meta.url), `${JSON.stringify(raceData(), null, 2)}\n`);
}
if (import.meta.url === `file://${process.argv[1]}`) writeRaceData();
