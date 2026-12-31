#!/usr/bin/env python3
"""Pick past changes that missed a file, from git history alone.

  pick.py <dir of bare clones> <candidates.json>

A case is a pair of commits on the default branch:
  fix     its message says something was left out (OMISSION) and names one
          earlier commit, by SHA or by the (#N) of its squash merge
  change  that earlier commit, at most 90 days older
and at least one source file that the fix modified, that existed when the
change was made, and that the change did not touch: the missed file.
Both commits must be small, so that the missed file means something.
No codemap output is read here.
"""
import json
import multiprocessing
import re
import subprocess
import sys
from pathlib import Path

OMISSION = re.compile(
    r"\b(forgot(ten)?|missed|overlooked|left[- ]?over|left out|left behind|omitted|"
    r"follow[- ]?up (to|for|of|on)|(should|must|needed to) (also )?have been|did(n't| not) (also )?update|"
    r"was(n't| not) updated|were(n't| not) updated|incomplete)\b", re.I)
SOURCE = {".go", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".py", ".rs",
          ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh"}
SKIP = re.compile(r"(^|/)(vendor|third_party|thirdparty|node_modules|dist|build|examples/jsm/libs)/|\.min\.|\.d\.ts$")
REC, SEP = "<<~record~>>", "<<~field~>>"
MAX_CHANGE, MAX_FIX, MAX_DAYS = 20, 5, 90


def is_source(p):
    return Path(p).suffix in SOURCE and not SKIP.search(p)


def history(repo):
    """{sha: commit}, newest first. Merge commits are left out."""
    out = subprocess.run(["git", "-C", repo, "log", "--no-merges", "--no-renames", "--name-status",
                          f"--format={REC}%H{SEP}%P{SEP}%ct{SEP}%B{SEP}"], capture_output=True, check=True).stdout.decode("utf-8", "replace")
    commits = {}
    for chunk in out.split(REC)[1:]:
        sha, parents, when, message, names = chunk.split(SEP)
        files = dict(reversed(l.split("\t", 1)) for l in names.strip().splitlines() if "\t" in l)
        commits[sha] = {"sha": sha, "parent": parents.split(" ")[0], "time": int(when), "message": message.strip(), "files": files}
    return commits


def pick(repo):
    cases = []
    commits = history(repo)
    by_pr, by_short = {}, {}
    for c in commits.values():
        m = re.search(r"\(#(\d+)\)\s*$", c["message"].split("\n")[0])
        if m:
            by_pr.setdefault(m.group(1), []).append(c)
        by_short.setdefault(c["sha"][:7], []).append(c)
    n = {"commits": len(commits), "say_omission": 0, "name_one_change": 0, "missed_a_source_file": 0}
    for fix in commits.values():
        if not OMISSION.search(fix["message"]):
            continue
        n["say_omission"] += 1
        subject, _, body = fix["message"].partition("\n")
        own = re.search(r"\(#(\d+)\)\s*$", subject)
        named = {c["sha"]: c for h in re.findall(r"\b[0-9a-f]{7,40}\b", fix["message"])
                 for c in by_short.get(h[:7], []) if c["sha"].startswith(h)}
        named.update({c["sha"]: c for p in re.findall(r"#(\d+)\b", fix["message"])
                      if not own or p != own.group(1) for c in by_pr.get(p, [])})
        named = [c for c in named.values() if 0 < fix["time"] - c["time"] <= MAX_DAYS * 86400]
        if len(named) != 1:
            continue
        n["name_one_change"] += 1
        change = named[0]
        touched = [f for f in change["files"] if is_source(f)]
        fixed = [f for f in fix["files"] if is_source(f)]
        missed = [f for f in fixed if fix["files"][f] == "M" and f not in change["files"]]
        if not missed or not 1 <= len(touched) <= MAX_CHANGE or len(fixed) > MAX_FIX:
            continue
        tree = subprocess.run(["git", "-C", repo, "ls-tree", "-r", "--name-only", change["sha"], "--", *missed],
                              capture_output=True, text=True, check=True).stdout.splitlines()
        missed = [f for f in missed if f in tree]
        if not missed:
            continue
        n["missed_a_source_file"] += 1
        cases.append({"repo": repo.name[:-4].replace("__", "/", 1), "change": change["sha"], "parent": change["parent"],
                      "fix": fix["sha"], "days": round((fix["time"] - change["time"]) / 86400, 1),
                      "change_message": change["message"][:1200], "fix_message": fix["message"][:2500],
                      "changed": sorted(touched), "missed": sorted(missed)})
    return repo.name[:-4], n, cases


def main():
    clones, dest = Path(sys.argv[1]), Path(sys.argv[2])
    cases, funnel = [], {}
    with multiprocessing.Pool() as pool:
        for name, n, found in pool.imap(pick, sorted(clones.glob("*.git"))):
            funnel[name] = n
            cases += found
    # One case per change: the earliest fix speaks for it.
    cases.sort(key=lambda c: (c["repo"], c["change"], c["days"]))
    first = {}
    for c in cases:
        first.setdefault((c["repo"], c["change"]), c)
    cases = list(first.values())
    for i, c in enumerate(cases, 1):
        c["id"] = f"c{i:03}"
    dest.write_text(json.dumps({"schema": "codemap.missed-files.candidates/v1", "funnel": funnel, "cases": cases}, indent=1) + "\n")
    print(len(cases), "candidates")


if __name__ == "__main__":
    main()
