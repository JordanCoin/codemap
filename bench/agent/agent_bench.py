#!/usr/bin/env python3
"""Agent benchmark: the same tasks, the same agent, with and without codemap.

  agent_bench.py plan                      # what a run would launch; costs nothing
  agent_bench.py run --reps 1              # run it (spends model usage)
  agent_bench.py report runs/<name>        # score again from the saved transcripts

See README.md in this directory for the method and its limits.
"""
import argparse
import concurrent.futures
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
    if (run_dir / "score.json").exists():
        return json.loads((run_dir / "score.json").read_text())
    if run_dir.exists():
        shutil.rmtree(run_dir)
    run_dir.mkdir(parents=True)
    work = run_dir / "work" / task["repo"]
    env = arm_env(arm, run_dir, args.codemap)
    make_workspace(repos[task["repo"]], sources[task["repo"]], arm, work, args.codemap, env)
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
            "seconds": round(time.time() - started, 1), "timed_out": timed_out}
    (run_dir / "meta.json").write_text(json.dumps(meta, indent=1))
    score = score_run(run_dir, task, work)
    if not args.keep_work:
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
         "agent_seconds": ((result or {}).get("duration_ms") or 0) / 1000,
         "denials": len((result or {}).get("permission_denials") or []),
         "cost_usd": (result or {}).get("total_cost_usd") or 0.0}
    totals = {"input": 0, "cache_write": 0, "cache_read": 0, "output": 0}
    for u in ((result or {}).get("modelUsage") or {}).values():
        totals["input"] += u.get("inputTokens") or 0
        totals["cache_write"] += u.get("cacheCreationInputTokens") or 0
        totals["cache_read"] += u.get("cacheReadInputTokens") or 0
        totals["output"] += u.get("outputTokens") or 0
    m.update(totals)
    m["context_tokens"] = totals["input"] + totals["cache_write"] + totals["cache_read"]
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
    return f"{n / 1000:.0f}k" if n >= 1000 else f"{n:.0f}"


