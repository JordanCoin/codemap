#!/usr/bin/env python3
"""Time codemap builds on real repositories, cold and warm, with and without hooks.

  run.py --bin main=/path/codemap --bin pr=/path/codemap --repos DIR --out DIR [--only slug ...]

Each repository in --repos must be a disposable clone: `codemap setup` writes to
it, and it is reset with `git reset --hard && git clean -fdq` between cases.
Every build gets its own HOME, so no build reads another's state or daemon.
"cold" also drops the kernel page cache when run as root.
Rows go to OUT/rows.jsonl, and every command's output to OUT/<slug>/<build>/.
"""
import argparse, json, os, re, shutil, subprocess, sys, tempfile, time
from pathlib import Path

LIMIT = 120   # seconds before a command is killed and recorded as such
READY = 90    # seconds to wait for a daemon's first graph
SETTLED = 3   # seconds a published "stale" graph may stay so: the first graph is built before state is published
NOTICE = re.compile(r"not ready|timed out|timeout|No hub|Coverage:|No ⭐|unavailable|limited to|top-level entries only|^Error|panic")


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), "-c", "user.name=bench", "-c", "user.email=bench@localhost", *args],
                          capture_output=True, text=True, check=True).stdout


def drop_caches():
    try:
        os.sync()
        Path("/proc/sys/vm/drop_caches").write_text("3")
    except OSError:
        pass


SHORT = {"tree-cold", "tree-hot", "importers-hot", "start-cold", "start-second", "start-warm", "subagent-first", "branch-start-cold"}


class Build:
    short, skip = False, ()

    def __init__(self, name, binary, repo, out, rows):
        self.name, self.binary, self.repo, self.rows = name, binary, repo, rows
        self.out = out / repo.name / name
        self.out.mkdir(parents=True, exist_ok=True)
        self.home = None

    def fresh(self):
        self.close()
        self.home = tempfile.mkdtemp(prefix="cm-speed-")

    def close(self):
        if self.home:
            for _ in range(2):
                subprocess.run([self.binary, "watch", "stop"], cwd=self.repo, env=self.env(), capture_output=True)
            shutil.rmtree(self.home, ignore_errors=True)
            self.home = None

    def env(self, **extra):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("CLAUDE", "CODEX", "CODEMAP", "XDG"))}
        return {**env, "HOME": self.home, **extra}

    def run(self, case, *args, stdin=None, cold=False, binary=None, **extra):
        if case in self.skip or self.short and case not in SHORT:
            return ""
        if cold:
            drop_caches()
        path = self.out / f"{case}.txt"
        with open(path, "wb") as out, open(self.out / f"{case}.err", "wb") as err:
            start = time.monotonic()
            proc = subprocess.Popen([binary or self.binary, *args], cwd=self.repo, env=self.env(**extra),
                                    stdin=subprocess.PIPE if stdin else subprocess.DEVNULL, stdout=out, stderr=err)
            if stdin:
                proc.stdin.write(json.dumps(stdin).encode())
                proc.stdin.close()
            try:
                code = proc.wait(LIMIT)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                code = "killed"
            secs = time.monotonic() - start
        text = path.read_text(errors="replace")
        errors = (self.out / f"{case}.err").read_text(errors="replace")
        hubs = re.search(r"Hubs \((?:top \d+ of )?(\d+)", text)
        self.rows({"repo": self.repo.name, "build": self.name, "case": case, "secs": round(secs, 3), "exit": code,
                   "bytes": len(text.encode()), "hubs": int(hubs[1]) if hubs else None,
                   "notices": [l.strip()[:300] for l in (text + "\n" + errors).splitlines() if NOTICE.search(l) and not re.match(r"[│├└ ]*[│├└]", l) and not l.startswith("{")][:6]})
        return text

    def hook(self, case, name, session="s1", cold=False, binary=None, codex=False, **payload):
        event = {"session_id": session, "cwd": str(self.repo), **payload}
        return self.run(case, "hook", name, stdin=event, cold=cold, binary=binary, **({"CODEX": "1"} if codex else {}))

    def wait_ready(self, case):
        """Wait until the daemon's first graph is finished, skipped or failed."""
        if self.short and case != "graph-ready":
            return
        start, status, since = time.monotonic(), "none", time.monotonic()
        while time.monotonic() - start < READY:
            for state in Path(self.home).glob(".codemap/state/*/state.json"):
                try:
                    status = (json.loads(state.read_text()).get("graph") or {}).get("status") or "none"
                except ValueError:
                    pass
            if status in ("available", "skipped_size", "failed"):
                break
            if status != "stale":
                since = time.monotonic()
            elif time.monotonic() - since > SETTLED:
                break
            time.sleep(0.1)
        self.rows({"repo": self.repo.name, "build": self.name, "case": case, "secs": round(time.monotonic() - start, 3), "status": status})


