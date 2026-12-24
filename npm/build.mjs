// Writes the npm packages of a version in dist/npm/ from the binaries of `make release`:
//
//   node npm/build.mjs v1.2.3
//
// One package per system, which npm only installs where it runs, @baseveo/cli, the launcher that
// depends on all of them at this exact version, and baseveo, which only runs @baseveo/cli: it
// keeps `npx baseveo` from running a stranger's package where @baseveo/cli is not installed.
import { chmod, copyFile, cp, mkdir, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));

// The names of Node on the left, those of Go on the right.
const systems = {
  'darwin-arm64': 'darwin_arm64',
  'darwin-x64': 'darwin_amd64',
  'linux-arm64': 'linux_arm64',
  'linux-x64': 'linux_amd64',
  'win32-x64': 'windows_amd64.exe',
};

export async function build(tag, { binaries = join(root, 'dist', tag), output = join(root, 'dist/npm') } = {}) {
  if (!/^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(tag)) throw new Error(`${tag} is not a version such as v1.2.3`);
  const common = {
    version: tag.slice(1),
    license: 'Apache-2.0',
    homepage: 'https://baseveo.com/docs/',
    // npm compares it with the workflow that publishes.
    repository: { type: 'git', url: 'git+https://github.com/Baseveo/baseveo-cli.git' },
    bugs: { url: 'https://github.com/Baseveo/baseveo-cli/issues' },
  };
  const write = async (folder, manifest) => {
    await copyFile(join(root, 'LICENSE'), join(folder, 'LICENSE'));
    await writeFile(join(folder, 'package.json'), JSON.stringify({ ...manifest, ...common }, null, 2) + '\n');
  };
  await rm(output, { recursive: true, force: true });

  for (const [system, suffix] of Object.entries(systems)) {
    const [os, cpu] = system.split('-');
    const folder = join(output, `cli-${system}`);
    const binary = join(folder, 'bin', os === 'win32' ? 'baseveo.exe' : 'baseveo');
    await mkdir(join(folder, 'bin'), { recursive: true });
    await copyFile(join(binaries, `baseveo_${tag}_${suffix}`), binary);
    await chmod(binary, 0o755);
    await writeFile(
      join(folder, 'README.md'),
      `# @baseveo/cli-${system}\n\nThe \`baseveo\` binary for ${system}. Install [\`@baseveo/cli\`](https://www.npmjs.com/package/@baseveo/cli) instead.\n`,
    );
    await write(folder, {
      name: `@baseveo/cli-${system}`,
      description: `The baseveo binary for ${system}, installed by @baseveo/cli`,
      os: [os],
      cpu: [cpu],
      files: ['bin'],
      preferUnplugged: true,
    });
  }

  await cp(join(root, 'npm/cli'), join(output, 'cli'), { recursive: true });
  await chmod(join(output, 'cli/bin/baseveo.js'), 0o755);
  await write(join(output, 'cli'), {
    name: '@baseveo/cli',
    description: 'Run a Baseveo project locally, apply its migrations and generate its types',
    keywords: ['baseveo', 'backend', 'postgres', 'cli'],
    type: 'module',
    bin: { baseveo: 'bin/baseveo.js' },
    files: ['bin'],
    engines: { node: '>=22' },
    optionalDependencies: Object.fromEntries(
      Object.keys(systems).map((system) => [`@baseveo/cli-${system}`, common.version]),
    ),
  });

  await cp(join(root, 'npm/baseveo'), join(output, 'baseveo'), { recursive: true });
  await chmod(join(output, 'baseveo/bin/baseveo.js'), 0o755);
  await write(join(output, 'baseveo'), {
    name: 'baseveo',
    description: 'The baseveo command: the same as @baseveo/cli',
    keywords: ['baseveo', 'backend', 'postgres', 'cli'],
    type: 'module',
    bin: { baseveo: 'bin/baseveo.js' },
    files: ['bin'],
    engines: { node: '>=22' },
    dependencies: { '@baseveo/cli': common.version },
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  if (!process.argv[2]) throw new Error('usage: node npm/build.mjs v1.2.3');
  await build(process.argv[2]);
}
