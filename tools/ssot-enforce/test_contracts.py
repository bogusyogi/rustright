#!/usr/bin/env python3
"""Unit tests for the SSOT phase-enforcement & full-exit contracts.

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
_enforce = _sibling("enforce_phase")
_exit_gate = _sibling("verify_exit_gate")

CombinedFindingsVerdict = _contracts.CombinedFindingsVerdict
CoordinatedQualificationVerdict = _contracts.CoordinatedQualificationVerdict
FullExitGateReceipt = _contracts.FullExitGateReceipt
PhaseBaselineReport = _contracts.PhaseBaselineReport
PinAlignmentVerdict = _contracts.PinAlignmentVerdict
StageEvidenceReceipt = _contracts.StageEvidenceReceipt
TargetSuiteVerdict = _contracts.TargetSuiteVerdict
TreeSnapshot = _contracts.TreeSnapshot
WorkerRunReceipt = _contracts.WorkerRunReceipt
sha256_model = _contracts.sha256_model

COMMIT = "a" * 40
RK_PIN = "b" * 40
RK_PAIR = "c" * 40
OTHER_COMMIT = "d" * 40
H1 = "1" * 64
H2 = "2" * 64
H3 = "3" * 64
H4 = "4" * 64
ZERO_COUNTS = {"UNIMPLEMENTED": 0, "BLOCKED": 0, "INVALID_STAGE": 0, "REPRODUCED": 0, "PREVENTED": 0}


def receipt_kwargs(**overrides) -> dict:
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


def full_exit_kwargs(**overrides) -> dict:
    base = dict(
        verified_at_ist="2026-12-16 10:30 IST",
        candidate_commit=COMMIT,
        rightkit_base_pin=RK_PIN,
        rightkit_pair_commit=RK_PAIR,
        suite_digest=H1,
        github_rightkit_run_id="49700000001",
        github_rustright_run_id="49700000002",
        openfailures_prevented=23,
        openfailures_total=23,
        pin_alignment=PinAlignmentVerdict(
            rightkit_base_pin=RK_PIN,
            workflow_pin=RK_PIN,
            consumers_pin=RK_PIN,
            readme_pin=RK_PIN,
            old_gate_anchor_intact=True,
        ),
        target_suite=TargetSuiteVerdict(
            candidate_commit=COMMIT,
            suite_digest=H1,
            binding_sha256=H2,
            total_cases=56,
            passed=56,
            failed=0,
            blocked=0,
            not_run=0,
            results_sha256=H3,
        ),
        findings_suite=CombinedFindingsVerdict(
            candidate_commit=COMMIT,
            rightkit_pair_commit=RK_PAIR,
            go_exit=0,
            total_probes=32,
            go_probes_passed=20,
            rightkit_probes_passed=12,
            failed_probes=0,
            missing_probes=0,
            skipped_probes=0,
            unmapped_probes=(),
            matrix_records=292,
            results_sha256=H2,
        ),
        coordinated_qualification=CoordinatedQualificationVerdict(
            candidate_commit=COMMIT,
            rightkit_pair_commit=RK_PAIR,
            suite_digest=H1,
            platform="linux/x86_64",
            structural_status="pass",
            requested_platforms_passed=True,
            source_binding_verified=True,
            distribution_consumption_verified=True,
            custom_target_binding=False,
            source_records=292,
            behavior_groups=53,
            case_count=701,
            implemented_cases=697,
            required_entries_total=686,
            required_entries_passed=686,
            required_entries_non_passing=0,
            error_count=0,
            qualification_json_sha256=H3,
            coordinated_results_sha256=H4,
        ),
    )
    base.update(overrides)
    return base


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

    def test_rejects_receipt_with_different_candidate_commit(self):
        receipts = (StageEvidenceReceipt(**receipt_kwargs(candidate_commit=OTHER_COMMIT)),)
        with self.assertRaisesRegex(ValidationError, "candidate_commit mismatch"):
            PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 1}))


class MultiRepoZoneClassificationTests(unittest.TestCase):
    def test_rustright_zones_cover_acceptance_and_enforcer(self):
        self.assertEqual(_enforce.classify("tools/ssot-enforce/verify_exit_gate.py", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("acceptance/ssot/manifest-lock.json", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("acceptance/ssot/target/run_target.py", "rustright"), "test")
        self.assertEqual(_enforce.classify("acceptance/run-findings.mjs", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/lab/world.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/bench/qualapp.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/selfcheck/local.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/internal/discover/discover.go", "rustright"), "prod")
        self.assertEqual(_enforce.classify("qualification-gate/src/e2e/discover_e2e_test.go", "rustright"), "test")

    def test_rightkit_zones_lock_probes_and_pins(self):
        self.assertEqual(_enforce.classify("packages/release/gate/gate-pin.mjs", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("scripts/ci/gate-tracker.mjs", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify(".github/workflows/r22-qualification-proof.yml", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("docs/gate-acceptance/tracker-data.json", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("scripts/ci/hosted/gate-ssot-r2-ci-finding.test.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/hosted/gate-ssot-r2-preflight-b-managed.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/release/gate/check-reads.test.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/release/gate/scan-steps.mjs", "rightkit"), "prod")
        self.assertEqual(_enforce.classify("packages/release/acceptance-launch.mjs", "rightkit"), "prod")
        self.assertEqual(_enforce.classify(".github/workflows/publish-direct.yml", "rightkit"), "prod")


class FullExitGateContractTests(unittest.TestCase):
    def test_accepts_complete_matching_full_exit(self):
        receipt = FullExitGateReceipt(**full_exit_kwargs())
        self.assertEqual(receipt.openfailures_prevented, 23)
        self.assertEqual(receipt.target_suite.passed, 56)
        self.assertEqual(receipt.findings_suite.rightkit_probes_passed, 12)
        self.assertTrue(receipt.coordinated_qualification.requested_platforms_passed)

    def test_rejects_partial_target_suite_0_of_56(self):
        # Prevents overnight regression (.gate.toml collision -> 0/56) from ever passing.
        with self.assertRaises(ValidationError):
            TargetSuiteVerdict(
                candidate_commit=COMMIT,
                suite_digest=H1,
                binding_sha256=H2,
                total_cases=56,
                passed=0,
                failed=2,
                blocked=54,
                not_run=0,
                results_sha256=H3,
            )

    def test_rejects_20_of_32_findings_when_rightkit_probes_fail(self):
        # Prevents CI #49612954981 state (20 Go pass, 12 RightKit fail) from passing.
        with self.assertRaises(ValidationError):
            CombinedFindingsVerdict(
                candidate_commit=COMMIT,
                rightkit_pair_commit=RK_PAIR,
                go_exit=0,
                total_probes=32,
                go_probes_passed=20,
                rightkit_probes_passed=0,
                failed_probes=12,
                missing_probes=0,
                skipped_probes=0,
                unmapped_probes=(),
                matrix_records=292,
                results_sha256=H2,
            )

    def test_rejects_structural_only_verify_pack_without_platform_pass(self):
        # Prevents mistaking `verify_pack.py --json` (structural_status=pass, requested_platforms_passed=False) for qualification.
        with self.assertRaises(ValidationError):
            CoordinatedQualificationVerdict(
                candidate_commit=COMMIT,
                rightkit_pair_commit=RK_PAIR,
                suite_digest=H1,
                platform="linux/x86_64",
                structural_status="pass",
                requested_platforms_passed=False,
                source_binding_verified=True,
                distribution_consumption_verified=False,
                custom_target_binding=False,
                source_records=292,
                behavior_groups=53,
                case_count=701,
                implemented_cases=697,
                required_entries_total=686,
                required_entries_passed=686,
                required_entries_non_passing=0,
                error_count=0,
                qualification_json_sha256=H3,
                coordinated_results_sha256=H4,
            )

    def test_rejects_pin_divergence_across_workflow_and_consumers(self):
        with self.assertRaises(ValidationError):
            PinAlignmentVerdict(
                rightkit_base_pin=RK_PIN,
                workflow_pin=OTHER_COMMIT,
                consumers_pin=RK_PIN,
                readme_pin=RK_PIN,
                old_gate_anchor_intact=True,
            )

    def test_rejects_cross_artifact_commit_or_digest_mixing(self):
        # Prevents combining green target results from commit A with findings from commit B.
        bad_target = TargetSuiteVerdict(
            candidate_commit=OTHER_COMMIT,
            suite_digest=H1,
            binding_sha256=H2,
            total_cases=56,
            passed=56,
            failed=0,
            blocked=0,
            not_run=0,
            results_sha256=H3,
        )
        with self.assertRaisesRegex(ValidationError, "target_suite.candidate_commit"):
            FullExitGateReceipt(**full_exit_kwargs(target_suite=bad_target))

        bad_pair_findings = CombinedFindingsVerdict(
            candidate_commit=COMMIT,
            rightkit_pair_commit=OTHER_COMMIT,
            go_exit=0,
            total_probes=32,
            go_probes_passed=20,
            rightkit_probes_passed=12,
            failed_probes=0,
            missing_probes=0,
            skipped_probes=0,
            unmapped_probes=(),
            matrix_records=292,
            results_sha256=H2,
        )
        with self.assertRaisesRegex(ValidationError, "rightkit_pair_commit"):
            FullExitGateReceipt(**full_exit_kwargs(findings_suite=bad_pair_findings))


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
