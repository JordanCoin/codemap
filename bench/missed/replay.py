#!/usr/bin/env python3
"""Replay each case: would codemap have named the missed file?

  replay.py <cases.json> <out.json> --codemap <binary> --work <dir> [--jobs N] [--case ID]

Each change is checked out as it was, and three lists of files outside its diff
are made from the change alone:
  codemap    `codemap blast-radius --ref <parent>`, without its display limit
  text       files that share rare identifiers with the changed lines, rarest
             first: what a careful grep would turn up
  directory  source files in the same directories as the changed ones
"""
import argparse
import concurrent.futures
import json
import math
import re
import shutil
import subprocess
import sys
import time
from collections import Counter, deque
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from pick import is_source  # noqa: E402

WORD = re.compile(r"[A-Za-z_][A-Za-z0-9_]{4,}")
MAX_DF = 50


def git(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, timeout=500).stdout.decode("utf-8", "replace")


def checkout(case, dest):
    if (dest / ".git").exists():
        return
    dest.mkdir(parents=True)
    git(dest, "init", "-q")
    git(dest, "fetch", "-q", "--depth", "2", f"https://github.com/{case['repo']}", case["change"])
    git(dest, "checkout", "-q", "FETCH_HEAD")


def text_list(root, changed):
    diff = git(root, "diff", "--no-renames", "-U0", "HEAD~1", "HEAD", "--", *[f for f in changed if is_source(f)])
    words = {w for line in diff.splitlines() if line[:1] in "+-" and line[:3] not in ("+++", "---") for w in WORD.findall(line)}
    files = {}
    for f in git(root, "ls-files").splitlines():
        if is_source(f) and f not in changed and (root / f).is_file():
            files[f] = words & set(WORD.findall((root / f).read_text("utf-8", "replace")))
    df = Counter(w for ws in files.values() for w in ws)
    score = {f: sum(math.log(len(files) / df[w]) for w in ws if df[w] <= MAX_DF) for f, ws in files.items()}
    return sorted((f for f in files if score[f] > 0), key=lambda f: (-score[f], f))


def hops(edges, starts, target):
    """Fewest import steps from target up to a changed file (as a dependent),
    and in any direction."""
    def bfs(nbrs):
        seen, q = {s: 0 for s in starts}, deque(starts)
        while q:
            n = q.popleft()
            for m in nbrs.get(n, ()):
                if m not in seen:
                    seen[m] = seen[n] + 1
                    q.append(m)
        return seen.get(target)
    rev, both = {}, {}
    for a, b in edges:
        rev.setdefault(b, []).append(a)
        both.setdefault(a, []).append(b)
        both.setdefault(b, []).append(a)
    return bfs(rev), bfs(both)


