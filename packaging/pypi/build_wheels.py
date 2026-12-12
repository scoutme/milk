#!/usr/bin/env python3
"""Build milkai platform wheels from official milk release binaries.

Mirrors the established "pip binary factory" layout (go-task-bin, lazygit-py,
fzf-bin): one wheel per platform containing the prebuilt binary under
``.data/scripts/`` — pip installs it straight onto PATH, no Python code runs.

Usage:
    python3 build_wheels.py --assets /path/to/release-assets --version 1.0.0 [--out dist/]

The assets directory must contain the GitHub release binaries and their
``.sha256`` sidecars (sha256sum format), e.g. milk-linux-amd64 +
milk-linux-amd64.sha256. Checksums are verified at build time.

Stdlib only — no build tooling required.
"""

import argparse
import base64
import hashlib
import os
import sys
import zipfile

# (release asset, wheel platform tags, name inside scripts/)
PLATFORMS = [
    ("milk-linux-amd64", ["manylinux_2_28_x86_64", "musllinux_1_2_x86_64"], "milk"),
    ("milk-linux-arm64", ["manylinux_2_28_aarch64", "musllinux_1_2_aarch64"], "milk"),
    ("milk-darwin-amd64", ["macosx_11_0_x86_64"], "milk"),
    ("milk-darwin-arm64", ["macosx_11_0_arm64"], "milk"),
    ("milk-windows-amd64.exe", ["win_amd64"], "milk.exe"),
]

SUMMARY = ("Switch models, not context — a routing harness for AI coding agents "
           "(binary distribution).")

DESCRIPTION = """\
# milkai

**milk** — *switch models, not context*. A routing harness for AI coding
agents: it routes turns between a cheap primary model and an escalation model,
keeps sessions and memory across them, and gives the agents real tooling
(planning, tasks, background jobs) without losing control of the work.

- Website: https://milkai.dev
- Source: https://github.com/scoutme/milk

## PyPI Install

```sh
pip install milkai
```

This installs the `milk` command (official release binary, shipped inside the
wheel for your platform — no network access needed at install time).

```sh
milk --version
```

## License

MIT — the same license as milk itself. This package ships the official
release binary; it is a distribution channel, not a fork.
"""

# License text is filled from the repository's LICENSE.md at build time.
LICENSE_FILENAME = os.path.join(
    os.path.dirname(os.path.abspath(__file__)), os.pardir, os.pardir, "LICENSE.md"
)


def die(msg: str) -> None:
    print(f"build_wheels: {msg}", file=sys.stderr)
    sys.exit(1)


def verify(asset_path: str) -> bytes:
    with open(asset_path, "rb") as f:
        data = f.read()
    sidecar = asset_path + ".sha256"
    if not os.path.exists(sidecar):
        die(f"missing checksum sidecar {sidecar}")
    with open(sidecar) as f:
        want = f.read().strip().split()[0].lower()
    got = hashlib.sha256(data).hexdigest()
    if got != want:
        die(f"checksum mismatch for {asset_path}: expected {want}, got {got}")
    return data


def record_line(arcname: str, data: bytes) -> str:
    digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()
    return f"{arcname},sha256={digest},{len(data)}"


def build_wheel(version: str, asset: str, tags: list, script_name: str,
                binary: bytes, license_text: str, out_dir: str) -> str:
    dist = f"milkai-{version}"
    tag_arg = ".".join(tags)
    wheel_path = os.path.join(out_dir, f"{dist}-py3-none-{tag_arg}.whl")

    metadata = f"""Metadata-Version: 2.4
Name: milkai
Version: {version}
Summary: {SUMMARY}
License-Expression: MIT
Classifier: Programming Language :: Go
Project-URL: repository, https://github.com/scoutme/milk
Project-URL: homepage, https://milkai.dev
Requires-Python: >=3.7
Description-Content-Type: text/markdown

{DESCRIPTION}"""

    wheel_meta = "Wheel-Version: 1.0\nGenerator: milk-packaging\nRoot-Is-Purelib: false\n"
    for tag in tags:
        wheel_meta += f"Tag: py3-none-{tag}\n"

    entry_points = "[console_scripts]\n\n[gui_scripts]\n\n"

    entries = [
        (f"{dist}.data/scripts/{script_name}", binary, 0o100755),
        # Install-channel stamp (issue #508): pip installs .data/scripts/*
        # into the scripts dir, so the stamp lands beside the binary and
        # /update routes updates to pip instead of replacing its file.
        (f"{dist}.data/scripts/{script_name}.channel", b"channel: pypi\n", 0o100644),
        (f"{dist}.dist-info/METADATA", metadata.encode(), 0o100644),
        (f"{dist}.dist-info/WHEEL", wheel_meta.encode(), 0o100644),
        (f"{dist}.dist-info/entry_points.txt", entry_points.encode(), 0o100644),
        (f"{dist}.dist-info/licenses/LICENSE", license_text.encode(), 0o100644),
    ]

    record = "".join(record_line(name, data) + "\n" for name, data, _ in entries)
    record += f"{dist}.dist-info/RECORD,,\n"
    entries.append((f"{dist}.dist-info/RECORD", record.encode(), 0o644))

    os.makedirs(out_dir, exist_ok=True)
    with zipfile.ZipFile(wheel_path, "w", zipfile.ZIP_DEFLATED) as z:
        for name, data, mode in entries:
            info = zipfile.ZipInfo(name)
            # Full S_IFREG mode in external_attr + create_system=Unix (3):
            # pip only preserves the executable bit when the archive entry
            # carries a real file mode (verified against go-task-bin's
            # wheels: 0o100755 installs -rwxr-xr-x, bare 0o755 installs
            # -rw-r--r-- and the script lands non-executable).
            info.external_attr = mode << 16
            info.create_system = 3
            info.compress_type = zipfile.ZIP_DEFLATED
            z.writestr(info, data)
    return wheel_path


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--assets", required=True, help="directory with release binaries + .sha256 sidecars")
    ap.add_argument("--version", required=True, help="milkai version (= milk release, e.g. 1.0.0)")
    ap.add_argument("--out", default="dist", help="output directory (default: dist/)")
    args = ap.parse_args()

    if not os.path.exists(LICENSE_FILENAME):
        die(f"LICENSE.md not found at {LICENSE_FILENAME}")
    with open(LICENSE_FILENAME) as f:
        license_text = f.read()

    built = []
    for asset, tags, script_name in PLATFORMS:
        path = os.path.join(args.assets, asset)
        if not os.path.exists(path):
            die(f"missing release asset {path}")
        binary = verify(path)
        out = build_wheel(args.version, asset, tags, script_name, binary, license_text, args.out)
        print(f"built {out} ({len(binary)} bytes binary)")
        built.append(out)
    print(f"{len(built)} wheels ready in {args.out}/")


if __name__ == "__main__":
    main()
