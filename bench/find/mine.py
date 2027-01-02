"""Make questions for bench/find from real commits.

    python3 mine.py OUT.json CLONES BASES REPO...

CLONES/REPO is a clone with a few hundred commits of history. A commit up to
HISTORY back is checked out in BASES/REPO, where the later ones have not
happened yet. Each later commit that changed 1 to 8 existing source files is a
question: its title is what was asked, and those files are the right answer.
Every question carries the commit its repository was at, so the set can be
scored again on the same files.
"""
import json
import os
import re
import subprocess
import sys

OUT, CLONES, BASES, REPOS = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
PER_REPO = 25
HISTORY = 300


def g(n, *a):
    return subprocess.run(['git', '-C', f'{CLONES}/{n}', *a], capture_output=True, text=True, check=True).stdout


SRC = re.compile(r'\.(go|py|ts|tsx|js|jsx|mjs|rs|java|rb|php|cs|ex|exs|kt|c|cc|cpp|h|hpp|vue|svelte|heex|proto|swift|scala|lua|dart|erb|haml|jelly)$')
TEST = re.compile(r'(^|/)(tests?|specs?|__tests__|__mocks__|testdata|fixtures|e2e|docs?|examples?|playground)/|_test\.|\.test\.|\.spec\.|Tests?\.\w+$|(^|/)test_|generated|\.gen\.|locale|\.d\.ts$|assets/prost|db/schema|ModelSnapshot|[dD]esigner\.cs|/migrat')
SKIP = re.compile(r'bump|dependenc|release|translat|typo|lint|changelog|upgrade|version|deps|CI\b|revert|merge', re.I)
PREFIX = r'^\w+(\([^)]*\))?!?:\s*'

out = []
for n in REPOS:
    hist = g(n, 'rev-list', '--first-parent', 'HEAD').split()
    base = f'{BASES}/{n}'
    if not os.path.exists(base):
        # A commit at the edge of a shallow clone has no parent to compare with.
        g(n, 'worktree', 'add', '--detach', os.path.abspath(base), hist[max(0, min(HISTORY, len(hist) - 2))])
    at = subprocess.run(['git', '-C', base, 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True).stdout.strip()
    have = set(subprocess.run(['git', '-C', base, 'ls-files'], capture_output=True, text=True, check=True).stdout.splitlines())
    kept = 0
    log = g(n, 'log', '--reverse', '--no-merges', '--no-renames', '--name-status', '--format=%x01%h%x02%s%x02%b%x03', f'{at}..HEAD')
    for block in log.split('\x01')[1:]:
        sha, subject, rest = block.split('\x02', 2)
        body, _, files = rest.partition('\x03')
        title = re.sub(r'\(#\d+\)|' + PREFIX + r'|^\[[^\]]*\]\s*|#\d+', '', subject).strip()
        title = re.sub(PREFIX, '', title)
        if SKIP.search(subject) or len(title.split()) < 4:
            continue
        changed = [line.split('\t') for line in files.strip().splitlines() if '\t' in line]
        right = [f[-1] for f in changed if f[0] == 'M' and SRC.search(f[-1]) and not TEST.search(f[-1])]
        if not 1 <= len(right) <= 8 or len(changed) > 25 or any(f not in have for f in right):
            continue
        para = body.strip().split('\n\n')[0].replace('\n', ' ')[:400]
        if re.match(r'(Co-auth|Signed|\*|http)', para):
            para = ''
        out.append({'repo': n, 'at': at, 'sha': sha, 'q': title, 'long': f'{title}. {para}'.strip(), 'right': right})
        kept += 1
        if kept >= PER_REPO:
            break
    print(n, len(have), 'files,', kept, 'questions')
with open(OUT, 'w') as f:
    json.dump(out, f, indent=1)
