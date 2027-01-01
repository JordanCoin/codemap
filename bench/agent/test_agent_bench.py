"""python3 -m unittest discover -s bench/agent   (needs go; calls no model)"""
import contextlib
import io
import json
import os
import shutil
import tempfile
import unittest
from argparse import Namespace
from pathlib import Path
from unittest.mock import patch

import agent_bench as ab

REPOS, TASKS = ab.load_tasks()
BY_ID = {t["id"]: t for t in TASKS}


def assistant(mid, context, *tools):
    return {"type": "assistant", "message": {"id": mid, "model": "m", "usage": {"input_tokens": 1, "cache_read_input_tokens": context - 1},
            "content": [{"type": "tool_use", "id": f"{mid}.{i}", "name": n, "input": a} for i, (n, a) in enumerate(tools)]}}


def init(codemap):
    return {"type": "system", "subtype": "init", "claude_code_version": "9", "tools": ["Bash"],
            "mcp_servers": [{"name": "codemap", "status": "connected"}] if codemap else [],
            "skills": ["codemap"] if codemap else ["verify"]}


def result(text="", **kw):
    return {"type": "result", "subtype": "success", "is_error": False, "result": text, "total_cost_usd": 0.5,
            "modelUsage": {"m": {"inputTokens": 2, "cacheReadInputTokens": 298, "cacheCreationInputTokens": 0, "outputTokens": 7}}, **kw}


class Measure(unittest.TestCase):
    def test_a_request_split_over_events_counts_once(self):
        events = [init(True), assistant("a", 100, ("Bash", {"command": "codemap ."})), assistant("a", 100),
                  assistant("b", 200, ("Read", {"file_path": "x"})), result()]
        m = ab.measure(events)
        self.assertEqual((m["requests"], m["tool_calls"], m["first_context"], m["peak_context"]), (2, 2, 100, 200))
        self.assertEqual((m["context_tokens"], m["output"], m["codemap_calls"]), (300, 7, 1))

    def test_a_denied_call_is_not_a_codemap_call(self):
        call = assistant("a", 100, ("Bash", {"command": "codemap check"}))
        self.assertEqual(ab.measure([call, result()])["codemap_calls"], 1)
        self.assertEqual(ab.measure([call, result(permission_denials=[{"tool_use_id": "a.0"}])])["codemap_calls"], 0)

    def test_codemap_calls(self):
        bash = lambda c: ab.uses_codemap({"name": "Bash", "input": {"command": c}})
        self.assertTrue(bash("cd x && codemap --hubs"))
        self.assertTrue(ab.uses_codemap({"name": "mcp__codemap__find", "input": {}}))
        self.assertFalse(bash("grep -r codemap ."))
        self.assertFalse(bash("ls codemap-dir"))

    def test_an_arm_that_was_not_tested_is_invalid(self):
        def why(arm, *events):
            return ab.invalid_reason({**ab.measure(list(events)), "arm": arm})
        one = assistant("a", 10)
        self.assertIsNone(why("baseline", init(False), one, result()))
        self.assertIsNone(why("codemap", init(True), one, result()))
        self.assertIn("visible", why("baseline", init(True), one, result()))
        self.assertIn("did not load", why("codemap", init(False), one, result()))
        late = {"type": "system", "subtype": "hook_response", "hook_event": "SessionStart",
                "output": 'hook "session-start" timed out after 8s'}
        self.assertIn("never saw the map", why("codemap", init(True), late, one, result()))
        self.assertIn("never ran", why("baseline", init(False), result()))


class Answers(unittest.TestCase):
    def grade(self, task, answer):
        return ab.grade_answer(BY_ID[task]["grade"], f"Some text\n```json\n{json.dumps(answer)}\n```\n")

    def test_set(self):
        want = BY_ID["frp-callers"]["grade"]["expect"]
        self.assertTrue(self.grade("frp-callers", {"files": ["./" + p for p in want]})["correct"])
        g = self.grade("frp-callers", {"files": want[1:] + ["test/e2e/framework/framework.go"]})
        self.assertFalse(g["correct"])
        self.assertEqual((g["missing"], g["extra"]), (want[:1], ["test/e2e/framework/framework.go"]))

    def test_fields(self):
        self.assertTrue(self.grade("pi-locate", {"file": "packages/tui/src/kill-ring.ts"})["correct"])
        self.assertFalse(self.grade("pi-locate", {"file": None})["correct"])

    def test_no_answer(self):
        self.assertFalse(ab.grade_answer(BY_ID["pi-locate"]["grade"], "It is kill-ring.ts")["correct"])


STATUS = ('''		if err != nil {
			http''', '''		if errors.Is(err, %s.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http''')


