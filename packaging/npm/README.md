# milkai

**milk** — *switch models, not context*. A routing harness for AI coding agents:
it routes turns between a cheap primary model and an escalation model, keeps
sessions and memory across them, and gives the agents real tooling (planning,
tasks, background jobs) without losing control of the work.

- Website: https://milkai.dev
- Source: https://github.com/scoutme/milk
- Docs: https://github.com/scoutme/milk/tree/main/docs

## Install

```sh
npm install -g milkai
```

This installs the `milk` command. The package downloads the official milk
release binary for your platform from GitHub Releases and verifies it against
the published `sha256` checksum before installing it.

Supported platforms: Linux (x64, arm64), macOS (x64, arm64), Windows (x64).

## Verify

```sh
milk --version
```

## Offline / mirror installs

If your machine cannot reach GitHub, point the installer at a mirror that
serves the same release assets (`<asset>` and `<asset>.sha256`):

```sh
MILK_NPM_BASE_URL=https://mirror.example/milk/v1.0.0 npm install -g milkai
```

## License

MIT — the same license as milk itself. This package ships the official
release binary; it is a distribution channel, not a fork.
