#!/usr/bin/env python3
"""Does codemap's answer change when something that must not matter does?

    python3 stable.py BINARY SCRATCH REPO...

Runs the tree, --deps, --deps --json, find and --importers on each repository,
then again: with the same state; with new state and in another order; without
language tools such as cargo or node on PATH; eight at once; on a copy
elsewhere; and find from a subfolder. Prints each difference, and exits 1 when
there is one. SCRATCH must exist; copies and state stay in it.
"""
import concurrent.futures as cf
import difflib
import os
import re
import shutil
import subprocess
import sys
import tempfile

BINARY, SCRATCH, REPOS = os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2]), [os.path.abspath(r) for r in sys.argv[3:]]
BARE = os.path.join(SCRATCH, 'barebin')


def run(args, cwd, home, path=None):
    env = {**os.environ, 'HOME': home}
    if path:
        env['PATH'] = path
    p = subprocess.run([BINARY, *args], cwd=cwd, env=env, capture_output=True, text=True, errors='replace',
                       stdin=subprocess.DEVNULL, timeout=120)
    return p.stdout.replace(os.path.realpath(cwd), 'ROOT').replace(cwd, 'ROOT') + f'\n[exit {p.returncode}]'


def state():
    return tempfile.mkdtemp(dir=SCRATCH, prefix='state.')


def check(repo):
    title = subprocess.run(['git', '-C', repo, 'log', '-1', '--format=%s'], capture_output=True, text=True).stdout.strip()
    cmds = {'tree': ['.'], 'deps': ['--deps', '.'], 'find': ['find', title or 'config'], 'json': ['--deps', '--json', '.']}
    home = state()
    base = {k: run(a, repo, home) for k, a in cmds.items()}
    hub = re.search(r'^  ←\s*\d+\s+(\S+\.\w+)', base['tree'], re.M)
    if hub:
        cmds['importers'] = ['--importers', hub[1]]
        base['importers'] = run(cmds['importers'], repo, home)
    changes = []

    def same(label, k, got):
        if got != base[k]:
            lines = [l for l in difflib.unified_diff(base[k].splitlines(), got.splitlines(), lineterm='', n=0)
                     if not l.startswith(('---', '+++', '@@'))]
            changes.append((label, k, lines))

    for k, a in cmds.items():
        same('again, same state', k, run(a, repo, home))
    home = state()
    for k in reversed(list(cmds)):
        same('new state, other order', k, run(cmds[k], repo, home))
    home = state()
    for k, a in cmds.items():
        same('no language tools installed', k, run(a, repo, home, path=BARE))
    home = state()
    with cf.ThreadPoolExecutor(8) as pool:
        for k, f in [(k, pool.submit(run, a, repo, home)) for k, a in list(cmds.items()) * 2]:
            same('eight at once', k, f.result())
    copy = os.path.join(tempfile.mkdtemp(dir=SCRATCH, prefix='copy.'), os.path.basename(repo))
    subprocess.run(['cp', '-r', repo, copy], check=True)
    home = state()
    for k, a in cmds.items():
        same('a copy elsewhere, new file times', k, run(a, copy, home))
    sub = next((d for d in sorted(os.listdir(repo)) if os.path.isdir(os.path.join(repo, d)) and not d.startswith('.')), None)
    if sub:
        same('from a subfolder', 'find', run(cmds['find'], os.path.join(repo, sub), state()))
    return changes


os.makedirs(BARE, exist_ok=True)
for tool in ('git', 'ast-grep', 'sg', 'sh'):
    link = os.path.join(BARE, tool)
    if shutil.which(tool) and not os.path.lexists(link):
        os.symlink(shutil.which(tool), link)
unstable = False
for repo in REPOS:
    found = check(repo)
    unstable = unstable or bool(found)
    print(os.path.basename(repo), f'{len(found)} changes' if found else 'stable', flush=True)
    for label, k, lines in found:
        print(f'   {k}: {label}: {len(lines)} lines')
        for line in lines[:4]:
            print('      ', line[:170])
sys.exit(unstable)
