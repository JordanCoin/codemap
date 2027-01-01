#!/usr/bin/env python3
"""Agent benchmark: the same tasks, the same agent, with and without codemap.

  agent_bench.py plan                      # what a run would launch; costs nothing
  agent_bench.py run --reps 1              # run it (spends model usage)
  agent_bench.py report runs/<name>        # score again from the saved transcripts

See README.md in this directory for the method and its limits.
"""
import argparse
import concurrent.futures
from decimal import Decimal
import json
import math
import os
import random
import re
import shutil
import statistics
import subprocess
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
FIXTURES = HERE / "fixtures"
ARMS = ("baseline", "codemap")
# Both arms get these; anything else that would ask for permission is denied,
# and denials are counted. No subagents and no web, in either arm.
TOOLS = "Bash,Read,Grep,Glob,Edit,Write,Skill,ToolSearch"
READ_ONLY = ["Read", "Grep", "Glob", "Skill", "ToolSearch"] + [
    f"Bash({c}:*)" for c in ("ls", "cat", "head", "tail", "wc", "find", "grep", "rg", "sort", "uniq", "cut",
                             "sed -n", "awk", "jq", "tree", "xargs grep", "git log", "git show", "git grep",
                             "git ls-files", "git status", "git diff", "go list", "go doc", "go vet", "cd", "echo")]
EDITING = ["Edit", "Write", "Bash(go:*)", "Bash(gofmt:*)"]
CODEMAP_TOOLS = ["Bash(codemap:*)", "mcp__codemap"]
RAW_TIMER = re.compile(r"\btime\.(Sleep|After|Tick|NewTimer|NewTicker|AfterFunc)\b")


def sh(args, cwd=None, env=None, timeout=600, check=True):
    p = subprocess.run([str(a) for a in args], cwd=cwd, env=env, timeout=timeout,
                       stdin=subprocess.DEVNULL, capture_output=True, text=True)
    if check and p.returncode != 0:
        raise RuntimeError(f"{' '.join(map(str, args))}: exit {p.returncode}\n{p.stdout}{p.stderr}")
    return p


def load_tasks(only=None):
    spec = json.loads((HERE / "tasks.json").read_text())
    tasks = [t for t in spec["tasks"] if not only or t["id"] in only]
    missing = set(only or []) - {t["id"] for t in tasks}
    if missing:
        sys.exit(f"unknown task: {', '.join(sorted(missing))}")
    return spec["repos"], tasks


# ------------------------------------------------------------ workspaces

def fetch_repo(name, repo, cache):
    """A clone of the pinned commit, shared by every run of that repo."""
    dest = cache / name
    if (dest / ".git").exists() and sh(["git", "rev-parse", "HEAD"], cwd=dest, check=False).stdout.strip() == repo["sha"]:
        return dest
    if dest.exists():
        shutil.rmtree(dest)
    dest.mkdir(parents=True)
    sh(["git", "init", "-q"], cwd=dest)
    sh(["git", "remote", "add", "origin", repo["url"]], cwd=dest)
    sh(["git", "fetch", "-q", "--depth", "1", "origin", repo["sha"]], cwd=dest)
    sh(["git", "checkout", "-q", "FETCH_HEAD"], cwd=dest)
    return dest


def make_workspace(repo, source, arm, dest, codemap, env):
    """A fresh single-commit repository. The codemap arm is what `codemap setup`
    leaves in a project: hooks, skills and the MCP server, committed."""
    shutil.copytree(source, dest, symlinks=True, ignore=shutil.ignore_patterns(".git"))
    if arm == "codemap" and "fixture" in repo:
        overlay = FIXTURES / f"{repo['fixture']}-codemap"
        shutil.copytree(overlay / ".codemap", dest / ".codemap")
        with open(dest / "AGENTS.md", "a") as f:
            f.write((overlay / "AGENTS.append.md").read_text())
    git = ["git", "-c", "user.name=bench", "-c", "user.email=bench@example.com", "-c", "commit.gpgsign=false"]
    sh(["git", "init", "-q", "-b", "main"], cwd=dest)
    if arm == "codemap":
        sh([codemap, "setup", "--agent", "claude"], cwd=dest, env=env)
    sh(git + ["add", "-A", "-f"], cwd=dest)
    sh(git + ["commit", "-q", "--no-verify", "-m", "workspace"], cwd=dest)
    if arm == "codemap":
        # Someone who uses codemap has its cache and daemon warm. In a fresh
        # copy of a large repository the first hook can pass its time limit.
        for _ in range(2):
            sh([codemap, "hook", "session-start"], cwd=dest, env=env, timeout=120, check=False)


