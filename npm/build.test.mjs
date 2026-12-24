import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { cp, mkdir, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, test } from 'node:test';

import { build } from './build.mjs';

// The fake binaries are shell scripts. CI runs the real ones on Windows too.
const options = { skip: process.platform === 'win32' };
const suffixes = ['darwin_amd64', 'darwin_arm64', 'linux_amd64', 'linux_arm64', 'windows_amd64.exe'];
const script = `#!/bin/sh
case "$1" in
  fail) exit 7 ;;
  wait) trap 'echo stopped; exit 3' TERM; echo ready; while :; do sleep 0.05; done ;;
  *) for argument; do echo "[$argument]"; done ;;
esac
`;
let folder, output, launcher;

before(async () => {
  folder = await mkdtemp(join(tmpdir(), 'baseveo-npm-'));
  output = join(folder, 'npm');
  for (const suffix of suffixes) await writeFile(join(folder, `baseveo_v1.2.3-rc.1_${suffix}`), script);
  await build('v1.2.3-rc.1', { binaries: folder, output });
  const scope = join(folder, 'app/node_modules/@baseveo');
  await mkdir(scope, { recursive: true });
  const system = `cli-${process.platform}-${process.arch}`;
  for (const name of ['cli', system]) await cp(join(output, name), join(scope, name), { recursive: true });
  await cp(join(output, 'baseveo'), join(folder, 'app/node_modules/baseveo'), { recursive: true });
  launcher = join(scope, 'cli/bin/baseveo.js');
});
after(() => rm(folder, { recursive: true, force: true }));

test('the launcher depends on every system at the same version', async () => {
  const manifest = JSON.parse(await readFile(join(output, 'cli/package.json')));
  assert.equal(manifest.version, '1.2.3-rc.1');
  assert.equal(Object.keys(manifest.optionalDependencies).length, suffixes.length);
  assert.equal(manifest.scripts, undefined);
  for (const [name, version] of Object.entries(manifest.optionalDependencies)) {
    const dependency = JSON.parse(await readFile(join(output, name.replace('@baseveo/', ''), 'package.json')));
    assert.deepEqual([dependency.name, dependency.version], [name, version]);
    assert.equal(name, `@baseveo/cli-${dependency.os[0]}-${dependency.cpu[0]}`);
  }
});

test('binaries can be executed', options, async () => {
  const binary = join(output, 'cli-linux-x64/bin/baseveo');
  assert.equal((await stat(binary)).mode & 0o777, 0o755);
});

test('arguments and the exit code pass through', options, () => {
  const run = (...args) => spawnSync(process.execPath, [launcher, ...args], { encoding: 'utf8' });
  assert.equal(run('db', 'push', 'two words', '$HOME').stdout, '[db]\n[push]\n[two words]\n[$HOME]\n');
  assert.equal(run('fail').status, 7);
});

test('the baseveo package runs the same version of @baseveo/cli', options, async () => {
  const manifest = JSON.parse(await readFile(join(output, 'baseveo/package.json')));
  assert.deepEqual(manifest.dependencies, { '@baseveo/cli': manifest.version });
  const alias = join(folder, 'app/node_modules/baseveo/bin/baseveo.js');
  const { status, stdout } = spawnSync(process.execPath, [alias, 'status'], { encoding: 'utf8' });
  assert.deepEqual([status, stdout], [0, '[status]\n']);
});

test('a signal reaches the binary, which decides how to stop', options, async () => {
  const child = spawn(process.execPath, [launcher, 'wait'], { stdio: ['ignore', 'pipe', 'inherit'] });
  let printed = '';
  child.stdout.on('data', (data) => {
    if (printed === '') child.kill('SIGTERM');
    printed += data;
  });
  const [code] = await once(child, 'close');
  assert.deepEqual([code, printed], [3, 'ready\nstopped\n']);
});

test('a missing binary is explained', options, async () => {
  const alone = join(folder, 'alone/cli');
  await cp(join(output, 'cli'), alone, { recursive: true });
  const { status, stderr } = spawnSync(process.execPath, [join(alone, 'bin/baseveo.js')], { encoding: 'utf8' });
  assert.equal(status, 1);
  assert.match(stderr, /^baseveo: @baseveo\/cli-\S+ is not installed/);
});

test('a wrong version or a missing binary stops the build', async () => {
  await assert.rejects(build('../v1.2.3', { binaries: folder, output: join(folder, 'other') }), /not a version/);
  await assert.rejects(build('v1.2.4', { binaries: folder, output: join(folder, 'other') }), /ENOENT/);
});
