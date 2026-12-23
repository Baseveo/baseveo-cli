#!/usr/bin/env node
// Runs the baseveo binary of this system, which npm installs as an optional dependency.
import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';

const system = `${process.platform}-${process.arch}`;
const systems = ['darwin-arm64', 'darwin-x64', 'linux-arm64', 'linux-x64', 'win32-x64'];

function binary() {
  if (!systems.includes(system)) {
    throw new Error(`no binary for ${system}, only for ${systems.join(', ')}`);
  }
  const name = `@baseveo/cli-${system}`;
  try {
    return createRequire(import.meta.url).resolve(
      `${name}/bin/baseveo${process.platform === 'win32' ? '.exe' : ''}`,
    );
  } catch {
    throw new Error(`${name} is not installed: install @baseveo/cli again, without leaving out optional dependencies`);
  }
}

function fail(error) {
  console.error(`baseveo: ${error.message}`);
  process.exit(1);
}

try {
  const child = spawn(binary(), process.argv.slice(2), { stdio: 'inherit' });
  // The binary decides how to stop: this process waits for it, and passes on what it receives.
  const signals = ['SIGINT', 'SIGTERM', 'SIGHUP'];
  const forward = (signal) => child.kill(signal);
  for (const signal of signals) process.on(signal, forward);
  child.on('error', fail);
  child.on('exit', (code, signal) => {
    for (const name of signals) process.off(name, forward);
    if (signal) process.kill(process.pid, signal);
    else process.exitCode = code;
  });
} catch (error) {
  fail(error);
}
