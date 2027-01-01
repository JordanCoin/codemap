#!/usr/bin/env python3
"""Draw the sample to read: sample.py <candidates.json>   (prints it)

At most 2 candidates per repository, then 130 at random, with a fixed seed.
"""
import json
import random
import sys

rng = random.Random(20261230)
cases = json.load(open(sys.argv[1]))["cases"]
rng.shuffle(cases)
seen, kept = {}, []
for c in cases:
    seen[c["repo"]] = seen.get(c["repo"], 0) + 1
    if seen[c["repo"]] <= 2:
        kept.append(c)
for c in kept[:130]:
    show = " | ".join(" ".join(c[k].split())[:n] for k, n in (("change_message", 110), ("fix_message", 520)))
    short = lambda fs: ", ".join(fs[:4]) + (f" +{len(fs) - 4}" if len(fs) > 4 else "")
    print(f"{c['id']} {c['repo']} | {show}\n   CHANGED {short(c['changed'])}\n   MISSED {short(c['missed'])}")
print(len(kept), "after the cap", file=sys.stderr)