def run(case, args):
    root = args.work / case["id"]
    row = dict(case)
    try:
        checkout(case, root)
        changed = git(root, "diff", "--no-renames", "--name-only", "HEAD~1", "HEAD").splitlines()
        started = time.time()
        p = subprocess.run([args.codemap, "blast-radius", "--json", "--ref", "HEAD~1", "--max-affected", "1000000",
                            "--max-context", "1000000", "--max-changed-files", "100000", "."],
                           cwd=root, capture_output=True, text=True, timeout=300, stdin=subprocess.DEVNULL)
        row["seconds"] = round(time.time() - started, 1)
        if p.returncode != 0 or not p.stdout.strip():
            raise RuntimeError(f"blast-radius exit {p.returncode}: {(p.stderr or p.stdout)[-400:]}")
        bundle = json.loads(p.stdout)
        path = lambda e: e["path"]
        row["lists"] = {"codemap": list(map(path, bundle.get("impacted_outside_diff") or [])),
                        "text": text_list(root, set(changed)),
                        "directory": sorted(f for f in git(root, "ls-files").splitlines() if is_source(f) and f not in changed
                                            and str(Path(f).parent) in {str(Path(c).parent) for c in changed if is_source(c)})}
        row["imports_of_changed"] = list(map(path, bundle.get("dependency_context_outside_diff") or []))
        row["coverage"] = bundle["deps"].get("coverage_status")
        row["notes"] = (bundle["deps"].get("coverage_notes") or [])[:3]
        row["only"] = bundle["diff"].get("only")
    except (RuntimeError, subprocess.SubprocessError, ValueError) as e:
        row["error"] = str(e)[:600]
        return row
    edges_file = root / ".git" / "bench.edges"
    listing = root / ".git" / "bench.files"
    listing.write_text("\n".join(f for f in git(root, "ls-files").splitlines() if is_source(f)))
    try:
        p = subprocess.run([sys.executable, str(HERE.parent / "codemap_edges.py"), args.codemap, str(root), str(listing), str(edges_file)],
                           capture_output=True, text=True, timeout=240)
    except subprocess.TimeoutExpired:
        row["graph_error"] = "no graph after 240s"
        return row
    if p.returncode == 0:
        edges = [tuple(l.split("\t")) for l in edges_file.read_text().splitlines()]
        nodes = {n for e in edges for n in e}
        row["hops"] = {m: hops(edges, [c for c in changed if c in nodes], m) for m in case["missed"]}
    else:
        row["graph_error"] = p.stderr[-300:]
    return row


def summarize(rows):
    ok = [r for r in rows if "error" not in r]
    print(f"{len(ok)} of {len(rows)} replayed")
    for r in rows:
        if "error" in r:
            print(f"{r['id']} {r['repo']} ERROR {r['error'][:200]}")
            continue
        at = {name: [l.index(m) + 1 if m in l else None for m in r["missed"]] for name, l in r["lists"].items()}
        print(f"{r['id']} {r['repo']} {r['kind']} changed={r['changed']} codemap {at['codemap']} of {len(r['lists']['codemap'])}"
              f" | text {at['text']} of {len(r['lists']['text'])} | dir {at['directory']} of {len(r['lists']['directory'])}"
              f" | hops {list(r.get('hops', {}).values())} | {r['coverage']} {r['seconds']}s")
    def rate(name, cut):
        n = sum(any(m in r["lists"][name][:cut(r)] for m in r["missed"]) for r in ok)
        return f"{n}/{len(ok)}"
    whole = lambda r: None
    size = lambda r: len(r["lists"]["codemap"])
    print("codemap, whole list", rate("codemap", whole), "| first 12", rate("codemap", lambda r: 12))
    print("text, same length as codemap's", rate("text", size), "| first 12", rate("text", lambda r: 12), "| first 30", rate("text", lambda r: 30))
    print("directory, whole", rate("directory", whole))
    lens = sorted(map(size, ok))
    print("codemap list length: median", lens[len(lens) // 2], "max", lens[-1], "empty", lens.count(0))
    for kind in ("broke", "sibling"):
        ks = [r for r in ok if r["kind"] == kind]
        print(kind, f"codemap {sum(any(m in r['lists']['codemap'] for m in r['missed']) for r in ks)}/{len(ks)}")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("cases", type=Path)
    ap.add_argument("out", type=Path)
    ap.add_argument("--codemap", required=True)
    ap.add_argument("--work", type=Path, required=True)
    ap.add_argument("--jobs", type=int, default=2)
    ap.add_argument("--case", action="append")
    args = ap.parse_args()
    args.codemap = str(Path(shutil.which(args.codemap) or sys.exit("codemap not found")).resolve())
    args.work = args.work.resolve()
    cases = [c for c in json.loads(args.cases.read_text())["cases"] if not args.case or c["id"] in args.case]
    with concurrent.futures.ThreadPoolExecutor(args.jobs) as pool:
        rows = list(pool.map(lambda c: run(c, args), cases))
    args.out.write_text(json.dumps({"schema": "codemap.missed-files.replay/v1", "rows": rows}, indent=1) + "\n")
    summarize(rows)


if __name__ == "__main__":
    main()
