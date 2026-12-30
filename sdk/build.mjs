// Builds dist/mf.js, which the server hands out, and dist/index.js with its types, for npm.
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { gzipSync } from 'node:zlib';
import { build } from 'esbuild';

const MOST_BYTES = 5000; // of the script, gzipped

const { version } = JSON.parse(readFileSync('package.json', 'utf8'));
const shared = { bundle: true, target: 'es2020', define: { VERSION: JSON.stringify(version) } };
await build({ ...shared, entryPoints: ['src/script.ts'], outfile: 'dist/mf.js', format: 'iife', minify: true });
await build({ ...shared, entryPoints: ['src/index.ts'], outfile: 'dist/index.js', format: 'esm' });
execFileSync('npx', ['tsc', '--declaration', '--emitDeclarationOnly'], { stdio: 'inherit' });

const size = gzipSync(readFileSync('dist/mf.js'), { level: 9 }).length;
console.log(`dist/mf.js is ${size} bytes gzipped`);
if (size > MOST_BYTES) {
  console.error(`It may have at most ${MOST_BYTES}: every page of every site loads it.`);
  process.exit(1);
}
