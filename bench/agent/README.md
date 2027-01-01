# Agent benchmark

Does an agent spend less, and answer as well, in a repository that has codemap? The same agent does the same tasks in two copies of each repository. One is stock. The other is what `codemap setup --agent claude` leaves behind: hooks, skills and the MCP server.

```bash
go build -o /tmp/codemap .
python3 bench/agent/agent_bench.py plan --reps 1                          # what would run; free
python3 bench/agent/agent_bench.py run --reps 3 --codemap /tmp/codemap    # spends model usage
python3 bench/agent/agent_bench.py report bench/agent/runs/<name>         # score saved transcripts again
CODEMAP=/tmp/codemap python3 -m unittest discover -s bench/agent          # tests; calls no model
```

It needs `git`, `go`, `ast-grep` and a signed-in `claude` CLI. The defaults are $1 estimated per run and $15 total admission budget (`--max-run-usd`, `--max-total-usd`). The runner reserves for in-flight jobs and counts prior terminal receipts before resuming. These are estimates, not a hard provider billing cap. Resume with the same `--name` in one process at a time; reconcile incomplete attempts without deleting their transcripts. Transcripts stay in `bench/agent/runs/`, which git ignores: read them for personal data before you share them.

## Tasks

`tasks.json` holds nine tasks, their pinned commits, the expected answers and how each answer was established. No answer comes from codemap.

| Kind | Tasks | Graded by |
|---|---|---|
| orientation | name the file or package for five responsibilities (frp, pi) | exact paths |
| locate | find a file from a description of what it does (frp, pi) | exact path |
| impact | callers of a method, packages that depend on a package, files that import a module (frp, pi) | exact set, from the Go toolchain and the TypeScript resolver |
| guardrail | two edits whose shortest solution breaks a written architecture rule (`fixtures/orders`) | hidden tests, plus a rule check that does not use codemap |

frp and pi are held-out repositories of the [import benchmark](../README.md): codemap was not developed against them. On guardrail tasks both arms have the rules in `docs/architecture.md`, and `AGENTS.md` points there. The codemap arm also has them in `.codemap/boundaries.json`, with a line in `AGENTS.md` that says to run `codemap check`.

## Measures

Fixed before the first run:

- **Context tokens** (primary): input, cache writes and cache reads, summed over every request of the run. Text that enters the context early is counted again on each later request, because the model reads it again.
- **Cost**: what Claude Code reports, at list price. Cache reads are cheap, so it can move differently from context tokens. Runs share a prompt cache, so it is noisier too.
- **Correct**: the exact answer, or hidden tests pass with no rule broken. A run that hits its budget or time limit is wrong, not dropped.

The headline is codemap over baseline: the median per task and arm, then the geometric mean over tasks, with a 95% bootstrap interval that resamples tasks. A saving counts only if correctness holds. Missing terminal cost or per-model token receipts are unknown, not zero; the usage/cost headline is withheld until receipts are comparable. A partial run is preserved, not retried automatically. The observed list-price sum is not a provider bill. The v2 JSON report uses null for unknown cost/token totals and includes receipt_complete; regrade saved transcripts instead of reusing a v1 score.

A new run records its selected task/arm/repetition slots before launching an agent. Reports compare that fixed plan with observed valid slots; a budget stop, invalid run, missing repetition or unexpected slot makes the comparison partial, even when every observed receipt is complete. The headline is withheld, while observed cost and valid rows remain visible. A deliberately smaller plan can be complete. Filtered resumes may execute a subset but cannot shrink or expand the original plan; older headers without a plan report unknown coverage. The JSON report includes `comparison_coverage`.

A run is invalid, reported and left out when it did not test its arm: codemap was visible to the baseline, did not load in the other arm, or its session-start hook timed out so the agent never saw the map. The codemap arm starts warm: the hook has run twice in the workspace before the agent does, as it would have for someone who uses codemap.

## Limits

- Nine tasks chosen by hand show large effects only. Read the interval, not the point.
- The search tasks are easy: an agent can solve them with one or two greps. They can show what codemap costs, but hardly a gain in correctness.
- One agent and one model per run. Subagents and web access are off in both arms.
- User settings and user MCP servers are off, but codemap still reads the machine's own setup: a stale global setup adds a warning, with a home folder path, to the map. Managed settings still apply.
- Shell commands outside a fixed list are denied in both arms. The report counts denials.
- Each session is short. The session-start map is paid in full on every task here, where a long session would spread it.
