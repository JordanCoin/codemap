"""Offline regression tests: no CLI, network, or provider calls."""
import contextlib
import io
import json
import tempfile
import unittest
from argparse import Namespace
from decimal import Decimal
from pathlib import Path
from unittest.mock import patch

import agent_bench as ab
from test_agent_bench import assistant, init, result

HEADER = {"name": "fake", "model": "fake", "claude": "fake", "codemap": "fake",
          "planned_jobs": ["demo.baseline.1", "demo.codemap.1"]}
TASK = {"id": "demo", "kind": "locate", "grade": {"type": "fields", "expect": {"file": ["x"]}}}


def receipt(cost=.02, tokens=1000, **overrides):
    return result(text='\x60\x60\x60json\n{"file":"x"}\n\x60\x60\x60', total_cost_usd=cost, modelUsage={
        "m": {"inputTokens": tokens, "cacheCreationInputTokens": 0, "cacheReadInputTokens": 0, "outputTokens": 7}},
        **overrides)


def events(arm, terminal):
    return [init(arm == "codemap"), assistant("a", 1000)] + ([terminal] if terminal is not None else [])


def score(arm, terminal, rep=1, correct=True):
    m = ab.measure(events(arm, terminal))
    m.pop("answer")
    return {**m, "task": "demo", "kind": "locate", "arm": arm, "rep": rep, "seconds": 0,
            "timed_out": terminal is None, "correct": correct and m["finished"],
            "grade": {"correct": correct, "score": int(correct)}, "invalid": None}


class Receipts(unittest.TestCase):
    def test_missing_result_never_means_zero(self):
        m = ab.measure(events("codemap", None))
        self.assertIsNone(m["cost_usd"])
        self.assertIsNone(m["context_tokens"])
        self.assertFalse(m["receipt_complete"])
        self.assertFalse(m["finished"])

    def test_success_missing_model_usage_is_unknown(self):
        r = receipt()
        del r["modelUsage"]
        m = ab.measure(events("codemap", r))
        self.assertTrue(m["finished"])
        self.assertEqual(m["cost_usd"], .02)
        self.assertIsNone(m["context_tokens"])
        self.assertFalse(m["receipt_complete"])

    def test_invalid_cost_is_unknown(self):
        for value in (None, False, -1, "0.01", float("nan"), float("inf")):
            with self.subTest(value=value):
                m = ab.measure(events("baseline", receipt(cost=value)))
                self.assertIsNone(m["cost_usd"])
                self.assertFalse(m["receipt_complete"])

    def test_missing_or_bad_token_value_is_unknown(self):
        for value in (None, False, -1, "0", 1.5):
            with self.subTest(value=value):
                r = receipt()
                r["modelUsage"]["m"]["cacheReadInputTokens"] = value
                self.assertIsNone(ab.measure(events("baseline", r))["context_tokens"])
        r = receipt()
        del r["modelUsage"]["m"]["cacheReadInputTokens"]
        self.assertIsNone(ab.measure(events("baseline", r))["context_tokens"])

    def test_explicit_zero_cost_is_real_but_not_ratio(self):
        a, b = score("baseline", receipt(cost=0)), score("codemap", receipt(cost=0))
        self.assertTrue(a["receipt_complete"])
        text = ab.build_report([a,b], HEADER)
        self.assertIn("| cost | not comparable |", text)

    def test_complete_pair_keeps_actual_regression_and_correctness(self):
        a = score("baseline", receipt(cost=.02))
        b = score("codemap", receipt(cost=.03, tokens=1400))
        text = ab.build_report([a,b], HEADER)
        self.assertIn("| context tokens | +40% |", text)
        self.assertIn("| cost | +50% |", text)
        self.assertIn("baseline 1/1, codemap 1/1", text)

    def test_missing_success_does_not_claim_savings(self):
        r = receipt(cost=.03, tokens=1400)
        del r["modelUsage"]
        a, b = score("baseline", receipt()), score("codemap", r)
        text = ab.build_report([a,b], HEADER)
        self.assertIn("| context tokens | not comparable |", text)
        self.assertIn("| cost | not comparable |", text)
        self.assertIn("baseline 1/1, codemap 1/1", text)
        self.assertIn("Observed cost: $0.05", text)
        self.assertIn("1 incomplete", text)
        self.assertNotIn("-100%", text)

    def test_missing_receipt_withholds_only_its_own_kind(self):
        rows = [score("baseline", receipt()), score("codemap", receipt(tokens=1400))]
        rows += [{**score(a, t), "task": "second", "kind": "impact"} for a, t in (("baseline", receipt()), ("codemap", None))]
        header = {**HEADER, "planned_jobs": HEADER["planned_jobs"] + ["second.baseline.1", "second.codemap.1"]}
        text = ab.build_report(rows, header)
        self.assertIn("| context tokens | not comparable |", text)
        self.assertIn("| locate | 1 | +40% | +0% |", text)
        self.assertIn("| impact | 1 | not comparable | not comparable |", text)

    def test_zero_cost_in_one_arm_is_not_a_saving(self):
        text = ab.build_report([score("baseline", receipt()), score("codemap", receipt(cost=0))], HEADER)
        self.assertIn("| cost | not comparable |", text)
        self.assertNotIn("-100%", text)

    def test_not_signed_in_is_zero_usage_and_invalid(self):
        m = ab.measure([init(False), result(is_error=True, total_cost_usd=0, modelUsage={})])
        self.assertTrue(m["receipt_complete"])
        self.assertEqual((m["cost_usd"], m["requests"]), (0, 0))

    def test_correctness_loss_not_a_savings_win(self):
        a = score("baseline", receipt())
        b = score("codemap", receipt(cost=.01, tokens=500), correct=False)
        self.assertIn("do not claim a savings win", ab.build_report([a,b], HEADER))


