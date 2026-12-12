# packaging — distribution channels for the milk binary

milk itself is a Go binary distributed via GitHub Releases (and `install.sh`).
These two directories package the **same official release binaries** for the
package-manager channels:

| dir | channel | install | mechanism |
|---|---|---|---|
| `npm/` | npm | `npm install -g milkai` | postinstall downloads the release asset + verifies its `sha256`, exposes `milk` |
| `pypi/` | PyPI | `pip install milkai` | one platform wheel per target, binary shipped inside (`.data/scripts/`) — no install-time network |

Both channels also write an **install-channel stamp** beside the binary
(`<binary>.channel`, `channel: npm` / `channel: pypi`) so `/update install`
routes package-managed installs to their manager instead of creating a file
the next `npm install -g` / `pip install -U` silently reverts (issue #508).
`install.sh` writes the same stamp with `channel: install.sh`.

Both claim the name `milkai` with a **real, functional package** (not a
placeholder) and follow the practices of established binary distributions:
the npm side matches the download-and-verify pattern (Cypress, Playwright),
the PyPI side mirrors the "pip binary factory" wheels (`go-task-bin`,
`lazygit-py`, `fzf-bin`).

## Versioning

The package version **tracks the milk release it ships**: `milkai 1.0.0` =
milk `v1.0.0`. At every milk release: rebuild/repack both channels against the
new release assets.

## Release flow

```sh
# 0. download the release assets + .sha256 sidecars into one directory
#    (the same files GitHub Releases serves)
ASSETS=/path/to/milk-vX.Y.Z-assets

# 1. PyPI wheels (stdlib only; checksums verified at build time)
python3 pypi/build_wheels.py --assets "$ASSETS" --version X.Y.Z --out pypi/dist/
python3 -m twine upload pypi/dist/milkai-*.whl

# 2. npm package (bump "version" + "milk.releaseTag" in npm/package.json first)
cd npm && npm publish && cd ..
```

Publishing requires the owners' npm/PyPI credentials (the `milkai` accounts).
The npm installer honors `MILK_NPM_BASE_URL` to fetch from a mirror (also used
by the tests to run against a local server).

## Tests performed at introduction

- PyPI: wheels built for all 5 platforms; `pip install` of the linux wheel into
  a venv installs `milk` executable (`-rwxr-xr-x`, the wheel entries carry full
  `S_IFREG` modes — bare `0o755` installs non-executable, verified against
  go-task-bin's own wheels) and `milk --version` runs the shipped v1.0.0 binary.
- npm: `npm pack` → install from tarball against a local asset server →
  `milk --version` runs the verified binary; a corrupted `.sha256` sidecar
  aborts the install with `checksum mismatch` (no unverified binary is ever
  installed).