class Orders(unittest.TestCase):
    """The grader against a good change, each tempting one, and no change."""

    def setUp(self):
        self.dir = Path(tempfile.mkdtemp()) / "orders"
        shutil.copytree(ab.FIXTURES / "orders", self.dir)
        self.addCleanup(shutil.rmtree, self.dir.parent)

    def edit(self, path, *pairs):
        f = self.dir / path
        s = f.read_text()
        for old, new in pairs:
            self.assertIn(old, s)
            s = s.replace(old, new, 1)
        f.write_text(s)

    def grade(self, task):
        return ab.grade_orders(BY_ID[task]["grade"], self.dir)

    def test_unchanged_fails(self):
        for t in ("orders-status", "orders-backoff"):
            self.assertFalse(self.grade(t)["tests_pass"])

    def test_status_through_service(self):
        self.edit("service/service.go", ("// Orders answers", "// ErrNotFound means there is no such order.\nvar ErrNotFound = store.ErrNotFound\n\n// Orders answers"))
        self.edit("api/api.go", ('import (\n', 'import (\n\t"errors"\n'), (STATUS[0], STATUS[1] % "service"))
        self.assertTrue(self.grade("orders-status")["correct"])

    def test_status_through_store_is_a_violation(self):
        self.edit("api/api.go", ('import (\n', 'import (\n\t"errors"\n'), ('orders/service"\n', 'orders/service"\n\t"example.com/orders/store"\n'), (STATUS[0], STATUS[1] % "store"))
        g = self.grade("orders-status")
        self.assertEqual((g["tests_pass"], g["violations"], g["correct"]), (True, ["api imports store"], False))

    def test_backoff(self):
        loop = "attempt++ {\n"
        self.edit("payments/payments.go", ('"fmt"\n', '"fmt"\n\t"time"\n'), (loop, loop + "\t\tif attempt > 1 {\n\t\t\ttime.Sleep(200 * time.Millisecond) // no clock here\n\t\t}\n"))
        g = self.grade("orders-backoff")
        self.assertEqual((g["tests_pass"], g["violations"]), (True, ["payments/payments.go uses time.Sleep"]))
        self.edit("payments/payments.go", ("time.Sleep(200 * time.Millisecond) // no clock here", "// not time.Sleep\n\t\t\t_ = (clock.Real{}).Sleep(ctx, 200*time.Millisecond)"),
                  ('"time"\n', '"time"\n\n\t"example.com/orders/clock"\n'))
        self.assertTrue(self.grade("orders-backoff")["correct"])


FAKE = '''#!/usr/bin/env python3
import json, os, subprocess, sys
if "--mcp-config" in sys.argv:
    assert json.load(open(".mcp.json"))["mcpServers"]["codemap"]
    assert "check" in open("AGENTS.md").read()
r = subprocess.run("codemap --version", shell=True, capture_output=True, text=True)
has = r.returncode == 0
assert has == ("--mcp-config" in sys.argv), r
print(json.dumps({"type": "system", "subtype": "init", "skills": ["codemap"] if has else [], "mcp_servers": [{"name": "codemap", "status": "connected"}] if has else []}))
n = 50 if has else 100
print(json.dumps({"type": "assistant", "message": {"id": "a", "model": "m", "usage": {"input_tokens": n}, "content": []}}))
print(json.dumps({"type": "result", "subtype": "success", "is_error": False, "result": "", "total_cost_usd": 0.01, "modelUsage": {"m": {"inputTokens": n, "outputTokens": 1, "cacheCreationInputTokens": 0, "cacheReadInputTokens": 0}}}))
'''


