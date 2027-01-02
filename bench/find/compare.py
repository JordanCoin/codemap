"""Say whether two runs of bench/find differ by more than chance.

    python3 compare.py BEFORE.json AFTER.json    (or one file, for its interval)
    python3 compare.py --join OUT REPO...        (what run.sh calls: joins the
        files of OUT/by-repo and compares every setting tried with the default)

Questions from one repository are not independent, so the 95% interval comes
from drawing whole repositories again and again, not single questions.
"""
import glob
import json
import os
import random
import sys

DRAWS = 4000


def load(path):
    with open(path) as f:
        rows = json.load(f)
    return {(r['repo'], r['q']): {'first': r['rank'] == 1, 'top 5': 1 <= r['rank'] <= 5, 'top 10': 1 <= r['rank'] <= 10,
                                  'share in top 10': r['recall10']} for r in rows}


def interval(by_repo):
    """The mean over all questions, and its 95% interval over repositories."""
    repos, rng = list(by_repo.values()), random.Random(1)
    means = []
    for _ in range(DRAWS):
        drawn = [v for values in rng.choices(repos, k=len(repos)) for v in values]
        means.append(sum(drawn) / len(drawn))
    means.sort()
    flat = [v for values in repos for v in values]
    return 100 * sum(flat) / len(flat), 100 * means[int(DRAWS * .025)], 100 * means[int(DRAWS * .975)]


def compare(paths):
    runs = [load(p) for p in paths]
    keys = [k for k in runs[0] if all(k in r for r in runs)]
    print(f'{len(keys)} questions from {len({k[0] for k in keys})} repositories')
    for measure in ('first', 'top 5', 'top 10', 'share in top 10'):
        line = f'{measure:16}'
        for r in runs:
            by = {}
            for k in keys:
                by.setdefault(k[0], []).append(float(r[k][measure]))
            line += ' {:5.1f}% ({:.0f} to {:.0f})'.format(*interval(by))
        if len(runs) == 2:
            by = {}
            for k in keys:
                by.setdefault(k[0], []).append(float(runs[1][k][measure]) - float(runs[0][k][measure]))
            mean, low, high = interval(by)
            worse = [repo for repo, v in by.items() if sum(v) < 0]
            verdict = 'better' if low > 0 else 'worse' if high < 0 else 'no difference shown'
            line += f'  change {mean:+.1f} ({low:+.1f} to {high:+.1f}): {verdict}' + (f'; worse on {", ".join(worse)}' if worse else '')
        print(line)


def join(out, repos):
    """Write OUT/<setting>.json from the files of every repository."""
    settings = {}
    for repo in repos:
        stem = os.path.join(out, 'by-repo', repo)
        for path in [stem + '.json'] + sorted(glob.glob(glob.escape(stem) + '-*=*.json')):
            name = path[len(stem) + 1:-5] if path != stem + '.json' else 'default'
            with open(path) as f:
                settings.setdefault(name, []).extend(json.load(f))
    paths = []
    for name, rows in settings.items():
        paths.append(os.path.join(out, name + '.json'))
        with open(paths[-1], 'w') as f:
            json.dump(rows, f, indent=1)
    return paths


if sys.argv[1] == '--join':
    first, *others = join(sys.argv[2], sys.argv[3:])
    compare([first])
    for other in others:
        print('\n' + os.path.basename(other)[:-5], 'against the default')
        compare([first, other])
else:
    compare(sys.argv[1:3])
