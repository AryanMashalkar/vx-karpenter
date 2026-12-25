// Builds web/dist from web/src: the files vx-console serves, and replay.html, which is the whole replay in one file.
//   node build.mjs [--data recording.jsonl]     the recording to put in; the recorded real run otherwise
import { build } from 'esbuild';
import { readFileSync, writeFileSync, mkdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { parseRecording } from './src/replay.js';
import { writeRaceData } from './race-data.mjs';

const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const at = process.argv.indexOf('--data');
const data = readFileSync(at > 0 ? process.argv[at + 1] : here('recording/run-2026-12-25.jsonl'), 'utf8');
parseRecording(data);
writeRaceData(); // the race's numbers are read from the results file at every build

mkdirSync(here('dist'), { recursive: true });
await build({
  absWorkingDir: here('.'), entryPoints: { app: 'src/main.js' }, outdir: 'dist', bundle: true, minify: true,
  format: 'esm', target: 'es2022', loader: { '.woff2': 'dataurl' }, legalComments: 'eof', logLevel: 'warning',
});
writeFileSync(here('dist/index.html'), readFileSync(here('src/index.html')));
writeFileSync(here('dist/replay.jsonl'), data);

// Inline, nothing may end the element it is in.
const inline = (code) => code.replaceAll(/<\/(script|style)/gi, '<\\/$1');
const recording = JSON.stringify(data).replaceAll('<', '\\u003c');
const page = readFileSync(here('src/index.html'), 'utf8')
  .replace('<link rel="stylesheet" href="app.css">', () => `<style>${inline(readFileSync(here('dist/app.css'), 'utf8'))}</style>`)
  .replace('<script src="app.js" type="module"></script>', () => `<script>window.__VX_RECORDING__=${recording};</script>\n<script type="module">${inline(readFileSync(here('dist/app.js'), 'utf8'))}</script>`);
writeFileSync(here('dist/replay.html'), page);
console.log(`dist/replay.html: ${(page.length / 1024).toFixed(0)} KiB`);