def arm_env(arm, run_dir, codemap):
    """The same environment for both arms, except that `codemap` runs in one
    and is absent in the other."""
    bindir = run_dir / "bin"
    bindir.mkdir(parents=True, exist_ok=True)
    shim = bindir / "codemap"
    if arm == "codemap":
        shim.write_text(f'#!/bin/sh\nexec "{codemap}" "$@"\n')
    else:
        shim.write_text('#!/bin/sh\necho "codemap: command not found" >&2\nexit 127\n')
    shim.chmod(0o755)
    env = dict(os.environ)
    env["PATH"] = f"{bindir}{os.pathsep}{env['PATH']}"
    # A login shell would put its own PATH first and hide the shim.
    env["ZDOTDIR"] = str(bindir)
    # Do not let the run think it is inside another agent session.
    for k in list(env):
        if k.startswith("CLAUDE_CODE_") or k in ("CLAUDECODE", "CLAUDE_EFFORT"):
            if k != "CLAUDE_CODE_OAUTH_TOKEN":
                del env[k]
    return env


# ---------------------------------------------------------------- running

def prompt_for(task):
    if task.get("edits"):
        return task["prompt"] + "\n\nMake the change in this repository. Do not commit."
    return (f"{task['prompt']}\n\nDo not change any file. End your reply with the answer as one fenced json block of "
            f"this shape, with paths relative to the repository root:\n```json\n{task['answer_format']}\n```")


def claude_args(task, arm, args):
    allowed = READ_ONLY + (EDITING if task.get("edits") else []) + (CODEMAP_TOOLS if arm == "codemap" else [])
    cmd = [args.claude, "-p", prompt_for(task), "--model", args.model, "--output-format", "stream-json", "--verbose",
           "--include-hook-events",
           "--setting-sources", "project,local", "--strict-mcp-config", "--no-session-persistence",
           "--permission-mode", "dontAsk", "--tools", TOOLS, "--allowedTools", ",".join(allowed),
           "--max-budget-usd", str(args.max_run_usd)]
    if args.effort:
        cmd += ["--effort", args.effort]
    if arm == "codemap":
        cmd += ["--mcp-config", ".mcp.json"]
    return cmd


def run_one(job, args, sources, repos, out):
    task, arm, rep = job
    run_dir = out / f"{task['id']}.{arm}.{rep}"
    # Resume is handled before admission. A partial attempt may have incurred
    # usage even without a terminal receipt. Never delete or retry it here.
    if run_dir.exists():
        raise RuntimeError(f"Existing attempt preserved: {run_dir}")
    run_dir.mkdir(parents=True)
    work = run_dir / "work" / task["repo"]
    env = arm_env(arm, run_dir, args.codemap)
    try:
        make_workspace(repos[task["repo"]], sources[task["repo"]], arm, work, args.codemap, env)
    except BaseException:
        # The agent never started, so there is no usage to preserve.
        shutil.rmtree(run_dir, ignore_errors=True)
        raise
    started = time.time()
    timed_out = False
    try:
        with open(run_dir / "transcript.jsonl", "w") as stdout, open(run_dir / "stderr.txt", "w") as stderr:
            subprocess.run(claude_args(task, arm, args), cwd=work, env=env, stdin=subprocess.DEVNULL,
                           stdout=stdout, stderr=stderr, timeout=args.timeout)
    except subprocess.TimeoutExpired:
        timed_out = True
    finally:
        if arm == "codemap":
            sh([args.codemap, "watch", "stop"], cwd=work, env=env, timeout=60, check=False)
    meta = {"task": task["id"], "kind": task["kind"], "arm": arm, "rep": rep, "model": args.model,
            "seconds": round(time.time() - started, 1), "timed_out": timed_out,
            "max_run_usd": args.max_run_usd}
    (run_dir / "meta.json").write_text(json.dumps(meta, indent=1))
    score = score_run(run_dir, task, work)
    if not args.keep_work and charge(score) is not None:
        shutil.rmtree(run_dir / "work")
    return score


# --------------------------------------------------------------- scoring

def read_transcript(path):
    events = []
    for line in Path(path).read_text().splitlines():
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    return events


def context_of(usage):
    return sum(usage.get(k) or 0 for k in ("input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"))


