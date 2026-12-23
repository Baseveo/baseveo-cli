# @baseveo/cli

The `baseveo` command: runs a [Baseveo](https://baseveo.com) project locally with Docker, applies its migrations and generates TypeScript types for [`@baseveo/baseveo-js`](https://www.npmjs.com/package/@baseveo/baseveo-js).

Prerequisite: Docker with the Compose plugin.

```bash
npm install --save-dev @baseveo/cli
npx baseveo init
npx baseveo start
```

Installed in the project, everyone on it and its CI run the same version, which is also the version of the services that `start` runs.

The package holds a small launcher. The binary comes from the package of your system (`@baseveo/cli-darwin-arm64`, `-darwin-x64`, `-linux-arm64`, `-linux-x64` or `-win32-x64`), an optional dependency: no install script runs and nothing else is downloaded. It is the binary of the [GitHub release](https://github.com/Baseveo/baseveo-cli/releases) of the same version.

[Documentation](https://baseveo.com/docs/) · [Source](https://github.com/Baseveo/baseveo-cli) · Apache-2.0; `baseveo licenses` prints the licenses of the dependencies.
