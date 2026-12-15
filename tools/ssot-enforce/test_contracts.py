#!/usr/bin/env python3
"""Unit tests for the SSOT phase-enforcement contracts (contracts.py).

Run: uv run --with 'pydantic>=2.10' python -m unittest tools/ssot-enforce/test_contracts.py -v
"""

import importlib.util
import sys
import unittest
from pathlib import Path

from pydantic import ValidationError


def _sibling(name: str):
    """Load a module from this directory by path (the directory name has a hyphen, so no package import)."""
    path = Path(__file__).resolve().parent / f"{name}.py"
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


_contracts = _sibling("contracts")
PhaseBaselineReport = _contracts.PhaseBaselineReport
StageEvidenceReceipt = _contracts.StageEvidenceReceipt
TreeSnapshot = _contracts.TreeSnapshot
WorkerRunReceipt = _contracts.WorkerRunReceipt
sha256_model = _contracts.sha256_model

COMMIT = "a" * 40
H1 = "1" * 64
H2 = "2" * 64
H3 = "3" * 64
H4 = "4" * 64  # a drifted digest
ZERO_COUNTS = {"UNIMPLEMENTED": 0, "BLOCKED": 0, "INVALID_STAGE": 0, "REPRODUCED": 0, "PREVENTED": 0}


def receipt_kwargs(**overrides) -> dict:
    """A valid REPRODUCED receipt; overrides change one or more fields."""
    base = dict(
        record_id="L71",
        test_id="TestL71Example",
        test_file="qualification-gate/src/e2e/example_finding_test.go",
        candidate_commit=COMMIT,
        host_os="macos",
        target_stage="test",
        reached_stage="test",
        good_control_passed=True,
        expected_behavior="The gate refuses the input.",
        observed_outcome="fail",
        observed_diagnostic="--- FAIL: TestL71Example",
        inherited_from=None,
        state="REPRODUCED",
        raw_log_sha256=H1,
    )
    base.update(overrides)
    return base


def snapshot(**overrides) -> TreeSnapshot:
    base = dict(
        head_commit=COMMIT,
        prod_go_tree_sha=H1,
        test_tree_sha=H2,
        oracle_tree_sha=H3,
        prod_file_count=1,
        test_file_count=1,
        oracle_file_count=1,
    )
    base.update(overrides)
    return TreeSnapshot(**base)


def worker_kwargs(before: TreeSnapshot, after: TreeSnapshot, **overrides) -> dict:
    base = dict(
        run_id="20261215T000000-abcdef12",
        started_at_ist="2026-12-15 00:00 IST",
        finished_at_ist="2026-12-15 00:05 IST",
        worker="claude-haiku",
        phase="TEST_ONLY",
        before=before,
        after=after,
        allowed_globs=("qualification-gate/src/**/*_test.go",),
        changed_files=(),
        reverted_files=(),
        exit_code=0,
        accepted=True,
        violation_reasons=(),
    )
    base.update(overrides)
    return base


def report_kwargs(receipts: tuple, counts: dict) -> dict:
    return dict(
        generated_at_ist="2026-12-15 10:00 IST",
        phase="TEST_ONLY",
        candidate_commit=COMMIT,
        host_os="macos",
        snapshot=snapshot(),
        receipts=receipts,
        counts=counts,
    )


class StrictAndFrozenTests(unittest.TestCase):
    def test_stage_receipt_rejects_unknown_field(self):
        with self.assertRaises(ValidationError):
            StageEvidenceReceipt(**receipt_kwargs(), skip_checks=True)

    def test_worker_receipt_rejects_unknown_field(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot(), skip_checks=True))

    def test_stage_receipt_is_frozen(self):
        receipt = StageEvidenceReceipt(**receipt_kwargs())
        with self.assertRaises(ValidationError):
            receipt.state = "PREVENTED"

    def test_worker_receipt_is_frozen(self):
        receipt = WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot()))
        with self.assertRaises(ValidationError):
            receipt.accepted = False