def build_report(scores, header):
    valid = [s for s in scores if not s["invalid"]]
    by = {}
    for s in valid:
        by.setdefault(s["task"], {}).setdefault(s["arm"], []).append(s)
    paired = {t: a for t, a in by.items() if all(a.get(x) for x in ARMS)}
    L = [f"# Agent benchmark: {header['name']}", "",
         f"- Model: {header['model']}. Claude Code: {header['claude']}. codemap: {header['codemap']}.",
         f"- Runs: {len(scores)}, invalid: {len(scores) - len(valid)}. Tasks compared: {len(paired)}. "
         f"Cost: ${sum(s['cost_usd'] for s in scores):.2f} at list price.", ""]
    if paired:
        groups = list(paired.values())
        L += ["## Overall", "", "| Metric | With codemap | 95% interval |", "|---|---|---|"]
        for metric, label in METRICS:
            lo, hi = interval(groups, metric)
            L.append(f"| {label} | {change(ratio(groups, metric))} | {change(lo)} to {change(hi)} |")
        ok = {a: (sum(s["correct"] for g in groups for s in g[a]), sum(len(g[a]) for g in groups)) for a in ARMS}
        L += ["", "Correct: " + ", ".join(f"{a} {n}/{d}" for a, (n, d) in ok.items()) + ".", ""]
        L += ["## By kind", "", "| Kind | Tasks | Context tokens | Cost | Correct (baseline, codemap) |", "|---|---|---|---|---|"]
        kinds = {}
        for t, g in paired.items():
            kinds.setdefault(g["baseline"][0]["kind"], []).append(g)
        for kind, gs in kinds.items():
            c = [f"{sum(s['correct'] for g in gs for s in g[a])}/{sum(len(g[a]) for g in gs)}" for a in ARMS]
            L.append(f"| {kind} | {len(gs)} | {change(ratio(gs, 'context_tokens'))} | {change(ratio(gs, 'cost_usd'))} | {', '.join(c)} |")
        L += ["", "## By task", "", "Medians. Start is the context of the first request: what the arm costs before any work.", "",
              "| Task | Arm | Correct | Context | Start | Peak | Cost | Tool calls | codemap calls | Denied |",
              "|---|---|---|---|---|---|---|---|---|---|"]
        for t, g in paired.items():
            for a in ARMS:
                med = lambda key: statistics.median(s[key] for s in g[a])
                L.append(f"| {t} | {a} | {sum(s['correct'] for s in g[a])}/{len(g[a])} | {k(med('context_tokens'))} | "
                         f"{k(med('first_context'))} | {k(med('peak_context'))} | ${med('cost_usd'):.3f} | "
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
    return "\n".join(L) + "\n"


def write_report(out, header, tasks):
    by_id = {t["id"]: t for t in tasks}
    scores = [score_run(p.parent, by_id[json.loads(p.read_text())["task"]])
              for p in sorted(out.glob("*/meta.json")) if json.loads(p.read_text())["task"] in by_id]
    header = {**header, "claude": next((s["claude"] for s in scores if s.get("claude")), "unknown")}
    text = build_report(scores, header)
    (out / "report.md").write_text(text)
    (out / "report.json").write_text(json.dumps({"schema": "codemap.agent-bench/v1", **header, "runs": scores}, indent=1))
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
    if args.cmd == "plan":
        for t, a, r in jobs:
            print(f"{t['id']} {a} {r}")
        print(f"{len(jobs)} runs, at most ${min(len(jobs) * args.max_run_usd, args.max_total_usd + args.jobs * args.max_run_usd):.0f}")
        return

    preflight(args)
    version = sh([args.codemap, "--version"]).stdout.strip()
    out = HERE / "runs" / (args.name or time.strftime("%Y%m%d-%H%M%S"))
    out.mkdir(parents=True, exist_ok=True)
    header = {"name": out.name, "model": args.model, "effort": args.effort, "codemap": version, "reps": args.reps}
    if (out / "header.json").exists():
        old = json.loads((out / "header.json").read_text())
        if any(old[key] != header[key] for key in ("model", "effort", "codemap")):
            sys.exit(f"{out} was run with another model, effort or codemap; use a new --name")
    (out / "header.json").write_text(json.dumps(header, indent=1))
    sources = {}
    for name in {t["repo"] for t in tasks}:
        r = repos[name]
        sources[name] = FIXTURES / r["fixture"] if "fixture" in r else fetch_repo(name, r, args.cache)

    spent, failures = 0.0, 0
    with concurrent.futures.ThreadPoolExecutor(args.jobs) as pool:
        pending, queue = set(), list(jobs)
        while queue or pending:
            while queue and len(pending) < args.jobs and spent < args.max_total_usd and failures < 2:
                pending.add(pool.submit(run_one, queue.pop(0), args, sources, repos, out))
            if not pending:
                break
            done, pending = concurrent.futures.wait(pending, return_when=concurrent.futures.FIRST_COMPLETED)
            for f in done:
                s = f.result()
                spent += s["cost_usd"]
                failures += s["invalid"] is not None
                print(f"{s['task']} {s['arm']} {s['rep']}: {'correct' if s['correct'] else 'WRONG'}, "
                      f"{k(s['context_tokens'])} context, {s['tool_calls']} calls, ${s['cost_usd']:.3f}, {s['seconds']:.0f}s"
                      + (f", INVALID: {s['invalid']}" if s["invalid"] else "") + f"  [${spent:.2f} so far]", flush=True)
    if queue:
        print(f"Stopped early, {len(queue)} runs not launched: "
              + ("two runs were invalid" if failures >= 2 else "the total budget is spent"), file=sys.stderr)
    print(write_report(out, header, tasks))


if __name__ == "__main__":
    main()