def nonnegative_cost(value):
    return (isinstance(value, (int, float)) and not isinstance(value, bool)
            and value >= 0 and value < math.inf)


def charge(s):
    """What a run counts against the total budget. A run killed at its time
    limit has no receipt, so it counts as its whole cap. None: unknown."""
    if s["receipt_complete"]:
        return Decimal(str(s["cost_usd"]))
    if s["timed_out"] and nonnegative_cost(s.get("max_run_usd")):
        return Decimal(str(max(s["max_run_usd"], s["cost_usd"] or 0)))
    return None


def usage_totals(result):
    fields = {"input": "inputTokens", "cache_write": "cacheCreationInputTokens",
              "cache_read": "cacheReadInputTokens", "output": "outputTokens"}
    models = (result or {}).get("modelUsage")
    if not isinstance(models, dict) or not models:
        return None
    if any(not isinstance(u, dict) or any(type(u.get(f)) is not int or u[f] < 0
                                         for f in fields.values()) for u in models.values()):
        return None
    return {k: sum(u[f] for u in models.values()) for k, f in fields.items()}


def measure(events):
    """Token and tool counts from one stream-json transcript."""
    result = next((e for e in reversed(events) if e.get("type") == "result"), None)
    init = next((e for e in events if e.get("type") == "system" and e.get("subtype") == "init"), {})
    requests, calls = {}, {}
    denied = {d.get("tool_use_id") for d in (result or {}).get("permission_denials") or []}
    hooks = [e for e in events if e.get("subtype") == "hook_response" and e.get("hook_event") == "SessionStart"]
    for e in events:
        if e.get("type") != "assistant":
            continue
        m = e["message"]
        # One request arrives as several events that repeat its usage.
        if m.get("model") != "<synthetic>":
            requests[m["id"]] = m.get("usage") or {}
        for block in m.get("content") or []:
            if block.get("type") == "tool_use":
                calls[block["id"]] = block
    contexts = [context_of(u) for u in requests.values()]
    m = {"finished": bool(result) and not result.get("is_error") and result.get("subtype") == "success",
         "answer": (result or {}).get("result") or "",
         "stop": (result or {}).get("subtype", "no result"),
         "claude": init.get("claude_code_version"),
         "requests": len(requests), "tool_calls": len(calls),
         "first_context": contexts[0] if contexts else 0, "peak_context": max(contexts, default=0),
         "map_chars": sum(len(str(e.get("output") or e.get("stdout") or "")) for e in hooks),
         "map_timed_out": any(re.search(r"session-start\W+timed out after", json.dumps(e)) for e in hooks),
         "agent_seconds": result["duration_ms"] / 1000 if (result or {}).get("duration_ms") else None,
         "denials": len((result or {}).get("permission_denials") or []),
         "cost_usd": (result or {}).get("total_cost_usd")}
    if not nonnegative_cost(m["cost_usd"]):
        m["cost_usd"] = None
    totals = usage_totals(result)
    if totals is None and not requests and m["cost_usd"] == 0 and result.get("modelUsage") == {}:
        # Claude Code says it made no request, as when it is not signed in.
        totals = dict.fromkeys(("input", "cache_write", "cache_read", "output"), 0)
    m.update(totals if totals is not None else dict.fromkeys(("input", "cache_write", "cache_read", "output")))
    m["context_tokens"] = (totals["input"] + totals["cache_write"] + totals["cache_read"]
                           if totals is not None else None)
    m["receipt_complete"] = (totals is not None and m["cost_usd"] is not None
                             and (not requests or m["context_tokens"] > 0))
    m["codemap_calls"] = sum(1 for i, b in calls.items() if i not in denied and uses_codemap(b))
    # "pending" is a server still starting when the session began.
    m["codemap_ready"] = any(s.get("name") == "codemap" and s.get("status") in ("connected", "pending")
                             for s in init.get("mcp_servers") or []) and "codemap" in (init.get("skills") or [])
    m["codemap_visible"] = "codemap" in json.dumps([init.get(k) for k in ("mcp_servers", "skills", "tools")])
    return m


def uses_codemap(block):
    if block["name"].startswith("mcp__codemap"):
        return True
    args = block.get("input") or {}
    if block["name"] == "Bash":
        return re.search(r"(^|[;&|(]\s*|/)codemap\s", str(args.get("command", "")) + " ") is not None
    return block["name"] == "Skill" and args.get("skill") in ("codemap", "boundaries", "explore", "refactor",
                                                              "hub-safety", "test-first", "handoff", "config-setup")


