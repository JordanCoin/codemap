# Missed files

When a real change forgot a file, would codemap have named it? This replays past changes from public git history. It runs no agent and calls no model.

```bash
python3 bench/missed/pick.py <dir of bare clones> candidates.json      # changes whose follow-up fix says something was missed
python3 bench/missed/sample.py candidates.json                          # the random sample that was read
python3 bench/missed/cases.py candidates.json bench/missed/cases.json   # the real omissions in it, labelled by hand
python3 bench/missed/replay.py bench/missed/cases.json out.json --codemap /tmp/codemap --work /tmp/replay
```

- **Where the cases come from.** 376 public repositories: the held-out set of the [import benchmark](../README.md), and the Go, TypeScript, JavaScript, Python and Rust candidates in `bench/selection/`. `pick.py` states the rule. 1,037 changes match it. 130 of them, at most two per repository, were drawn with a fixed seed and read.
- **What counts.** The fix says the earlier change should have reached a file it did not. 42 of the 130 qualify. They were chosen from commit messages and file lists, and committed as `cases.json`, before codemap ran on any of them.
- **What is compared.** `codemap blast-radius` without its display limit, a plain text search ranked by shared rare identifiers, and the files beside the changed ones. All three see only the change, never the fix.
- **Caught** means at least one missed file is in the list. The replay prints its position and the length of the list.

Limits: one reader labelled the cases. A miss that a compiler or CI caught before merge leaves no follow-up commit, so the sample leans towards misses that no import error reveals. Clones follow each default branch, so a later `pick.py` run finds more candidates; `cases.json` pins the ones used.
