#!/usr/bin/env python3
"""Pre-registered mechanical selection of C# held-out repos.

Input: bench/selection/search-csharp.json, one committed GitHub search page
(its `q` is the query; sorted by stars, top 40). Never calls the GitHub API.

Rule, in star order; the first three that pass are added to the held-out set:
  1. skip a repo already in the manifest under csharp, or dropped from it
  2. skip a collection topic (the list in select_ccrust.py)
  3. SHA = default branch head at selection time
  4. a .sln or .slnx at the repo root
  5. 100 to 3000 .cs files outside the directories select_ccrust.py skips
No substitution: a repo whose truth cannot be built is reported as such.

usage: python3 -P select_csharp.py <search-json> <manifest.json> <clone-cache-dir>
"""
import json
import os
import sys

# Appended, not prepended: bench/select.py would shadow the stdlib module.
sys.path.append(os.path.dirname(os.path.abspath(__file__)))
from select_ccrust import COLLECTION_TOPICS, MAX_FILES, MIN_FILES, SKIP_DIRS, head_sha, tree_paths  # noqa: E402

DROPPED = {"AutoDarkMode/Windows-Auto-Night-Mode"}


def main(search_path, manifest_path, cache_dir):
    search = json.load(open(search_path))
    manifest = json.load(open(manifest_path))
    os.makedirs(cache_dir, exist_ok=True)
    taken = DROPPED | {r["repo"] for g in manifest["groups"].values() for r in g.get("csharp", [])}
    accepted, log = [], []
    for rank, item in enumerate(search["items"], 1):
        if len(accepted) == 3:
            break
        name = item["full_name"]
        url = f"https://github.com/{name}"
        entry = {"rank": rank, "repo": name}
        log.append(entry)
        bad = sorted(set(item.get("topics") or []) & COLLECTION_TOPICS)
        if name in taken:
            entry["decision"] = "excluded: already used"
        elif bad:
            entry["decision"] = f"excluded: collection topic {bad}"
        else:
            sha, paths = tree_paths(url, head_sha(url), cache_dir, name)
            solutions = [p for p in paths if "/" not in p and p.endswith((".sln", ".slnx"))]
            n = sum(p.endswith(".cs") and not SKIP_DIRS & set(p.split("/")[:-1]) for p in paths)
            if not solutions:
                entry["decision"] = "excluded: no solution at root"
            elif not MIN_FILES <= n <= MAX_FILES:
                entry["decision"] = f"excluded: {n} source files"
            else:
                entry["decision"] = "accepted"
                accepted.append({"repo": name, "url": url, "sha": sha, "slug": name.replace("/", "__"),
                                 # .slnx sorts after .sln, and is the newer format
                                 "solution": sorted(solutions)[-1], "source_files": n})
        print(rank, name, entry["decision"], flush=True)
    manifest["groups"]["held_out"].setdefault("csharp", []).extend(accepted)
    manifest.setdefault("extensions", {})["csharp"] = {
        "search": os.path.basename(search_path), "query": search["q"], "substitution": "none",
        "rule": __doc__.split("Rule, in star order; ", 1)[1].split("usage:", 1)[0].strip(), "screen_log": log}
    with open(manifest_path, "w") as fh:
        json.dump(manifest, fh, indent=1, ensure_ascii=False)
        fh.write("\n")


if __name__ == "__main__":
    if len(sys.argv) != 4:
        sys.exit(__doc__)
    main(*sys.argv[1:])