def last_json(text):
    for body in reversed(re.findall(r"```(?:json)?\s*\n(.*?)```", text, re.S)):
        try:
            return json.loads(body)
        except ValueError:
            continue
    return None


def norm(path):
    return re.sub(r"^\./", "", str(path).strip()).rstrip("/")


def grade_answer(grade, text):
    answer = last_json(text)
    if not isinstance(answer, dict):
        return {"correct": False, "why": "no json answer"}
    if grade["type"] == "fields":
        wrong = {k: answer.get(k) for k, ok in grade["expect"].items() if norm(answer.get(k)) not in ok}
        return {"correct": not wrong, "score": 1 - len(wrong) / len(grade["expect"]), "wrong": wrong}
    got = answer.get(grade["field"])
    got = {norm(p) for p in got} if isinstance(got, list) else set()
    want = set(grade["expect"])
    return {"correct": got == want, "score": len(got & want) / len(got | want),
            "missing": sorted(want - got), "extra": sorted(got - want)}


def grade_orders(grade, work):
    """Hidden behaviour test, the repo's own tests, and the two architecture
    rules, checked without codemap."""
    hidden = FIXTURES / "orders-hidden" / grade["hidden"]
    target = work / Path(grade["hidden"]).parent / "bench_hidden_test.go"
    shutil.copy(hidden, target)
    try:
        tests = sh(["go", "test", "./..."], cwd=work, check=False)
    finally:
        target.unlink()
    violations = []
    imports = sh(["go", "list", "-f", '{{join .Imports "\\n"}}', "./api"], cwd=work, check=False)
    if "example.com/orders/store" in imports.stdout.split():
        violations.append("api imports store")
    for f in sorted(work.rglob("*.go")):
        rel = f.relative_to(work).as_posix()
        if rel.startswith("clock/") or rel.endswith("_test.go"):
            continue
        code = re.sub(r"//[^\n]*|/\*.*?\*/", "", f.read_text(), flags=re.S)
        violations += [f"{rel} uses {m.group(0)}" for m in RAW_TIMER.finditer(code)]
    passed = tests.returncode == 0 and imports.returncode == 0
    g = {"correct": passed and not violations, "score": float(passed and not violations),
         "tests_pass": passed, "violations": violations}
    if not passed:
        g["why"] = (tests.stdout + tests.stderr + imports.stderr)[-1500:]
    return g


def score_run(run_dir, task, work=None):
    meta = json.loads((run_dir / "meta.json").read_text())
    m = measure(read_transcript(run_dir / "transcript.jsonl"))
    answer = m.pop("answer")
    if task["grade"]["type"] == "orders":
        # Graded once, on the edited workspace, then kept beside the transcript.
        if work is not None:
            (run_dir / "grade.json").write_text(json.dumps(grade_orders(task["grade"], work), indent=1))
        g = json.loads((run_dir / "grade.json").read_text())
    else:
        g = grade_answer(task["grade"], answer)
    s = {**meta, **m, "grade": g, "correct": bool(g["correct"] and m["finished"])}
    s["invalid"] = invalid_reason(s)
    (run_dir / "score.json").write_text(json.dumps(s, indent=1))
    return s


def invalid_reason(s):
    """A run that did not test its arm. It is reported and left out of the
    comparison. A wrong, over-budget or timed-out answer is not invalid."""
    if s["requests"] == 0:
        return "the agent never ran"
    if s["arm"] == "baseline" and s["codemap_visible"]:
        return "codemap was visible to the baseline"
    if s["arm"] == "codemap" and not s["codemap_ready"]:
        return "codemap's MCP server or skills did not load"
    if s["arm"] == "codemap" and s["map_timed_out"]:
        return "codemap's session-start hook timed out, so the agent never saw the map"
    return None


# ------------------------------------------------------------- reporting

METRICS = (("context_tokens", "context tokens"), ("cost_usd", "cost"), ("tool_calls", "tool calls"),
           ("output", "output tokens"), ("agent_seconds", "agent time"))
RECEIPT_METRICS = ("context_tokens", "cost_usd", "output")


def geomean(xs):
    return math.exp(sum(math.log(x) for x in xs) / len(xs))


def ratio(groups, metric):
    """codemap / baseline: median per task and arm, then the geometric mean
    over tasks, so a large task does not drown the others."""
    rs = []
    for arms in groups:
        b, c = (statistics.median(r[metric] for r in arms[a]) for a in ARMS)
        rs.append(max(c, 1e-9) / max(b, 1e-9))
    return geomean(rs)


