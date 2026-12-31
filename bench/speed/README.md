# Speed on real repositories

How long codemap takes, and whether it prints anything, on 44 pinned public repositories in 17 languages (136 to 128,643 files). Import accuracy is measured separately, in [the parent benchmark](../README.md).

```bash
bench/speed/fetch.sh /tmp/repos                                  # about 3 GB
python3 bench/speed/run.py --bin main=/path/old --bin new=/path/new --repos /tmp/repos --out /tmp/speed
python3 bench/speed/report.py /tmp/speed/rows.jsonl
```

`ast-grep` must be on PATH. Run one at a time on an idle machine; a full comparison of two builds takes two to three hours; `--short-baseline` and `--skip` leave cases out. `--only owner__name` runs single repositories.

| case | what it is |
|---|---|
| `tree-cold`, `tree-hot` | `codemap .` with no config, no daemon and no saved state, then again |
| `start-cold`, `start-second`, `start-warm` | session-start hook in a repo that never ran `codemap setup`: first ever, right after it, and once the daemon's graph is done |
| `codex-warm`, `subagent-first` | the Codex form of session-start, and the first sub-agent-start |
| `branch-*` | the same on a feature branch with one committed and one uncommitted edit, plus `codemap --diff` |
| `setup-*` | the same after `codemap setup` |
| `upgrade-*` | the first two starts while a daemon of the baseline build is still running |

"Cold" also drops the kernel's page cache, which needs root on Linux. Each build has its own HOME, so none sees another's daemon. Each case runs once per repository, so read differences under about 0.5 s as noise.

The clones must be disposable: `codemap setup` writes into them and they are hard reset between cases.
