import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { join } from 'node:path';
import { mkdir, readdir, readFile, copyFile, unlink } from 'node:fs/promises';

const source = fileURLToPath(new URL('../dist/', import.meta.url));
const target = fileURLToPath(new URL('../../server/internal/api/web/next/', import.meta.url));
const verify = process.argv.includes('--check');
const paths = ['index.html', ...(await readdir(join(source, 'assets'))).map(name => 'assets/' + name)];
if (!verify) await mkdir(join(target, 'assets'), {recursive:true});

for (const path of paths) {
  if (verify) {
    assert.deepEqual(await readFile(join(target, path)), await readFile(join(source, path)), 'Outdated bundle: ' + path);
  } else {
    await copyFile(join(source, path), join(target, path));
  }
}
for (const name of await readdir(join(target, 'assets'))) {
  if (paths.includes('assets/' + name)) continue;
  assert.match(name, /^(?:index|[A-Za-z0-9_-]+)-[A-Za-z0-9_-]+\.(js|css)$/);
  if (verify) throw new Error('Unexpected embedded asset: ' + name);
  await unlink(join(target, 'assets', name));
}