def reset(repo, sha, branch):
    git(repo, "checkout", "-q", "-f", branch)
    git(repo, "reset", "-q", "--hard", sha)
    git(repo, "clean", "-fdq")


def feature_branch(repo, hub):
    """A branch with one committed and one uncommitted edit; the first is to a hub when there is one."""
    files = [f for f in git(repo, "ls-files").splitlines()
             if f.endswith((".ts", ".js", ".py", ".rs", ".java", ".kt", ".cs", ".rb", ".php", ".c", ".cpp", ".swift", ".lua", ".ex", ".scala", ".dart", ".go"))
             and (repo / f).is_file() and not (repo / f).is_symlink()]
    first = hub if hub and (repo / hub).is_file() else files[len(files) // 3]
    second = next(f for f in files[len(files) // 2:] + files if f != first)
    git(repo, "checkout", "-q", "-B", "speed-feature")
    for i, name in enumerate((first, second)):
        with open(repo / name, "a") as handle:
            handle.write("\n")
        if i == 0:
            git(repo, "commit", "-qam", "edit", "--no-verify")


def bench(repo, builds, old):
    sha, branch = git(repo, "rev-parse", "HEAD").strip(), git(repo, "rev-parse", "--abbrev-ref", "HEAD").strip()
    hub = None
    for b in builds:                                     # zero config, no hooks
        b.fresh()
        b.run("tree-cold", ".", cold=True)
        text = b.run("tree-hot", ".")
        match = re.search(r"--importers (\S+)", text)
        hub = hub or (match and match[1])
        if hub:
            b.run("importers-hot", "--importers", hub)
    for b in builds:                                     # zero config, hooks
        b.fresh()
        b.hook("start-cold", "session-start", cold=True)
        b.hook("start-second", "session-start", session="s2")
        b.wait_ready("graph-ready")
        b.hook("start-warm", "session-start", session="s3")
        b.hook("subagent-first", "subagent-start", agent_id="a1", agent_type="general-purpose")
        b.hook("subagent-next", "subagent-start", agent_id="a2", agent_type="general-purpose")
        b.hook("codex-warm", "session-start", session="s5", codex=True)
        b.run("tree-daemon", ".")
        if hub:
            b.run("importers-daemon", "--importers", hub)
            b.hook("pre-edit", "pre-edit", tool_name="Edit", tool_input={"file_path": str(repo / hub)})
        b.close()
    for b in builds:                                     # feature branch
        b.fresh()
        feature_branch(repo, hub)
        b.hook("branch-start-cold", "session-start", cold=True)
        b.wait_ready("branch-graph-ready")
        b.hook("branch-start-warm", "session-start", session="s2")
        b.run("branch-diff", "--diff", "--ref", branch)
        b.close()
        reset(repo, sha, branch)
    for b in builds:                                     # after codemap setup
        b.fresh()
        b.run("setup", "setup")
        b.hook("setup-start-cold", "session-start", cold=True)
        b.wait_ready("setup-graph-ready")
        b.hook("setup-start-warm", "session-start", session="s2")
        b.close()
        reset(repo, sha, branch)
    for b in builds:                                     # a daemon left by the older build
        if b is not old:
            b.fresh()
            b.hook("upgrade-old-start", "session-start", binary=old.binary)
            b.wait_ready("upgrade-old-ready")
            b.hook("upgrade-start", "session-start", session="s2")
            b.hook("upgrade-start-next", "session-start", session="s3")
            b.close()


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--bin", action="append", required=True, help="name=path, first is the baseline")
    p.add_argument("--repos", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("--only", nargs="*")
    p.add_argument("--skip", nargs="*", default=[], help="cases to leave out")
    p.add_argument("--short-baseline", action="store_true", help="skip the baseline's least telling cases, which mostly wait for time limits")
    p.add_argument("--skip-baseline", action="store_true", help="use the first build only as the one upgraded from")
    a = p.parse_args()
    a.out.mkdir(parents=True, exist_ok=True)
    Build.skip = set(a.skip)
    bins = [b.split("=", 1) for b in a.bin]
    for repo in sorted(d for d in a.repos.resolve().iterdir() if (d / ".git").is_dir()):
        if a.only and repo.name not in a.only:
            continue
        with open(a.out / "rows.jsonl", "a") as handle:
            def rows(row):
                handle.write(json.dumps(row, ensure_ascii=False) + "\n")
                handle.flush()
            start = time.monotonic()
            builds = [Build(n, os.path.abspath(path), repo, a.out, rows) for n, path in bins]
            builds[0].short = a.short_baseline
            try:
                bench(repo, builds[1:] if a.skip_baseline else builds, builds[0])
            except Exception as e:
                rows({"repo": repo.name, "case": "HARNESS-ERROR", "error": repr(e)})
                print(repo.name, repr(e), file=sys.stderr)
            finally:
                for b in builds:
                    b.close()
            print(repo.name, f"{time.monotonic() - start:.0f}s", flush=True)


if __name__ == "__main__":
    main()