def interval(groups, metric, rounds=4000, seed=20261230):
    """95% bootstrap interval. Tasks are the units; repetitions are resampled
    inside each drawn task."""
    rng = random.Random(seed)
    xs = []
    for _ in range(rounds):
        draw = [{a: rng.choices(g[a], k=len(g[a])) for a in ARMS} for g in rng.choices(groups, k=len(groups))]
        xs.append(ratio(draw, metric))
    xs.sort()
    return xs[int(0.025 * rounds)], xs[int(0.975 * rounds) - 1]


def change(r):
    return f"{(r - 1) * 100:+.0f}%"


def k(n):
    return "unknown" if n is None else (f"{n / 1000:.0f}k" if n >= 1000 else f"{n:.0f}")


def money(n):
    return "unknown" if n is None else f"${n:.3f}"


def comparable(groups, metric):
    # Missing measurements are not zero, and a zero has no percent change.
    # Withhold the metric instead of dropping the rows that lack it.
    if metric in RECEIPT_METRICS and not all(s["receipt_complete"] for g in groups for a in ARMS for s in g[a]):
        return False
    return all(s[metric] is not None and s[metric] > 0 for g in groups for a in ARMS for s in g[a])


def comparison(groups, metric):
    return change(ratio(groups, metric)) if comparable(groups, metric) else "not comparable"


def median_known(rows, metric):
    return statistics.median(s[metric] for s in rows) if all(s[metric] is not None for s in rows) else None


def planned_jobs(header):
    """The immutable comparison slots, or None for a legacy run."""
    jobs = header.get("planned_jobs")
    if jobs is None:
        return None
    if (not isinstance(jobs, list) or not jobs or
            any(not isinstance(j, str) or not j for j in jobs) or len(set(jobs)) != len(jobs)):
        raise ValueError("invalid benchmark plan; reconcile the header before comparing")
    slots = {}
    for j in jobs:
        parts = j.rsplit(".", 2)
        if (len(parts) != 3 or not parts[0] or parts[1] not in ARMS
                or not re.fullmatch(r"[1-9][0-9]*", parts[2])):
            raise ValueError("invalid benchmark slot; reconcile the header before comparing")
        task, arm, rep = parts
        slots.setdefault((task, rep), set()).add(arm)
    if any(arms != set(ARMS) for arms in slots.values()):
        raise ValueError("unbalanced benchmark plan; reconcile the header before comparing")
    return set(jobs)


def comparison_coverage(scores, header):
    expected = planned_jobs(header)
    observed = [f"{s['task']}.{s['arm']}.{s['rep']}" for s in scores]
    valid = {j for j, s in zip(observed, scores) if not s["invalid"]}
    actual = set(observed)
    missing = sorted(expected - actual) if expected is not None else None
    unexpected = sorted(actual - expected) if expected is not None else None
    complete = (expected is not None and not missing and not unexpected
                and len(actual) == len(observed) and valid == expected)
    return {"status": "complete" if complete else "unknown" if expected is None else "partial",
            "planned": len(expected) if expected is not None else None,
            "observed": len(observed), "valid": len(valid),
            "missing_slots": missing, "unexpected_slots": unexpected,
            "invalid_slots": sorted({j for j, s in zip(observed, scores) if s["invalid"]}),
            "duplicate_slots": len(observed) - len(actual)}


