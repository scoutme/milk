#!/usr/bin/env python3
"""Adoption page: count milk adoption through the distribution channels.

Wraps counters the channels already keep public (no client telemetry, no
personal data) into docs/adoption/ - an index page plus one JSON snapshot
per run. Stdlib only. Sources:

- GitHub releases: per-asset download counts for scoutme/milk (= install.sh
  and npm-binary installs, per version and platform)
- GitHub repo: stars / forks / open issues (engagement proxies)
- npm registry: milkai package downloads (day / week / month)
- PyPI via pypistats.org: milkai wheel downloads (day / week / month)

Usage:  python3 scripts/adoption_snapshot.py [--date YYYY-MM-DD]
Env:    GITHUB_TOKEN optional (higher API rate limits)

Run weekly by .github/workflows/adoption.yml; git history of
docs/adoption/snapshots/ is the time series.
"""

import datetime
import json
import os
import re
import sys
import urllib.request

REPO = "scoutme/milk"
NPM_PKG = "milkai"
PYPI_PKG = "milkai"
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT_DIR = os.path.join(ROOT, "docs", "adoption")
SNAP_DIR = os.path.join(OUT_DIR, "snapshots")


def fetch(url):
    req = urllib.request.Request(url, headers={"User-Agent": "milk-adoption-snapshot",
                                               "Accept": "application/json"})
    tok = os.environ.get("GITHUB_TOKEN")
    if tok and "api.github.com" in url:
        req.add_header("Authorization", "Bearer " + tok)
    with urllib.request.urlopen(req, timeout=60) as r:
        return json.loads(r.read().decode())


def platform_of(asset_name):
    """milk-linux-amd64 -> linux-amd64; milk-windows-amd64.exe -> windows-amd64;
    checksum sidecars -> None (not installs)."""
    if asset_name.endswith(".sha256"):
        return None
    name = re.sub(r"^milk-", "", asset_name)
    name = re.sub(r"\.exe$", "", name)
    return name


def semver_key(tag):
    """Numeric release ordering — a lexicographic sort puts v0.10.x before v0.5.x."""
    return tuple(int(x) for x in tag.lstrip("v").split("-")[0].split(".") if x.isdigit())


def collect():
    snap = {"repo": REPO, "package": NPM_PKG}

    releases = fetch(f"https://api.github.com/repos/{REPO}/releases")
    rel = {}
    for r in releases:
        by_platform = {}
        binary_total = 0
        for a in r.get("assets", []):
            p = platform_of(a["name"])
            if p:
                by_platform[p] = by_platform.get(p, 0) + a["download_count"]
                binary_total += a["download_count"]
        rel[r["tag_name"]] = {"released": r.get("published_at", "")[:10],
                              "binary_downloads": binary_total,
                              "by_platform": dict(sorted(by_platform.items()))}
    snap["github_releases"] = dict(sorted(rel.items(), key=lambda kv: semver_key(kv[0])))

    repo = fetch(f"https://api.github.com/repos/{REPO}")
    snap["github_repo"] = {"stars": repo.get("stargazers_count", 0),
                           "forks": repo.get("forks_count", 0),
                           "open_issues": repo.get("open_issues_count", 0)}

    npm = {}
    for period in ("last-day", "last-week", "last-month"):
        d = fetch(f"https://api.npmjs.org/downloads/point/{period}/{NPM_PKG}")
        npm[period.replace("-", "_")] = d.get("downloads", 0)
    snap["npm"] = npm

    d = fetch(f"https://pypistats.org/api/packages/{PYPI_PKG}/recent")["data"]
    snap["pypi"] = {"last_day": d.get("last_day", 0),
                    "last_week": d.get("last_week", 0),
                    "last_month": d.get("last_month", 0)}
    return snap


def load_all():
    out = []
    if os.path.isdir(SNAP_DIR):
        for f in sorted(os.listdir(SNAP_DIR)):
            if f.endswith(".json"):
                with open(os.path.join(SNAP_DIR, f)) as fh:
                    out.append(json.load(fh))
    return out


def page(snap):
    lines = ["# Adoption",
             "",
             "What the distribution channels say about milk's spread. These are",
             "the registries' own public counters - release-asset downloads, npm",
             "and PyPI installs - wrapped up in one place. milk ships **no",
             "telemetry**: nothing is collected from your machine to build this",
             "page. Updated weekly; the raw snapshots live in the repository",
             "under `docs/adoption/snapshots/`.",
             "",
             f"## Latest ({snap['date']})",
             "",
             "| channel | day | week | month |",
             "|---|---:|---:|---:|",
             f"| `npm install -g milkai` | {snap['npm']['last_day']} | {snap['npm']['last_week']} | {snap['npm']['last_month']} |",
             f"| `pip install milkai` | {snap['pypi']['last_day']} | {snap['pypi']['last_week']} | {snap['pypi']['last_month']} |",
             "",
             "### Release binary downloads (install.sh and npm's bundled fetch)",
             "",
             "| release | total | linux-amd64 | linux-arm64 | darwin-amd64 | darwin-arm64 | windows-amd64 |",
             "|---|---:|---:|---:|---:|---:|---:|",
             ]
    for tag, r in sorted(snap["github_releases"].items(), key=lambda kv: semver_key(kv[0]), reverse=True):
        bp = r["by_platform"]
        g = lambda p: bp.get(p, 0)
        lines.append(f"| {tag} | {r['binary_downloads']} | {g('linux-amd64')} | "
                     f"{g('linux-arm64')} | {g('darwin-amd64')} | {g('darwin-arm64')} | {g('windows-amd64')} |")
    gr = snap["github_repo"]
    lines += ["",
              f"Repository engagement: **{gr['stars']}** stars, {gr['forks']} forks, "
              f"{gr['open_issues']} open issues.",
              "",
              "## History",
              "",
              "| date | release binaries | npm week | pypi week | stars |",
              "|---|---:|---:|---:|---:|",
              ]
    for s in sorted(load_all(), key=lambda x: x["date"]):
        tot = sum(r["binary_downloads"] for r in s["github_releases"].values())
        lines.append(f"| {s['date']} | {tot} | {s['npm']['last_week']} | "
                     f"{s['pypi']['last_week']} | {s['github_repo']['stars']} |")
    lines += ["",
              "*What these numbers mean:* a download is not an install and an",
              "install is not active use. npm counts include registry mirrors and",
              "CI, and release-binary counts double-count npm installs (the",
              "package fetches the binary at install time). Read the trend, not",
              "the absolutes.",
              ""]
    return "\n".join(lines)


def main():
    date = datetime.date.today().isoformat()
    if len(sys.argv) == 3 and sys.argv[1] == "--date":
        date = sys.argv[2]
    snap = collect()
    snap["date"] = date
    os.makedirs(SNAP_DIR, exist_ok=True)
    with open(os.path.join(SNAP_DIR, f"{date}.json"), "w") as f:
        json.dump(snap, f, indent=1, sort_keys=True)
        f.write("\n")
    with open(os.path.join(OUT_DIR, "index.md"), "w") as f:
        f.write(page(snap))
    print(f"snapshot: docs/adoption/snapshots/{date}.json")
    print(f"page:     docs/adoption/index.md")


if __name__ == "__main__":
    main()
