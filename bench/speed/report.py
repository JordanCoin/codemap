#!/usr/bin/env python3
"""Markdown table and totals from run.py's rows: report.py OUT/rows.jsonl

∅ = printed nothing · ~ = printed, but said something was not ready in time
"""
import json, sys
from collections import defaultdict
from pathlib import Path

CASES = ["tree-cold", "tree-hot", "start-cold", "start-second", "start-warm", "codex-warm", "subagent-first",
         "branch-start-cold", "branch-start-warm", "branch-diff", "setup-start-cold", "setup-start-warm",
         "upgrade-start", "upgrade-start-next"]
here = Path(__file__).with_name("repos.tsv")
language = {r.split("\t")[1].replace("/", "__"): r.split("\t")[0] for r in here.read_text().splitlines()}
files = {r.split("\t")[1].replace("/", "__"): int(r.split("\t")[3]) for r in here.read_text().splitlines()}

rows = [json.loads(line) for line in open(sys.argv[1])]
for r in rows:
    if "error" in r:
        print("HARNESS ERROR", r, file=sys.stderr)
data, builds = defaultdict(dict), []
for r in rows:
    if "bytes" in r:
        data[r["repo"]][r["build"], r["case"]] = r
        if r["build"] not in builds:
            builds.append(r["build"])


def cell(r):
    if not r:
        return "-"
    late = any("not ready" in n for n in r["notices"])
    return f"{r['secs']:.1f}" + ("∅" if r["bytes"] < 5 else "~" if late else "")


print("Seconds, " + " / ".join(builds) + "\n")
print("| repo | language | files | " + " | ".join(CASES) + " |")
print("|" + "---|" * (len(CASES) + 3))
for repo in sorted(data, key=lambda r: files.get(r, 0)):
    print(f"| {repo.replace('__', '/')} | {language.get(repo, '?')} | {files.get(repo, 0)} | "
          + " | ".join(" / ".join(cell(data[repo].get((b, c))) for b in builds) for c in CASES) + " |")

print("\n| case | build | repos | printed nothing | partial | median s | slowest s |")
print("|---|---|---|---|---|---|---|")
for case in CASES:
    for b in builds:
        got = [x[b, case] for x in data.values() if (b, case) in x]
        if got:
            secs = sorted(r["secs"] for r in got)
            print(f"| {case} | {b} | {len(got)} | {sum(r['bytes'] < 5 for r in got)} | "
                  f"{sum('~' in cell(r) for r in got)} | {secs[len(secs) // 2]:.1f} | {secs[-1]:.1f} |")