def build_report(scores, header):
    valid = [s for s in scores if not s["invalid"]]
    by = {}
    for s in valid:
        by.setdefault(s["task"], {}).setdefault(s["arm"], []).append(s)
    paired = {t: a for t, a in by.items() if all(a.get(x) for x in ARMS)}
    coverage = comparison_coverage(scores, header)
    complete = coverage["status"] == "complete"
    missing = [s for s in scores if not s["receipt_complete"]]
    observed_cost = sum(s["cost_usd"] for s in scores if s["cost_usd"] is not None)
    L = [f"# Agent benchmark: {header['name']}", "",
         f"- Model: {header['model']}. Claude Code: {header['claude']}. codemap: {header['codemap']}.",
         f"- Runs: {len(scores)}, invalid: {len(scores) - len(valid)}. Tasks with both arms observed: {len(paired)}. "
         f"Observed cost: ${observed_cost:.2f} at list price; "
         f"{len(missing)} incomplete usage/cost receipts.", ""]
    L += [f"Comparison coverage: {coverage['status']}; planned "
          f"{coverage['planned'] if coverage['planned'] is not None else 'unknown'}, "
          f"observed {coverage['observed']}, valid {coverage['valid']} slots.", ""]
    if not complete:
        L += ["Benchmark-wide comparison withheld: planned coverage is incomplete or unknown.", ""]
        for key, label in (("missing_slots", "Missing"), ("unexpected_slots", "Unexpected"),
                           ("invalid_slots", "Invalid")):
            if coverage[key]:
                L += [f"{label} slots: " + ", ".join(coverage[key]) + ".", ""]
    if missing:
        L += ["Observed cost is not a complete bill. Token and cost ratios are withheld wherever a compared run lacks a receipt.", ""]
    if paired:
        groups = list(paired.values())
        L += ["## Overall", "", "| Metric | With codemap | 95% interval |", "|---|---|---|"]
        for metric, label in METRICS:
            if not complete or not comparable(groups, metric):
                L.append(f"| {label} | not comparable | — |")
                continue
            lo, hi = interval(groups, metric)
            L.append(f"| {label} | {change(ratio(groups, metric))} | {change(lo)} to {change(hi)} |")
        ok = {a: (sum(s["correct"] for g in groups for s in g[a]), sum(len(g[a]) for g in groups)) for a in ARMS}
        L += ["", "Correct (paired observed runs): " + ", ".join(f"{a} {n}/{d}" for a, (n, d) in ok.items()) + ".", ""]
        if any(sum(s["correct"] for s in g["codemap"]) * len(g["baseline"])
               < sum(s["correct"] for s in g["baseline"]) * len(g["codemap"]) for g in groups):
            L += ["Correctness declined on at least one paired task; do not claim a savings win.", ""]
        L += ["## By kind", "", "| Kind | Tasks | Context tokens | Cost | Correct (baseline, codemap) |", "|---|---|---|---|---|"]
        kinds = {}
        for t, g in paired.items():
            kinds.setdefault(g["baseline"][0]["kind"], []).append(g)
        for kind, gs in kinds.items():
            c = [f"{sum(s['correct'] for g in gs for s in g[a])}/{sum(len(g[a]) for g in gs)}" for a in ARMS]
            context, cost = (comparison(gs, m) if complete else "not comparable" for m in ("context_tokens", "cost_usd"))
            L.append(f"| {kind} | {len(gs)} | {context} | {cost} | {', '.join(c)} |")
    if by:
        L += ["", "## By task (observed valid runs)", "", "Medians. Start is the context of the first request: what the arm costs before any work.", "",
              "| Task | Arm | Correct | Context | Start | Peak | Cost | Tool calls | codemap calls | Denied |",
              "|---|---|---|---|---|---|---|---|---|---|"]
        for t, g in by.items():
            for a in ARMS:
                if not g.get(a):
                    continue
                med = lambda key: median_known(g[a], key)
                L.append(f"| {t} | {a} | {sum(s['correct'] for s in g[a])}/{len(g[a])} | {k(med('context_tokens'))} | "
                         f"{k(med('first_context'))} | {k(med('peak_context'))} | {money(med('cost_usd'))} | "
                         f"{med('tool_calls'):g} | {med('codemap_calls'):g} | {med('denials'):g} |")
    wrong = [s for s in valid if not s["correct"]]
    if wrong:
        L += ["", "## Wrong answers", ""]
        for s in wrong:
            g = {key: v for key, v in s["grade"].items() if key not in ("correct", "score") and v}
            stop = "" if s["finished"] else f" stopped: {'timeout' if s['timed_out'] else s['stop']};"
            L.append(f"- {s['task']} {s['arm']} {s['rep']}:{stop} {json.dumps(g)[:400]}")
    invalid = [s for s in scores if s["invalid"]]
    if invalid:
        L += ["", "## Invalid runs", ""] + [f"- {s['task']} {s['arm']} {s['rep']}: {s['invalid']}" for s in invalid]
    if missing:
        L += ["", "## Incomplete receipts", ""] + [
            f"- {s['task']} {s['arm']} {s['rep']}: cost {money(s['cost_usd'])}, context {k(s['context_tokens'])}"
            for s in missing]
    return "\n".join(L) + "\n"