class Coverage(unittest.TestCase):
    def test_partial_plan_retains_observations_without_headline(self):
        a = score("baseline", receipt(tokens=100))
        b = score("codemap", receipt(tokens=50))
        c = {**score("baseline", receipt(tokens=100)), "task": "second"}
        d = {**score("codemap", receipt(tokens=200)), "task": "second"}
        header = {**HEADER, "planned_jobs": HEADER["planned_jobs"] +
                  ["second.baseline.1", "second.codemap.1"]}
        rows = [a, b, c]
        partial = ab.build_report(rows, header)
        self.assertIn("Comparison coverage: partial; planned 4, observed 3, valid 3", partial)
        self.assertIn("| context tokens | not comparable |", partial)
        self.assertIn("| second | baseline |", partial)
        self.assertIn("Observed cost: $0.06", partial)
        self.assertNotIn("-50%", partial)
        self.assertEqual(ab.comparison_coverage(rows, header)["missing_slots"], ["second.codemap.1"])
        complete = ab.build_report(rows + [d], header)
        self.assertIn("Comparison coverage: complete", complete)
        self.assertIn("| context tokens | +0% |", complete)

    def test_missing_repetition_and_invalid_slot_are_partial(self):
        a, b = score("baseline", receipt()), score("codemap", receipt())
        invalid = {**score("baseline", receipt(), rep=2), "invalid": "fixture invalid"}
        header = {**HEADER, "planned_jobs": HEADER["planned_jobs"] +
                  ["demo.baseline.2", "demo.codemap.2"]}
        coverage = ab.comparison_coverage([a, b, invalid], header)
        self.assertEqual(coverage["status"], "partial")
        self.assertEqual(coverage["missing_slots"], ["demo.codemap.2"])
        self.assertEqual(coverage["invalid_slots"], ["demo.baseline.2"])
        self.assertIn("| context tokens | not comparable |", ab.build_report([a,b,invalid], header))

    def test_legacy_unknown_and_explicit_small_plan(self):
        rows = [score("baseline", receipt()), score("codemap", receipt())]
        legacy = {k: v for k, v in HEADER.items() if k != "planned_jobs"}
        self.assertEqual(ab.comparison_coverage(rows, legacy)["status"], "unknown")
        self.assertIn("| context tokens | not comparable |", ab.build_report(rows, legacy))
        self.assertEqual(ab.comparison_coverage(rows, HEADER)["status"], "complete")
        self.assertIn("| context tokens | +0% |", ab.build_report(rows, HEADER))

    def test_malformed_or_unbalanced_manifest_is_rejected(self):
        for slots in (["demo.baseline.1"], ["demo.baseline.0", "demo.codemap.0"],
                      ["demo.baseline.1", "demo.codemap.1", "demo.baseline.1"]):
            with self.subTest(slots=slots), self.assertRaises(ValueError):
                ab.planned_jobs({**HEADER, "planned_jobs": slots})

    def test_unexpected_and_duplicate_slots_are_partial(self):
        a, b = score("baseline", receipt()), score("codemap", receipt())
        c = score("baseline", receipt(), rep=2)
        coverage = ab.comparison_coverage([a, b, a, c], HEADER)
        self.assertEqual(coverage["status"], "partial")
        self.assertEqual(coverage["unexpected_slots"], ["demo.baseline.2"])
        self.assertEqual(coverage["duplicate_slots"], 1)


