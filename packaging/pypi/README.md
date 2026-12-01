# milkai on PyPI — binary wheels

`pip install milkai` installs the `milk` command: one platform wheel per
supported target, each shipping the official release binary under
`.data/scripts/` (the "pip binary factory" layout used by `go-task-bin`,
`lazygit-py`, `fzf-bin`). No Python code runs at install time and no network
access is needed — the binary is inside the wheel.

## Building the wheels

```sh
# 1. collect the release assets (the same files GitHub Releases serves)
#    milk-{linux-amd64,linux-arm64,darwin-amd64,darwin-arm64} and
#    milk-windows-amd64.exe, each with its .sha256 sidecar
# 2. build (stdlib only, checksums verified at build time)
python3 build_wheels.py --assets /path/to/release-assets --version 1.0.0 --out dist/
```

Supported wheel tags (mirrors the release assets):

| asset | wheel tags |
|---|---|
| milk-linux-amd64 | manylinux_2_28_x86_64, musllinux_1_2_x86_64 |
| milk-linux-arm64 | manylinux_2_28_aarch64, musllinux_1_2_aarch64 |
| milk-darwin-amd64 | macosx_11_0_x86_64 |
| milk-darwin-arm64 | macosx_11_0_arm64 |
| milk-windows-amd64.exe | win_amd64 |

## Publishing

```sh
python3 -m pip install twine
python3 -m twine upload dist/milkai-*.whl
```

Versioning: the milkai version tracks the milk release it ships (1.0.0 =
milk v1.0.0). Bump the version in `build_wheels.py` invocation and rebuild at
every milk release.