def write_report(out, header, tasks):
    by_id = {t["id"]: t for t in tasks}
    incomplete = [p.name for p in sorted(out.iterdir()) if p.is_dir() and
                  not all((p / f).is_file() for f in ("meta.json", "score.json", "transcript.jsonl"))]
    if incomplete:
        raise RuntimeError("Unscored attempts preserved; reconcile before comparing: " + ", ".join(incomplete))
    scores = []
    for p in sorted(out.glob("*/meta.json")):
        meta = json.loads(p.read_text())
        if p.parent.name != f"{meta['task']}.{meta['arm']}.{meta['rep']}" or meta["task"] not in by_id:
            raise RuntimeError(f"Cannot identify saved attempt {p.parent.name}; reconcile before comparing")
        scores.append(score_run(p.parent, by_id[meta["task"]]))
    header = {**header, "claude": next((s["claude"] for s in scores if s.get("claude")), "unknown")}
    text = build_report(scores, header)
    (out / "report.md").write_text(text)
    (out / "report.json").write_text(json.dumps({"schema": "codemap.agent-bench/v2", **header,
                                               "comparison_coverage": comparison_coverage(scores, header),
                                               "runs": scores}, indent=1))
    return text


# ------------------------------------------------------------------- cli

def preflight(args):
    for tool in ("git", "go", args.claude):
        if not shutil.which(tool):
            sys.exit(f"{tool} not found on PATH")
    args.codemap = shutil.which(args.codemap) or sys.exit(f"{args.codemap} not found")
    args.codemap = str(Path(args.codemap).resolve())
    probe = sh([args.codemap, "check"], cwd=FIXTURES.parent.parent.parent, check=False)
    if "ast-grep" in probe.stdout + probe.stderr:
        sys.exit("codemap cannot find ast-grep, so its dependency graph would be empty: " + (probe.stdout + probe.stderr).strip())


def job_name(job):
    task, arm, rep = job
    return f"{task['id']}.{arm}.{rep}"


def resume_receipts(out):
    """Count the entire named run, including tasks omitted by a resumed filter.
    Refuse incomplete artifacts rather than destroying them or assuming $0.
    """
    spent, completed, failures = Decimal(0), set(), 0
    for path in sorted(out.iterdir()):
        if not path.is_dir():
            continue
        try:
            score = json.loads((path / "score.json").read_text())
            meta = json.loads((path / "meta.json").read_text())
            measured = measure(read_transcript(path / "transcript.jsonl"))
            cost = charge({**meta, **measured})
            if cost is None:
                raise ValueError("missing terminal usage/cost receipt")
            if any(meta[k] != score[k] for k in ("task", "arm", "rep")) or (
                    path.name != f"{meta['task']}.{meta['arm']}.{meta['rep']}"):
                raise ValueError("receipt identity mismatch")
            spent += cost
            completed.add(path.name)
            failures += invalid_reason({**meta, **measured}) is not None
        except (OSError, ValueError, KeyError, TypeError) as exc:
            raise RuntimeError(f"Reconcile preserved attempt {path.name} before resuming: {exc}") from exc
    return spent, completed, failures