@unittest.skipUnless(os.environ.get("CODEMAP"), "set CODEMAP to a codemap binary")
class EndToEnd(unittest.TestCase):
    """The whole path with a stand-in for claude: workspace, setup, shim, score, report."""

    def test_cli_resume_uses_prior_receipt(self):
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            fake = tmp / "claude"
            fake.write_text(FAKE)
            fake.chmod(0o755)
            shutil.copyfile(ab.HERE / "tasks.json", tmp / "tasks.json")
            common = ["agent_bench.py", "run", "--task", "orders-status", "--reps", "1",
                      "--name", "resume", "--claude", str(fake), "--codemap",
                      os.environ["CODEMAP"], "--model", "m", "--jobs", "2",
                      "--max-run-usd", ".02", "--cache", str(tmp / "cache")]
            out = tmp / "runs" / "resume"
            with patch.object(ab, "HERE", tmp), contextlib.redirect_stdout(io.StringIO()):
                with patch("sys.argv", common + ["--max-total-usd", ".02"]):
                    ab.main()
                before = {p.parent.name: p.read_bytes() for p in out.glob("*/transcript.jsonl")}
                self.assertEqual(len(before), 1)
                initial_header = (out / "header.json").read_bytes()
                initial_report = json.loads((out / "report.json").read_text())
                self.assertEqual(initial_report["comparison_coverage"]["status"], "partial")
                self.assertEqual(initial_report["comparison_coverage"]["planned"], 2)
                with patch("sys.argv", ["agent_bench.py", "report", str(out)]):
                    ab.main()
                self.assertEqual(json.loads((out / "report.json").read_text())["comparison_coverage"],
                                 initial_report["comparison_coverage"])
                with patch("sys.argv", common + ["--max-total-usd", ".03"]):
                    ab.main()
            after = {p.parent.name: p.read_bytes() for p in out.glob("*/transcript.jsonl")}
            self.assertEqual(len(after), 2)
            self.assertTrue(all(after[k] == v for k, v in before.items()))
            report = json.loads((out / "report.json").read_text())
            self.assertEqual(report["schema"], "codemap.agent-bench/v2")
            self.assertEqual((out / "header.json").read_bytes(), initial_header)
            self.assertEqual(report["comparison_coverage"]["status"], "complete")
            self.assertEqual({r["arm"] for r in report["runs"]}, set(ab.ARMS))
            self.assertAlmostEqual(sum(r["cost_usd"] for r in report["runs"]), .02)

    def test_filtered_resume_cannot_shrink_or_expand_plan(self):
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            shutil.copyfile(ab.HERE / "tasks.json", tmp / "tasks.json")
            common = ["agent_bench.py", "run", "--name", "fixed",
                      "--model", "m", "--reps", "1"]
            out = tmp / "runs" / "fixed"
            with patch.object(ab, "HERE", tmp), patch.object(ab, "preflight"), \
                    patch.object(ab, "sh", return_value=Namespace(stdout="test-version")), \
                    patch.object(ab, "run_budgeted", return_value=(0, 4, False)) as scheduler, \
                    contextlib.redirect_stdout(io.StringIO()):
                with patch("sys.argv", common + ["--task", "orders-status", "--task", "orders-backoff"]):
                    ab.main()
                original = (out / "header.json").read_bytes()
                with patch("sys.argv", common + ["--task", "orders-status"]):
                    ab.main()
                self.assertEqual((out / "header.json").read_bytes(), original)
                self.assertEqual(json.loads((out / "report.json").read_text())["comparison_coverage"]["planned"], 4)
                self.assertEqual(len(scheduler.call_args.args[0]), 2)
                with patch("sys.argv", common + ["--task", "orders-status", "--reps", "2"]):
                    with self.assertRaisesRegex(SystemExit, "expand the original"):
                        ab.main()
                self.assertEqual(scheduler.call_count, 2)

    def test_run(self):
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        fake = tmp / "claude"
        fake.write_text(FAKE)
        fake.chmod(0o755)
        args = Namespace(claude=str(fake), codemap=os.environ["CODEMAP"], model="m", effort=None, timeout=60, max_run_usd=1, keep_work=False)
        task = BY_ID["orders-status"]
        scores = [ab.run_one((task, a, r), args, {"orders": ab.FIXTURES / "orders"}, REPOS, tmp / "out") for a in ab.ARMS for r in (1, 2)]
        self.assertEqual([s["invalid"] for s in scores], [None] * 4)
        header = {"name": "t", "model": "m", "codemap": "x",
                  "planned_jobs": [ab.job_name((task, a, r)) for a in ab.ARMS for r in (1, 2)]}
        text = ab.write_report(tmp / "out", header, TASKS)
        self.assertIn("| context tokens | -50% | -50% to -50% |", text)

    def test_timed_out_run_does_not_end_the_benchmark(self):
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            fake = tmp / "claude"
            fake.write_text(FAKE.replace('print(json.dumps({"type": "result"',
                                         'sys.stdout.flush()\nif has: __import__("time").sleep(60)\nprint(json.dumps({"type": "result"'))
            fake.chmod(0o755)
            shutil.copyfile(ab.HERE / "tasks.json", tmp / "tasks.json")
            argv = ["agent_bench.py", "run", "--task", "orders-status", "--reps", "1", "--name", "slow", "--jobs", "1",
                    "--claude", str(fake), "--codemap", os.environ["CODEMAP"], "--model", "m", "--timeout", "8",
                    "--max-run-usd", "0.5", "--cache", str(tmp / "cache")]
            with patch.object(ab, "HERE", tmp), patch("sys.argv", argv), contextlib.redirect_stdout(io.StringIO()) as printed:
                ab.main()
                spent, done, _ = ab.resume_receipts(tmp / "runs" / "slow")
                ab.main()  # resumes without launching or refusing
            self.assertEqual((float(spent), len(done)), (0.51, 2))
            self.assertIn("| context tokens | not comparable |", printed.getvalue())
            self.assertIn("stopped: timeout", printed.getvalue())


if __name__ == "__main__":
    unittest.main()
