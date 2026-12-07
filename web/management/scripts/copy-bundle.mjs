import { copyFile, mkdir, readFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';

const source = new URL('../dist/index.html', import.meta.url);
const destination = new URL(
  '../../../internal/managementasset/bundle/management.html',
  import.meta.url
);
const html = await readFile(source, 'utf8');
for (const required of [
  'v1.29.5-device',
  'oauth.providers.codex.identity-convergence.mode',
  'codexConvergenceMode',
  'codex_convergence',
  'Copyright (c) 2026 Router-For.ME',
]) {
  if (!html.includes(required)) throw new Error(`The verified bundle is missing: ${required}`);
}
await mkdir(new URL('.', destination), { recursive: true });
await copyFile(source, destination);
console.log(`Copied the verified UI to ${fileURLToPath(destination)}`);
console.log(`SHA256 ${createHash('sha256').update(html).digest('hex')}`);