class StageEvidenceReceiptTests(unittest.TestCase):
    def test_accepts_valid_reproduced(self):
        receipt = StageEvidenceReceipt(**receipt_kwargs())
        self.assertEqual(receipt.state, "REPRODUCED")

    def test_accepts_valid_prevented(self):
        receipt = StageEvidenceReceipt(
            **receipt_kwargs(state="PREVENTED", observed_outcome="pass", good_control_passed=True)
        )
        self.assertEqual(receipt.state, "PREVENTED")

    def test_rejects_inherited_verdict_for_reproduced_and_prevented(self):
        for state, outcome in (("REPRODUCED", "fail"), ("PREVENTED", "pass")):
            with self.subTest(state=state):
                with self.assertRaises(ValidationError):
                    StageEvidenceReceipt(
                        **receipt_kwargs(state=state, observed_outcome=outcome, inherited_from="L70")
                    )

    def test_rejects_stage_mismatch_for_reproduced_and_prevented(self):
        # The L71 admission-crash trap: a verdict must be reached at its target stage.
        for state, outcome in (("REPRODUCED", "fail"), ("PREVENTED", "pass")):
            with self.subTest(state=state):
                with self.assertRaises(ValidationError):
                    StageEvidenceReceipt(
                        **receipt_kwargs(state=state, observed_outcome=outcome, reached_stage="plan")
                    )

    def test_accepts_invalid_stage_on_stage_mismatch(self):
        receipt = StageEvidenceReceipt(
            **receipt_kwargs(state="INVALID_STAGE", observed_outcome="fail", reached_stage="preflight")
        )
        self.assertEqual(receipt.state, "INVALID_STAGE")

    def test_rejects_skip_as_reproduced_or_prevented(self):
        # The L48 skip trap: a skipped test never proves a verdict.
        for state in ("REPRODUCED", "PREVENTED"):
            with self.subTest(state=state):
                with self.assertRaises(ValidationError):
                    StageEvidenceReceipt(**receipt_kwargs(state=state, observed_outcome="skip"))

    def test_accepts_skip_as_blocked(self):
        receipt = StageEvidenceReceipt(
            **receipt_kwargs(state="BLOCKED", observed_outcome="skip", good_control_passed=False)
        )
        self.assertEqual(receipt.state, "BLOCKED")

    def test_rejects_prevented_without_passing_good_control(self):
        with self.assertRaises(ValidationError):
            StageEvidenceReceipt(
                **receipt_kwargs(state="PREVENTED", observed_outcome="pass", good_control_passed=False)
            )


class WorkerRunReceiptTests(unittest.TestCase):
    def test_test_only_accepts_clean_test_change(self):
        # Positive control: a change confined to the test zone is accepted.
        receipt = WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot(test_tree_sha=H4)))
        self.assertTrue(receipt.accepted)

    def test_test_only_rejects_accepted_on_prod_drift(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot(prod_go_tree_sha=H4)))

    def test_test_only_rejects_accepted_on_oracle_drift(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot(oracle_tree_sha=H4)))

    def test_test_only_rejects_accepted_with_reverted_files(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(
                **worker_kwargs(snapshot(), snapshot(), reverted_files=("qualification-gate/src/x.go",))
            )

    def test_prod_fix_only_accepts_clean_prod_change(self):
        receipt = WorkerRunReceipt(
            **worker_kwargs(snapshot(), snapshot(prod_go_tree_sha=H4), phase="PROD_FIX_ONLY")
        )
        self.assertTrue(receipt.accepted)

    def test_prod_fix_only_rejects_accepted_on_test_drift(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(
                **worker_kwargs(snapshot(), snapshot(test_tree_sha=H4), phase="PROD_FIX_ONLY")
            )

    def test_prod_fix_only_rejects_accepted_on_oracle_drift(self):
        with self.assertRaises(ValidationError):
            WorkerRunReceipt(
                **worker_kwargs(snapshot(), snapshot(oracle_tree_sha=H4), phase="PROD_FIX_ONLY")
            )


class PhaseBaselineReportTests(unittest.TestCase):
    def test_accepts_consistent_report(self):
        receipts = (StageEvidenceReceipt(**receipt_kwargs()),)
        report = PhaseBaselineReport(
            **report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 1})
        )
        self.assertEqual(len(report.receipts), 1)

    def test_same_record_with_different_test_ids_is_allowed(self):
        # Two L121 tests share a record_id but have distinct test_ids.
        receipts = (
            StageEvidenceReceipt(**receipt_kwargs(test_id="TestL121A")),
            StageEvidenceReceipt(**receipt_kwargs(test_id="TestL121B")),
        )
        report = PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 2}))
        self.assertEqual(len(report.receipts), 2)

    def test_rejects_duplicate_record_and_test_pair(self):
        receipts = (StageEvidenceReceipt(**receipt_kwargs()), StageEvidenceReceipt(**receipt_kwargs()))
        with self.assertRaisesRegex(ValidationError, "duplicate"):
            PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 2}))

    def test_rejects_mismatched_counts(self):
        receipts = (StageEvidenceReceipt(**receipt_kwargs()),)
        with self.assertRaisesRegex(ValidationError, "do not equal"):
            PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 2}))


class Sha256ModelTests(unittest.TestCase):
    def test_deterministic_64_char_lowercase_hex(self):
        first = sha256_model(snapshot())
        self.assertEqual(first, sha256_model(snapshot()))
        self.assertRegex(first, r"^[0-9a-f]{64}$")

    def test_stable_across_json_round_trip(self):
        original = snapshot()
        round_tripped = TreeSnapshot.model_validate_json(original.model_dump_json())
        self.assertEqual(sha256_model(original), sha256_model(round_tripped))

    def test_changes_when_a_field_changes(self):
        self.assertNotEqual(sha256_model(snapshot()), sha256_model(snapshot(test_tree_sha=H4)))


if __name__ == "__main__":
    unittest.main()
