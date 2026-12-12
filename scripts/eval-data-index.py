#!/usr/bin/env python3
"""Generate docs/eval-data/index.html: every published file, linked directly.

The site is served as static files with no directory listings, so the
evaluation data needs a real page that links to each file. The grouping and
the one-line descriptions come from docs/eval-data/sets.json; the file lists
come from the folders on disk. The script fails if a folder has no entry or an
entry names a folder that does not exist.

usage: python3 scripts/eval-data-index.py        (run from the repository root)
"""
import html
import json
import os
import sys

ROOT = os.path.join("docs", "eval-data")
SKIP = {"index.html", "sets.json"}


def human(n):
    if n < 1024:
        return f"{n} B"
    if n < 1024 * 1024:
        return f"{n // 1024} KB"
    return f"{n / (1024 * 1024):.1f} MB"


def files_in(folder):
    out = []
    for dirpath, _, names in os.walk(os.path.join(ROOT, folder)):
        for name in sorted(names):
            path = os.path.join(dirpath, name)
            out.append((os.path.relpath(path, ROOT).replace(os.sep, "/"), os.path.getsize(path)))
    # results.json and experiment.yaml first, then the rest alphabetically
    first = {"results.json": 0, "experiment.yaml": 1}
    out.sort(key=lambda f: (first.get(os.path.basename(f[0]), 2), f[0]))
    return out


def main():
    meta = json.load(open(os.path.join(ROOT, "sets.json"), encoding="utf-8"))
    on_disk = sorted(d for d in os.listdir(ROOT) if os.path.isdir(os.path.join(ROOT, d)))
    listed = [f for s in meta["sets"] for f in s["folders"]]
    missing = [d for d in on_disk if d not in listed]
    ghosts = [f for f in listed if f not in on_disk]
    if missing or ghosts:
        sys.exit(f"sets.json mismatch: no entry for {missing}; no folder for {ghosts}")

    parts = [
        "<!doctype html>", '<html lang="en"><head><meta charset="utf-8">',
        "<title>milk evaluation data</title>",
        '<meta name="viewport" content="width=device-width, initial-scale=1">',
        "<style>body{font:16px/1.5 system-ui,sans-serif;max-width:60rem;margin:2rem auto;padding:0 1rem}"
        "h2{margin-top:2.2rem;border-bottom:1px solid #ccc}h3{margin:1.4rem 0 .2rem}"
        "table{border-collapse:collapse;width:100%}td{padding:.1rem .6rem .1rem 0;vertical-align:top}"
        "td.n{text-align:right;white-space:nowrap;color:#666}.d{color:#444;margin:.1rem 0 .4rem}"
        "nav a{margin-right:.8rem}code{font-size:.95em}</style></head><body>",
        "<h1>milk evaluation data</h1>",
        f"<p>{html.escape(meta['intro'])}</p>",
    ]
    titles = {a["id"]: a["title"] for a in meta["articles"]}
    unknown = sorted({a for s in meta["sets"] for a in s["articles"]} - set(titles))
    if unknown:
        sys.exit(f"sets.json: unknown article ids {unknown}")
    parts.append("<nav>Jump to: " + "".join(
        f'<a href="#{html.escape(a["id"])}">{html.escape(a["title"])}</a>' for a in meta["articles"]) + "</nav>")
    for art in meta["articles"]:
        title = html.escape(art["title"])
        if art.get("url"):
            title = f'<a href="{html.escape(art["url"], quote=True)}">{title}</a>'
        parts.append(f'<h2 id="{html.escape(art["id"])}">{title}</h2>')
        for s in meta["sets"]:
            if s["articles"][0] != art["id"]:
                continue
            note = ""
            if len(s["articles"]) > 1:
                note = " (also used in: " + "; ".join(html.escape(titles[a]) for a in s["articles"][1:]) + ")"
            parts.append(f'<p class="d">{html.escape(s["description"])}{note}</p>')
            for folder in s["folders"]:
                parts.append(f'<h3 id="{folder}"><code>{folder}</code></h3><table>')
                for rel, size in files_in(folder):
                    href = html.escape(rel, quote=True)
                    parts.append(f'<tr><td><a href="{href}">{html.escape(rel[len(folder) + 1:])}</a></td><td class="n">{human(size)}</td></tr>')
                parts.append("</table>")
    parts.append("</body></html>\n")
    with open(os.path.join(ROOT, "index.html"), "w", encoding="utf-8") as f:
        f.write("\n".join(parts))
    print(f"wrote {os.path.join(ROOT, 'index.html')}: {len(on_disk)} folders")


if __name__ == "__main__":
    main()