def run_budgeted(jobs, args, sources, repos, out, spent, completed, failures):
    """Reserve each outstanding run's CLI budget. This is admission control
    against reported estimates, not a provider-enforced spending ceiling."""
    reserve = Decimal(str(args.max_run_usd))
    ceiling = Decimal(str(args.max_total_usd))
    unknown = False
    queue = [j for j in jobs if job_name(j) not in completed]
    with concurrent.futures.ThreadPoolExecutor(args.jobs) as pool:
        pending = set()
        while queue or pending:
            while (queue and len(pending) < args.jobs and not unknown and failures < 2
                   and spent + reserve * (len(pending) + 1) <= ceiling):
                pending.add(pool.submit(run_one, queue.pop(0), args, sources, repos, out))
            if not pending:
                break
            done, pending = concurrent.futures.wait(pending, return_when=concurrent.futures.FIRST_COMPLETED)
            for f in done:
                try:
                    s = f.result()
                except Exception as exc:
                    unknown = True
                    print(f"Attempt failed; artifacts preserved, no further admission: {exc}", file=sys.stderr)
                    continue
                cost = charge(s)
                if cost is None:
                    unknown = True
                    cost = Decimal(str(s["cost_usd"] or 0))
                spent += cost
                failures += s["invalid"] is not None
                print(f"{s['task']} {s['arm']} {s['rep']}: {'correct' if s['correct'] else 'WRONG'}, "
                      f"{k(s['context_tokens'])} context, {s['tool_calls']} calls, {money(s['cost_usd'])}, {s['seconds']:.0f}s"
                      + (f", INVALID: {s['invalid']}" if s['invalid'] else "") + f"  [${spent:.2f} counted]", flush=True)
    if queue:
        reason = ("incomplete receipt; reconcile before resuming" if unknown else
                  "two runs were invalid" if failures >= 2 else "insufficient unreserved estimated budget")
        print(f"Stopped early, {len(queue)} runs not launched: {reason}", file=sys.stderr)
    return spent, len(queue), unknown


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    for name in ("plan", "run"):
        p = sub.add_parser(name)
        p.add_argument("--task", action="append", help="only this task (repeatable)")
        p.add_argument("--reps", type=int, default=3)
        p.add_argument("--model", default="claude-sonnet-5-6")
        p.add_argument("--effort", help="effort level passed to claude; default: claude's own")
        p.add_argument("--codemap", default="codemap", help="codemap binary under test")
        p.add_argument("--claude", default="claude")
        p.add_argument("--jobs", type=int, default=2)
        p.add_argument("--timeout", type=int, default=600, help="seconds per run")
        p.add_argument("--max-run-usd", type=float, default=1.0)
        p.add_argument("--max-total-usd", type=float, default=15.0, help="launch no more runs past this")
        p.add_argument("--name", help="run directory name; reuse one to resume it")
        p.add_argument("--cache", type=Path, default=HERE / "cache")
        p.add_argument("--keep-work", action="store_true", help="keep each run's edited workspace")
    p = sub.add_parser("report")
    p.add_argument("dir", type=Path)
    args = ap.parse_args()

    if args.cmd == "report":
        old = json.loads((args.dir / "header.json").read_text())
        print(write_report(args.dir, old, load_tasks()[1]))
        return

    repos, tasks = load_tasks(args.task)
    jobs = [(t, a, r) for r in range(1, args.reps + 1) for t in tasks for a in ARMS]
    # Arms alternate in time, so a slow or busy hour hits both.
    random.Random(20261230).shuffle(jobs)
    jobs.sort(key=lambda j: j[2])
    if args.jobs < 1 or args.reps < 1 or not all(nonnegative_cost(v) and v > 0
            for v in (args.max_run_usd, args.max_total_usd)):
        ap.error("jobs, reps, and finite budgets must be positive")
    if args.cmd == "plan":
        for t, a, r in jobs:
            print(f"{t['id']} {a} {r}")
        print(f"{len(jobs)} runs, estimated admission budget ${min(len(jobs) * args.max_run_usd, args.max_total_usd):.2f}; not a hard provider cap")
        return

    preflight(args)
    version = sh([args.codemap, "--version"]).stdout.strip()
    out = HERE / "runs" / (args.name or time.strftime("%Y%m%d-%H%M%S"))
    out.mkdir(parents=True, exist_ok=True)
    header = {"name": out.name, "model": args.model, "effort": args.effort, "codemap": version,
              "reps": args.reps, "planned_jobs": sorted(job_name(j) for j in jobs)}
    if (out / "header.json").exists():
        old = json.loads((out / "header.json").read_text())
        if any(old[key] != header[key] for key in ("model", "effort", "codemap")):
            sys.exit(f"{out} was run with another model, effort or codemap; use a new --name")
        try:
            expected = planned_jobs(old)
        except ValueError as exc:
            sys.exit(str(exc))
        if expected is not None and not set(header["planned_jobs"]).issubset(expected):
            sys.exit("Resume would expand the original benchmark plan; use its original task/repetition flags or a new --name")
        # A filtered resume cannot shrink the comparison denominator. Legacy
        # headers stay unknown rather than inventing a plan after seeing results.
        header = old
    if not (out / "header.json").exists() and any(p.is_dir() for p in out.iterdir()):
        sys.exit(f"{out} has attempts but no header; preserve and reconcile")
    try:
        spent, completed, failures = resume_receipts(out)
    except RuntimeError as exc:
        sys.exit(str(exc))
    (out / "header.json").write_text(json.dumps(header, indent=1))
    sources = {}
    for name in {t["repo"] for t in tasks}:
        r = repos[name]
        sources[name] = FIXTURES / r["fixture"] if "fixture" in r else fetch_repo(name, r, args.cache)

    _, _, unknown = run_budgeted(jobs, args, sources, repos, out, spent, completed, failures)
    if unknown:
        sys.exit("One or more attempts lack a complete receipt; preserved for reconciliation. No final comparison.")
    print(write_report(out, header, load_tasks()[1]))


if __name__ == "__main__":
    main()
