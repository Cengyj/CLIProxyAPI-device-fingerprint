import { readFile, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';

const root = new URL('../', import.meta.url);
const target = new URL('dist/index.html', root);
const license = (await readFile(new URL('LICENSE', root), 'utf8')).trim();
const html = await readFile(target, 'utf8');
// Preserve the source license in the single-file distribution, without changing JS or CSS.
await writeFile(target, `<!--\n${license}\n-->\n${html}`);
console.log(`Retained the upstream MIT notice in ${fileURLToPath(target)}`);