class Resume(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.out = Path(self.tmp.name)

    def saved(self, arm="baseline", rep=1, terminal=None, old_cost=None):
        terminal = terminal if terminal is not None else receipt(cost=.8)
        p = self.out / f"demo.{arm}.{rep}"
        p.mkdir()
        meta = {"task": "demo", "kind": "locate", "arm": arm, "rep": rep, "seconds": 0, "timed_out": False}
        (p / "meta.json").write_text(json.dumps(meta))
        (p / "transcript.jsonl").write_text("\n".join(map(json.dumps, events(arm, terminal))))
        s = score(arm, terminal, rep)
        if old_cost is not None:
            s["cost_usd"] = old_cost
        (p / "score.json").write_text(json.dumps(s))
        return p

    def test_cached_prior_cost_before_any_launch(self):
        self.saved(old_cost=0) # raw receipt wins over stale generated score
        spent, done, failures = ab.resume_receipts(self.out)
        self.assertEqual((spent, done, failures), (Decimal(".8"), {"demo.baseline.1"}, 0))
        calls = []
        args = Namespace(jobs=2, max_run_usd=.8, max_total_usd=1)
        with patch.object(ab, "run_one", side_effect=lambda *a: calls.append(a)):
            amount,left,unknown = ab.run_budgeted([(TASK,"codemap",1),(TASK,"baseline",1)], args, {}, {},
                                                  self.out,spent,done,failures)
        self.assertEqual((amount,left,unknown,calls), (Decimal(".8"),1,False,[]))

    def test_partial_attempt_preserved(self):
        p = self.out / "demo.codemap.1"
        p.mkdir()
        f = p / "transcript.jsonl"
        f.write_text("already incurred possibly paid usage")
        with self.assertRaises(RuntimeError):
            ab.resume_receipts(self.out)
        with self.assertRaises(RuntimeError):
            ab.run_one((TASK,"codemap",1), None, {}, {}, self.out)
        self.assertEqual(f.read_text(),"already incurred possibly paid usage")

    def test_unknown_receipt_blocks_resume_even_with_score(self):
        r = receipt()
        del r["total_cost_usd"]
        d = self.saved(terminal=r)
        with self.assertRaises(RuntimeError):
            ab.resume_receipts(self.out)
        self.assertTrue((d/"transcript.jsonl").is_file())

    def test_mismatched_metadata_blocks_resume(self):
        path = self.saved()
        meta = json.loads((path / "meta.json").read_text())
        meta["arm"] = "codemap"
        (path / "meta.json").write_text(json.dumps(meta))
        with self.assertRaisesRegex(RuntimeError, "receipt identity mismatch"):
            ab.resume_receipts(self.out)

    def test_invalid_count_comes_from_transcript_not_stale_score(self):
        path = self.saved()
        st = json.loads((path / "score.json").read_text())
        st["invalid"] = "stale"
        (path / "score.json").write_text(json.dumps(st))
        self.assertEqual(ab.resume_receipts(self.out)[2], 0)

    def test_manual_report_refuses_unscored_attempt(self):
        p = self.out / "demo.codemap.1"
        p.mkdir()
        (p/"transcript.jsonl").write_text("{}")
        with self.assertRaises(RuntimeError):
            ab.write_report(self.out, HEADER, [TASK])

    def test_manual_report_preserves_incomplete_plan(self):
        self.saved()
        text = ab.write_report(self.out, HEADER, [TASK])
        report = json.loads((self.out / "report.json").read_text())
        self.assertEqual(report["comparison_coverage"]["status"], "partial")
        self.assertEqual(report["comparison_coverage"]["missing_slots"], ["demo.codemap.1"])
        self.assertIn("Observed cost: $0.80", text)
        self.assertIn("| demo | baseline |", text)
        self.assertIn("Benchmark-wide comparison withheld", text)

    def test_report_regrades_receipts_and_serializes_unknown(self):
        self.saved(terminal=receipt(cost=.02), old_cost=0)
        r = receipt(cost=.03)
        del r["modelUsage"]
        self.saved("codemap",terminal=r)
        text = ab.write_report(self.out, HEADER, [TASK])
        report = json.loads((self.out/"report.json").read_text())
        self.assertEqual(report["schema"], "codemap.agent-bench/v2")
        self.assertEqual(report["runs"][0]["cost_usd"], .02)
        self.assertIsNone(report["runs"][1]["context_tokens"])
        self.assertIn("baseline 1/1, codemap 1/1", text)
        self.assertIn("| context tokens | not comparable |",text)

    def test_other_prior_task_counts_even_if_not_selected(self):
        p = self.saved()
        for name in ("score.json", "meta.json"):
            f = p/name
            data = json.loads(f.read_text())
            data["task"] = "other"
            f.write_text(json.dumps(data))
        p.rename(self.out/"other.baseline.1")
        spent,done,failures = ab.resume_receipts(self.out)
        args=Namespace(jobs=2,max_run_usd=.5,max_total_usd=1)
        with patch.object(ab,"run_one") as fake:
            _,left,unknown=ab.run_budgeted([(TASK,"baseline",1)],args,{}, {},
                                           self.out,spent,done,failures)
        self.assertEqual((spent,left,unknown,fake.call_count),(Decimal(".8"),1,False,0))

    def test_budget_reserves_pending_job(self):
        calls=[]
        args=Namespace(jobs=2,max_run_usd=.8,max_total_usd=1)
        def fake(job,*_):
            calls.append(ab.job_name(job))
            return score(job[1], receipt(cost=.8), job[2])
        with patch.object(ab,"run_one",side_effect=fake), contextlib.redirect_stdout(io.StringIO()):
            amount,left,unknown=ab.run_budgeted([(TASK,"baseline",1),(TASK,"codemap",1)],args,{}, {},
                                                self.out,Decimal(0),set(),0)
        self.assertEqual((amount,left,unknown,calls),(Decimal(".8"),1,False,["demo.baseline.1"]))

    def test_failed_setup_leaves_nothing_to_reconcile(self):
        args = Namespace(codemap="codemap")
        job = ({**TASK, "repo": "r"}, "baseline", 1)
        with patch.object(ab, "arm_env", return_value={}), patch.object(ab, "make_workspace", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                ab.run_one(job, args, {"r": None}, {"r": {}}, self.out)
        self.assertEqual(ab.resume_receipts(self.out), (Decimal(0), set(), 0))

    def test_unknown_stops_refill(self):
        args=Namespace(jobs=1,max_run_usd=.25,max_total_usd=1)
        r=receipt(cost=.2)
        del r["modelUsage"]
        with patch.object(ab,"run_one",return_value=score("baseline",r)) as fake, contextlib.redirect_stdout(io.StringIO()):
            amount,left,unknown=ab.run_budgeted([(TASK,"baseline",1),(TASK,"codemap",1)],args,{}, {},
                                                self.out,Decimal(0),set(),0)
        self.assertEqual((amount,left,unknown,fake.call_count),(Decimal(".2"),1,True,1))

    def test_resume_skips_paid_job(self):
        self.saved()
        spent,done,failures=ab.resume_receipts(self.out)
        args=Namespace(jobs=2,max_run_usd=.2,max_total_usd=1)
        with patch.object(ab,"run_one",return_value=score("codemap",receipt(cost=.15))) as fake, contextlib.redirect_stdout(io.StringIO()):
            amount,left,unknown=ab.run_budgeted([(TASK,"baseline",1),(TASK,"codemap",1)],args,{}, {},
                                                self.out,spent,done,failures)
        self.assertEqual((amount,left,unknown,fake.call_count),(Decimal(".95"),0,False,1))
        self.assertEqual(fake.call_args.args[0][1],"codemap")


if __name__ == "__main__":
    unittest.main()
