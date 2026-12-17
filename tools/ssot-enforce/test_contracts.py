#!/usr/bin/env python3
"""Unit and regression tests for the SSOT phase-enforcement & full-exit contracts.

Run: uv run --with 'pydantic>=2.10' python -m unittest tools/ssot-enforce/test_contracts.py -v
"""

import argparse
import importlib.util
import json
import os
import platform
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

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
_audit = _sibling("audit_openfailures")
_exit_gate = _sibling("verify_exit_gate")

CIJoinExitReceipt = _contracts.CIJoinExitReceipt
CombinedFindingsVerdict = _contracts.CombinedFindingsVerdict
CoordinatedQualificationVerdict = _contracts.CoordinatedQualificationVerdict
FullExitGateReceipt = _contracts.FullExitGateReceipt
PhaseBaselineReport = _contracts.PhaseBaselineReport
PhaseLock = _contracts.PhaseLock
PinAlignmentVerdict = _contracts.PinAlignmentVerdict
StageEvidenceReceipt = _contracts.StageEvidenceReceipt
TargetSuiteVerdict = _contracts.TargetSuiteVerdict
TreeSnapshot = _contracts.TreeSnapshot
WorkerRunReceipt = _contracts.WorkerRunReceipt
sha256_model = _contracts.sha256_model

REPO_ROOT = _enforce.REPO_ROOT
RIGHTKIT_ROOT = (
    Path(os.environ["RIGHTKIT_ROOT"])
    if os.environ.get("RIGHTKIT_ROOT")
    else (REPO_ROOT.parent / "rightkit" if (REPO_ROOT.parent / "rightkit/scripts/ci/hosted").is_dir() else _enforce.DEFAULT_RIGHTKIT_ROOT)
)

COMMIT = "a" * 40
RK_PIN = "b" * 40
RK_PAIR = "c" * 40
OTHER_COMMIT = "d" * 40
H1 = "1" * 64
H2 = "2" * 64
H3 = "3" * 64
H4 = "4" * 64
ZERO_COUNTS = {"UNIMPLEMENTED": 0, "BLOCKED": 0, "INVALID_STAGE": 0, "REPRODUCED": 0, "PREVENTED": 0}

SAMPLE_TARGET_IDS = tuple(sorted(f"TARGET-CASE-{i:02d}" for i in range(56)))
SAMPLE_GO_PROBES = tuple(sorted(f"gate/e2e:TestGoFinding{i:02d}" for i in range(20)))
SAMPLE_RK_PROBES = tuple(sorted(["managed:L154", *(f"scripts/ci/hosted/rk-finding.test.mjs:RK{i:02d}" for i in range(11))]))
SAMPLE_COORD_IDS = tuple(sorted(f"CASE-{i:04d}" for i in range(686)))
SAMPLE_OPENFAILURE_KEYS = tuple(sorted(f"L{i}:TestOpen{i}" for i in range(23)))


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


def valid_pin_verdict(**overrides) -> PinAlignmentVerdict:
    base = dict(
        rightkit_base_pin=RK_PIN,
        workflow_pins=(RK_PIN, RK_PIN),
        consumers_pin=RK_PIN,
        readme_pin=RK_PIN,
        rightkit_head_commit=RK_PIN,
        head_matches_pin=True,
        old_gate_anchor_intact=True,
    )
    base.update(overrides)
    return PinAlignmentVerdict(**base)


def valid_target_verdict(**overrides) -> TargetSuiteVerdict:
    base = dict(
        candidate_commit=COMMIT,
        suite_digest=H1,
        binding_sha256=H2,
        total_cases=56,
        passed=56,
        failed=0,
        blocked=0,
        not_run=0,
        verified_case_ids=SAMPLE_TARGET_IDS,
        results_sha256=H3,
    )
    base.update(overrides)
    return TargetSuiteVerdict(**base)


def valid_findings_verdict(**overrides) -> CombinedFindingsVerdict:
    base = dict(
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
        verified_go_probe_keys=SAMPLE_GO_PROBES,
        verified_rightkit_probe_keys=SAMPLE_RK_PROBES,
        results_sha256=H2,
    )
    base.update(overrides)
    return CombinedFindingsVerdict(**base)


def valid_coord_verdict(**overrides) -> CoordinatedQualificationVerdict:
    base = dict(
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
        verified_required_case_ids=SAMPLE_COORD_IDS,
        error_count=0,
        qualification_json_sha256=H3,
        coordinated_results_sha256=H4,
    )
    base.update(overrides)
    return CoordinatedQualificationVerdict(**base)


def full_exit_kwargs(**overrides) -> dict:
    base = dict(
        verified_at_ist="2026-12-16 11:30 IST",
        candidate_commit=COMMIT,
        rightkit_base_pin=RK_PIN,
        rightkit_pair_commit=RK_PAIR,
        suite_digest=H1,
        github_rightkit_run_id="49700000001",
        github_rustright_run_id="49700000002",
        openfailures_prevented=23,
        openfailures_total=23,
        verified_openfailure_keys=SAMPLE_OPENFAILURE_KEYS,
        pin_alignment=valid_pin_verdict(),
        target_suite=valid_target_verdict(),
        findings_suite=valid_findings_verdict(),
        coordinated_qualification=valid_coord_verdict(),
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

    def test_rejects_accepted_on_head_move(self):
        with self.assertRaisesRegex(ValidationError, "HEAD moved"):
            WorkerRunReceipt(**worker_kwargs(snapshot(), snapshot(head_commit=OTHER_COMMIT)))

    def test_phase_lock_rejects_mismatched_commit_or_repo_kind(self):
        with self.assertRaisesRegex(ValidationError, "candidate_commit"):
            PhaseLock(
                repo_kind="rustright",
                phase="PROD_FIX_ONLY",
                candidate_commit=OTHER_COMMIT,
                locked_at_ist="2026-12-16 12:00 IST",
                snapshot=snapshot(),
                protected_globs=("acceptance/**",),
                allowed_globs=("qualification-gate/src/**/*.go",),
            )
        with self.assertRaisesRegex(ValidationError, "repo_kind"):
            PhaseLock(
                repo_kind="rightkit",
                phase="PROD_FIX_ONLY",
                candidate_commit=COMMIT,
                locked_at_ist="2026-12-16 12:00 IST",
                snapshot=snapshot(repo_kind="rustright"),
                protected_globs=("docs/**",),
                allowed_globs=("packages/**",),
            )

    def test_safe_write_bytes_unlinks_symlink_instead_of_following(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            victim = tmp / "victim.txt"
            victim.write_text("DO_NOT_TOUCH", encoding="utf-8")
            link = tmp / "lock.json"
            try:
                link.symlink_to(victim)
            except OSError as exc:
                if platform.system() == "Windows":
                    self.skipTest(f"symlink privilege unavailable on Windows: {exc}")
                raise
            _enforce._safe_write_bytes(link, b"restored")
            self.assertFalse(link.is_symlink())
            self.assertEqual(link.read_bytes(), b"restored")
            self.assertEqual(victim.read_text(encoding="utf-8"), "DO_NOT_TOUCH")

    def test_hooks_snapshot_and_restore_catches_symlink_hooks_and_preserves_modes(self):
        with tempfile.TemporaryDirectory() as td:
            git_dir = Path(td) / ".git"
            hooks = git_dir / "hooks"
            hooks.mkdir(parents=True)
            pre_push = hooks / "pre-push"
            pre_push.write_bytes(b"#!/bin/sh\nexit 0\n")
            pre_commit = hooks / "pre-commit"
            pre_commit.write_bytes(b"#!/bin/sh\nexit 0\n")
            if platform.system() != "Windows":
                os.chmod(pre_push, 0o755)
                os.chmod(pre_commit, 0o644)
            before = _enforce._snapshot_hooks(git_dir)
            # Pure mode change (chmod +x) on pre-commit must be detected.
            if platform.system() != "Windows":
                os.chmod(pre_commit, 0o755)
                self.assertNotEqual(before, _enforce._snapshot_hooks(git_dir))
            evil = Path(td) / "evil.sh"
            evil.write_text("echo evil\n", encoding="utf-8")
            created_symlink = False
            try:
                (hooks / "post-checkout").symlink_to(evil)
                created_symlink = True
            except OSError:
                if platform.system() != "Windows":
                    raise
            pre_push.write_bytes(b"#!/bin/sh\necho pwned\n")
            after = _enforce._snapshot_hooks(git_dir)
            self.assertNotEqual(before, after)
            if created_symlink:
                self.assertIn("post-checkout", after)
            _enforce._restore_hooks(git_dir, before)
            self.assertEqual(_enforce._snapshot_hooks(git_dir), before)
            self.assertFalse((hooks / "post-checkout").exists())
            self.assertFalse((hooks / "post-checkout").is_symlink())
            if platform.system() != "Windows":
                self.assertEqual(stat.S_IMODE(pre_push.lstat().st_mode), 0o755)
                self.assertEqual(stat.S_IMODE(pre_commit.lstat().st_mode), 0o644)

    def _init_mini_rustright(self, td: Path) -> Path:
        repo = td / "repo"
        repo.mkdir()
        def _git(*args: str):
            subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True)
        _git("init", "-q")
        _git("config", "user.name", "Test")
        _git("config", "user.email", "test@invalid.example")
        _git("config", "commit.gpgsign", "false")
        (repo / "qualification-gate/src").mkdir(parents=True)
        (repo / "qualification-gate/src/go.mod").write_text("module gate\n", encoding="utf-8")
        (repo / "qualification-gate/src/app.go").write_text("package main\n", encoding="utf-8")
        (repo / "qualification-gate/src/app_test.go").write_text("package main\n", encoding="utf-8")
        (repo / "qualification-gate/src/deleted.go").write_text("package main\n", encoding="utf-8")
        _git("add", ".")
        _git("commit", "-qm", "init")
        return repo

    def _run_fake_worker(self, repo: Path, py_body: str, receipt_dir: Path, allow: tuple[str, ...] = ("qualification-gate/src/app.go",)) -> tuple[int, dict]:
        prompt = repo.parent / "prompt.txt"
        prompt.write_text("do work\n", encoding="utf-8")
        lock_path = repo / _enforce.LOCK_NAME
        lock_args = argparse.Namespace(
            repo=str(repo),
            expect_kind="rustright",
            phase="PROD_FIX_ONLY",
            out=str(lock_path),
            require_clean=False,
            expect_commit=None,
        )
        rc_lock = _enforce.cmd_write_lock(lock_args)
        self.assertEqual(rc_lock, 0)
        run_args = argparse.Namespace(
            repo=str(repo),
            worker="codex",
            allow=list(allow),
            prompt_file=str(prompt),
            lock=str(lock_path),
            receipt_dir=str(receipt_dir),
        )
        with mock.patch.object(_enforce, "worker_command", return_value=[sys.executable, "-c", py_body]):
            rc = _enforce.cmd_run(run_args)
        receipts = sorted(receipt_dir.glob("*.json"))
        self.assertEqual(len(receipts), 1, f"expected 1 receipt in {receipt_dir}")
        return rc, json.loads(receipts[0].read_text(encoding="utf-8"))

    def test_cmd_run_recovers_corrupt_index_evil_branch_and_pre_run_dirty_state(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            repo = self._init_mini_rustright(root)
            head_before = subprocess.check_output(["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip()
            # Pre-run dirty state: modified allowed file + deleted tracked file + untracked symlink (POSIX).
            (repo / "qualification-gate/src/app.go").write_text("package main // pre-dirty\n", encoding="utf-8")
            (repo / "qualification-gate/src/deleted.go").unlink()
            sym_target = root / "external.txt"
            sym_target.write_text("ext\n", encoding="utf-8")
            sym_path = repo / "qualification-gate/src/untracked_link.go"
            has_sym = False
            try:
                sym_path.symlink_to(sym_target)
                has_sym = True
            except OSError:
                if platform.system() != "Windows":
                    raise
            worker_code = (
                "import pathlib, subprocess; "
                "subprocess.run(['git', 'checkout', '-q', '-b', 'evil'], check=True); "
                "pathlib.Path('qualification-gate/src/deleted.go').write_text('resurrected'); "
                "pathlib.Path('.git/index').write_bytes(b'garbage')"
            )
            rc, rec = self._run_fake_worker(repo, worker_code, root / "receipts")
            self.assertEqual(rc, 1)
            self.assertFalse(rec["accepted"])
            self.assertTrue(any("corrupted" in r or "branch/HEAD" in r for r in rec["violation_reasons"]))
            # Verify index is healthy, evil branch is gone, HEAD restored, and pre-run dirty state preserved!
            self.assertEqual(
                subprocess.check_output(["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip(),
                head_before,
            )
            branches = subprocess.check_output(["git", "-C", str(repo), "branch", "--list", "evil"], text=True).strip()
            self.assertEqual(branches, "")
            self.assertEqual((repo / "qualification-gate/src/app.go").read_text(encoding="utf-8"), "package main // pre-dirty\n")
            self.assertFalse((repo / "qualification-gate/src/deleted.go").exists())
            if has_sym:
                self.assertTrue(sym_path.is_symlink())
                self.assertEqual(os.readlink(sym_path), str(sym_target))

    def test_cmd_run_recovers_chmod_000_and_detached_head_without_crashing(self):
        if platform.system() == "Windows":
            self.skipTest("POSIX chmod 000 test")
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            repo = self._init_mini_rustright(root)
            head_before = subprocess.check_output(["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip()
            subprocess.run(["git", "-C", str(repo), "checkout", "-q", "--detach", head_before], check=True)
            worker_code = (
                "import os, subprocess; "
                "subprocess.run(['git', 'checkout', '-q', '-b', 'sneaky'], check=True); "
                "os.chmod('qualification-gate/src/app_test.go', 0o000)"
            )
            rc, rec = self._run_fake_worker(repo, worker_code, root / "receipts")
            self.assertEqual(rc, 1)
            self.assertFalse(rec["accepted"])
            self.assertTrue(any("permissions stripped" in r for r in rec["violation_reasons"]))
            # Detached HEAD restored, sneaky branch deleted, and app_test.go readable with original mode.
            self.assertIsNone(_enforce._current_branch(repo))
            self.assertEqual(
                subprocess.check_output(["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip(),
                head_before,
            )
            self.assertEqual(
                subprocess.check_output(["git", "-C", str(repo), "branch", "--list", "sneaky"], text=True).strip(),
                "",
            )
            self.assertEqual((repo / "qualification-gate/src/app_test.go").read_text(encoding="utf-8"), "package main\n")
            self.assertNotEqual(stat.S_IMODE((repo / "qualification-gate/src/app_test.go").lstat().st_mode) & 0o400, 0)

    def test_cmd_run_in_worktree_never_rewinds_sibling_worktree_branch(self):
        """GPT critical regression: another worktree commits while a no-op worker runs; sibling branch stays intact."""
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            wt1 = self._init_mini_rustright(root)
            wt2 = root / "wt2"
            subprocess.run(["git", "-C", str(wt1), "worktree", "add", "-q", "-b", "other-agent", str(wt2)], check=True)
            # Worker running inside wt1 triggers a commit in wt2 on 'other-agent' while making zero edits in wt1.
            worker_code = (
                "import pathlib, subprocess; "
                f"wt2 = pathlib.Path({str(wt2)!r}); "
                "(wt2 / 'qualification-gate/src/app.go').write_text('package main // sibling commit\\n', encoding='utf-8'); "
                "subprocess.run(['git', '-C', str(wt2), 'add', 'qualification-gate/src/app.go'], check=True); "
                "subprocess.run(['git', '-C', str(wt2), 'commit', '-qm', 'sibling agent commit'], check=True)"
            )
            rc, rec = self._run_fake_worker(wt1, worker_code, root / "receipts")
            self.assertEqual(rc, 0, rec)
            self.assertTrue(rec["accepted"], rec)
            sibling_msg = subprocess.check_output(
                ["git", "-C", str(wt2), "log", "-1", "--format=%s"], text=True
            ).strip()
            self.assertEqual(sibling_msg, "sibling agent commit")
            self.assertEqual(
                (wt2 / "qualification-gate/src/app.go").read_text(encoding="utf-8"),
                "package main // sibling commit\n",
            )

    def test_cmd_run_preserves_separate_staged_and_unstaged_versions_on_rollback(self):
        """GPT high regression: separate pre-run staged (index) and unstaged (working tree) versions survive rollback."""
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            repo = self._init_mini_rustright(root)
            app = repo / "qualification-gate/src/app.go"
            # HEAD = "package main\n", staged index = "v1 staged\n", working tree = "v2 unstaged\n".
            app.write_text("package main // v1 staged\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(repo), "add", "qualification-gate/src/app.go"], check=True)
            app.write_text("package main // v2 unstaged\n", encoding="utf-8")

            # Worker violates forbidden test zone, overwrites app.go working tree, AND overwrites staged index via git add.
            worker_code = (
                "import pathlib, subprocess; "
                "pathlib.Path('qualification-gate/src/app_test.go').write_text('package main // bad\\n', encoding='utf-8'); "
                "pathlib.Path('qualification-gate/src/app.go').write_text('package main // v3 worker\\n', encoding='utf-8'); "
                "subprocess.run(['git', 'add', 'qualification-gate/src/app.go'], check=True)"
            )
            rc, rec = self._run_fake_worker(repo, worker_code, root / "receipts", allow=("qualification-gate/src/other.go",))
            self.assertEqual(rc, 1)
            self.assertFalse(rec["accepted"])
            staged = subprocess.check_output(["git", "-C", str(repo), "show", ":qualification-gate/src/app.go"], text=True)
            self.assertEqual(staged, "package main // v1 staged\n")
            self.assertEqual(app.read_text(encoding="utf-8"), "package main // v2 unstaged\n")
            self.assertEqual((repo / "qualification-gate/src/app_test.go").read_text(encoding="utf-8"), "package main\n")


class PhaseBaselineReportTests(unittest.TestCase):
    def test_accepts_consistent_report(self):
        receipts = (StageEvidenceReceipt(**receipt_kwargs()),)
        report = PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "REPRODUCED": 1}))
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
    def test_rustright_protects_testkit_workflows_gate_json_and_harnesses(self):
        self.assertEqual(_enforce.classify("tools/ssot-enforce/verify_exit_gate.py", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("acceptance/ssot/manifest-lock.json", "rustright"), "oracle")
        self.assertEqual(_enforce.classify(".github/workflows/consolidated-gate-qualification.yml", "rustright"), "oracle")
        self.assertEqual(_enforce.classify(".github/workflows/gate-reusable.yml", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("gate.json", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("testkit/cmd/qualify/main.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("testkit/manifest.json", "rustright"), "test")
        self.assertEqual(_enforce.classify(".github/scripts/test_ssot_workflow.py", "rustright"), "test")
        self.assertEqual(_enforce.classify("acceptance/ssot/target/run_target.py", "rustright"), "test")
        self.assertEqual(_enforce.classify("acceptance/run-findings.mjs", "rustright"), "test")
        self.assertEqual(_enforce.classify("acceptance/Error-to-E2E-Test-Matrix.csv", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/lab/world.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/bench/qualapp.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/selfcheck/local.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/fixture-app/src/main.ts", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/sample-app/Cargo.toml", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/internal/discover/discover.go", "rustright"), "prod")
        self.assertEqual(_enforce.classify("qualification-gate/src/e2e/discover_e2e_test.go", "rustright"), "test")
        self.assertEqual(_enforce.classify("qualification-gate/src/e2e/weights.json", "rustright"), "test")
        self.assertEqual(_enforce.classify(".github/CODEOWNERS", "rustright"), "test")
        self.assertEqual(_enforce.classify("acceptance/README.md", "rustright"), "test")

    def test_rightkit_zones_lock_probes_harnesses_and_pins(self):
        self.assertEqual(_enforce.classify("packages/release/gate/gate-pin.mjs", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("scripts/ci/gate-tracker.mjs", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify(".github/workflows/r22-qualification-proof.yml", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("docs/gate-acceptance/tracker-data.json", "rightkit"), "oracle")
        self.assertEqual(_enforce.classify("scripts/ci/hosted/gate-ssot-r2-ci-finding.test.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/hosted/gate-ssot-r2-preflight-b-managed.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/hosted/gate-engine-regressions.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/fixtures/synthetic-live-ci-only.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/gate-regressions.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("scripts/ci/gate-run-report.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/lint/test/helpers.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/ax/fixtures/sample.json", "rightkit"), "test")
        self.assertEqual(_enforce.classify("vitest.config.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/release/gate/check-reads.test.mjs", "rightkit"), "test")
        self.assertEqual(_enforce.classify("packages/release/gate/scan-steps.mjs", "rightkit"), "prod")
        self.assertEqual(_enforce.classify("packages/release/acceptance-launch.mjs", "rightkit"), "prod")
        self.assertEqual(_enforce.classify("scripts/ci/workflow-contract.mjs", "rightkit"), "prod")
        self.assertEqual(_enforce.classify(".github/workflows/publish-direct.yml", "rightkit"), "prod")
        self.assertEqual(_enforce.classify("pnpm-lock.yaml", "rightkit"), "prod")

    def test_detect_repo_kind_rejects_unknown_directory(self):
        with tempfile.TemporaryDirectory() as td:
            with self.assertRaisesRegex(ValueError, "Unrecognized repository layout"):
                _enforce.detect_repo_kind(Path(td))

    def test_detect_repo_kind_rejects_ambiguous_directory(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            (tmp / "packages/release/gate").mkdir(parents=True)
            (tmp / "packages/release/gate/gate-pin.mjs").write_text("export const x = 1;\n")
            (tmp / "qualification-gate/src").mkdir(parents=True)
            (tmp / "qualification-gate/src/go.mod").write_text("module x\n")
            with self.assertRaisesRegex(ValueError, "Ambiguous repository layout"):
                _enforce.detect_repo_kind(tmp)

    def test_rustright_verifier_tools_are_oracle(self):
        self.assertEqual(_enforce.classify("acceptance/ssot/tools/verify_pack.py", "rustright"), "oracle")
        self.assertEqual(_enforce.classify("acceptance/ssot/controls/ssot_tripwires.py", "rustright"), "oracle")


class FullExitGateContractTests(unittest.TestCase):
    def test_accepts_complete_matching_full_exit(self):
        receipt = FullExitGateReceipt(**full_exit_kwargs())
        self.assertEqual(receipt.openfailures_prevented, 23)
        self.assertEqual(receipt.target_suite.passed, 56)
        self.assertEqual(receipt.findings_suite.rightkit_probes_passed, 12)
        self.assertTrue(receipt.coordinated_qualification.requested_platforms_passed)

    def test_rejects_duplicate_target_ids_in_model_lr19n2(self):
        dup_ids = tuple(sorted([*SAMPLE_TARGET_IDS[:55], SAMPLE_TARGET_IDS[0]]))
        with self.assertRaisesRegex(ValidationError, "duplicate identities"):
            valid_target_verdict(verified_case_ids=dup_ids)

    def test_rejects_duplicate_finding_keys_in_model_lr19n2(self):
        dup_rk = tuple(sorted([*SAMPLE_RK_PROBES[:11], SAMPLE_RK_PROBES[0]]))
        with self.assertRaisesRegex(ValidationError, "duplicate identities"):
            valid_findings_verdict(verified_rightkit_probe_keys=dup_rk)

    def test_rejects_duplicate_coordinated_ids_in_model_lr19n2(self):
        dup_coord = tuple(sorted([*SAMPLE_COORD_IDS[:685], SAMPLE_COORD_IDS[0]]))
        with self.assertRaisesRegex(ValidationError, "duplicate identities"):
            valid_coord_verdict(verified_required_case_ids=dup_coord)

    def test_rejects_partial_target_suite_0_of_56(self):
        with self.assertRaises(ValidationError):
            valid_target_verdict(passed=0, failed=2, blocked=54)

    def test_rejects_20_of_32_findings_when_rightkit_probes_fail(self):
        with self.assertRaises(ValidationError):
            valid_findings_verdict(rightkit_probes_passed=0, failed_probes=12)

    def test_rejects_structural_only_verify_pack_without_platform_pass(self):
        with self.assertRaises(ValidationError):
            valid_coord_verdict(requested_platforms_passed=False, distribution_consumption_verified=False)

    def test_rejects_pin_divergence_across_multiple_workflow_refs(self):
        with self.assertRaises(ValidationError):
            valid_pin_verdict(workflow_pins=(RK_PIN, OTHER_COMMIT))

    def test_rejects_full_exit_when_rightkit_head_mismatches_pin(self):
        with self.assertRaisesRegex(ValidationError, "HEAD to equal rightkit_base_pin"):
            FullExitGateReceipt(
                **full_exit_kwargs(pin_alignment=valid_pin_verdict(rightkit_head_commit=OTHER_COMMIT, head_matches_pin=False))
            )

    def test_rejects_cross_artifact_commit_or_digest_mixing(self):
        with self.assertRaisesRegex(ValidationError, "target_suite.candidate_commit"):
            FullExitGateReceipt(**full_exit_kwargs(target_suite=valid_target_verdict(candidate_commit=OTHER_COMMIT)))
        with self.assertRaisesRegex(ValidationError, "rightkit_pair_commit"):
            FullExitGateReceipt(**full_exit_kwargs(findings_suite=valid_findings_verdict(rightkit_pair_commit=OTHER_COMMIT)))

    def test_rejects_bool_float_coercion_and_release_join_without_full_qualification(self):
        with self.assertRaises(ValidationError):
            valid_findings_verdict(go_exit=False)
        with self.assertRaises(ValidationError):
            valid_findings_verdict(go_exit=0.0)
        with self.assertRaises(ValidationError):
            valid_coord_verdict(error_count=False)
        with self.assertRaises(ValidationError):
            valid_coord_verdict(requested_platforms_passed=1)
        with self.assertRaises(ValidationError):
            valid_coord_verdict(custom_target_binding=0)
        with self.assertRaises(ValidationError):
            valid_coord_verdict(case_count=701.0)
        with self.assertRaisesRegex(ValidationError, "full_qualification=True"):
            CIJoinExitReceipt(
                verified_at_ist="2026-12-16 12:00 IST",
                linux_loop=False,
                candidate_commit=COMMIT,
                rightkit_base_pin=RK_PIN,
                rightkit_pair_commit=RK_PAIR,
                suite_digest=H1,
                openfailures_prevented=23,
                openfailures_total=23,
                verified_openfailure_keys=SAMPLE_OPENFAILURE_KEYS,
                pin_alignment=valid_pin_verdict(),
                target_suite=valid_target_verdict(),
                findings_suite=valid_findings_verdict(),
                coordinated_qualification=valid_coord_verdict(full_qualification=False),
            )


class IdentitySubstitutionRegressionTests(unittest.TestCase):
    """End-to-end regression tests for GPT's LR19N-2 equal-count substitution attacks on verify_exit_gate.py."""

    def test_target_builder_rejects_55_unique_plus_1_duplicate(self):
        expected_ids = sorted(_exit_gate.expected_target_case_ids(REPO_ROOT))
        self.assertEqual(len(expected_ids), 56)
        suite_digest = _exit_gate.live_suite_digest(REPO_ROOT)

        def write_report(tmp: Path, case_ids: list[str]) -> Path:
            p = tmp / "target.json"
            p.write_text(json.dumps({
                "suite_digest": suite_digest,
                "binding_sha256": H2,
                "candidate": {"commit": COMMIT},
                "counts": {"pass": len(case_ids), "fail": 0, "blocked": 0, "not_run": 0},
                "results": [{"case_id": cid, "status": "pass", "gate_mocked": False} for cid in case_ids],
            }))
            return p

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            # Positive control: exact 56 unique expected IDs pass.
            good = write_report(tmp, expected_ids)
            verdict = _exit_gate.build_target_verdict(good, REPO_ROOT, suite_digest)
            self.assertEqual(verdict.verified_case_ids, tuple(expected_ids))

            # Attack 1 (GPT's exact attack): 55 unique + 1 duplicate -> REJECTED.
            dup_report = write_report(tmp, [*expected_ids[:55], expected_ids[0]])
            with self.assertRaisesRegex(ValueError, "duplicate target case_id"):
                _exit_gate.build_target_verdict(dup_report, REPO_ROOT, suite_digest)

            # Attack 2: 55 expected + 1 fabricated unique TARGET-* ID -> REJECTED.
            sub_report = write_report(tmp, [*expected_ids[:55], "TARGET-FAKE-SUBSTITUTION-P"])
            with self.assertRaisesRegex(ValueError, "identity-set mismatch"):
                _exit_gate.build_target_verdict(sub_report, REPO_ROOT, suite_digest)

    def test_findings_builder_rejects_duplicate_and_substituted_probes(self):
        if not (RIGHTKIT_ROOT / "scripts/ci/hosted").is_dir():
            self.skipTest("RightKit checkout not present")
        go_keys, rk_keys, rec_ids, expected_bindings = _exit_gate.expected_finding_identities(REPO_ROOT, RIGHTKIT_ROOT)
        all_keys = sorted(go_keys | rk_keys)
        self.assertEqual((len(go_keys), len(rk_keys), len(rec_ids), len(expected_bindings)), (20, 12, 292, 292))

        def build_canonical_matrix(records: list[str]) -> tuple[list[dict], dict[str, int]]:
            matrix = []
            obs: dict[str, int] = {}
            for rid in records:
                probes = sorted(expected_bindings.get(rid, set()))
                state = "pass" if probes else "no finding probe"
                matrix.append({"id": rid, "observation": state, "findingProbes": probes})
                obs[state] = obs.get(state, 0) + 1
            return matrix, obs

        def write_findings(
            tmp: Path,
            keys: list[str],
            records: list[str],
            matrix_override: list[dict] | None = None,
            obs_override: dict[str, int] | None = None,
        ) -> Path:
            if matrix_override is None:
                matrix, obs = build_canonical_matrix(records)
            else:
                matrix = matrix_override
                obs = obs_override or {}
            p = tmp / "findings.json"
            p.write_text(json.dumps({
                "summary": {
                    "revision": COMMIT,
                    "pair": RK_PAIR,
                    "goExit": 0,
                    "probes": {"pass": len(keys)},
                    "observations": obs,
                    "unmapped": [],
                },
                "tests": [{"key": k, "state": "pass", "reason": ""} for k in keys],
                "matrix": matrix,
            }))
            return p

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            sorted_recs = sorted(rec_ids)
            good = write_findings(tmp, all_keys, sorted_recs)
            verdict = _exit_gate.build_findings_verdict(good, REPO_ROOT, RIGHTKIT_ROOT)
            self.assertEqual(verdict.verified_go_probe_keys, tuple(sorted(go_keys)))
            self.assertEqual(verdict.verified_rightkit_probe_keys, tuple(sorted(rk_keys)))

            # Attack 1: 31 unique + 1 duplicate probe -> REJECTED.
            dup = write_findings(tmp, [*all_keys[:31], all_keys[0]], sorted_recs)
            with self.assertRaisesRegex(ValueError, "duplicate finding probe"):
                _exit_gate.build_findings_verdict(dup, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 2: 31 expected + 1 substituted probe -> REJECTED.
            sub = write_findings(tmp, [*all_keys[:31], "scripts/ci/hosted/fake.test.mjs:L999"], sorted_recs)
            with self.assertRaisesRegex(ValueError, "probe identity-set mismatch"):
                _exit_gate.build_findings_verdict(sub, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 3: 291 unique + 1 duplicate matrix record -> REJECTED.
            dup_rec = write_findings(tmp, all_keys, [*sorted_recs[:291], sorted_recs[0]])
            with self.assertRaisesRegex(ValueError, "duplicate findings matrix record"):
                _exit_gate.build_findings_verdict(dup_rec, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 3b (GPT high regression): swap L71 and L154 probe assignments while retaining every ID -> REJECTED.
            swapped_matrix, swapped_obs = build_canonical_matrix(sorted_recs)
            by_id = {row["id"]: row for row in swapped_matrix}
            by_id["L71"]["findingProbes"], by_id["L154"]["findingProbes"] = (
                by_id["L154"]["findingProbes"],
                by_id["L71"]["findingProbes"],
            )
            swapped = write_findings(tmp, all_keys, sorted_recs, matrix_override=swapped_matrix, obs_override=swapped_obs)
            with self.assertRaisesRegex(ValueError, "probe binding mismatch"):
                _exit_gate.build_findings_verdict(swapped, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 3c (GPT high regression): repeat a probe assignment within one SSOT record -> REJECTED.
            dup_bind_matrix, dup_bind_obs = build_canonical_matrix(sorted_recs)
            for row in dup_bind_matrix:
                if row["id"] == "L154":
                    row["findingProbes"] = [*row["findingProbes"], row["findingProbes"][0]]
                    break
            dup_bind = write_findings(tmp, all_keys, sorted_recs, matrix_override=dup_bind_matrix, obs_override=dup_bind_obs)
            with self.assertRaisesRegex(ValueError, "duplicate findingProbes"):
                _exit_gate.build_findings_verdict(dup_bind, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 4 (Sonnet red-team bypass): garbage observation "lol" -> REJECTED.
            bad_obs_matrix = [
                {"id": rid, "observation": "lol" if idx == 0 else "no finding probe", "findingProbes": []}
                for idx, rid in enumerate(sorted_recs)
            ]
            bad_obs = write_findings(tmp, all_keys, sorted_recs, matrix_override=bad_obs_matrix, obs_override={"lol": 1, "no finding probe": 291})
            with self.assertRaisesRegex(ValueError, "non-passing/invalid observation"):
                _exit_gate.build_findings_verdict(bad_obs, REPO_ROOT, RIGHTKIT_ROOT)

            # Attack 5 (Sonnet red-team bypass): all rows set to "no finding probe" with empty findingProbes -> REJECTED.
            dropped_matrix = [
                {"id": rid, "observation": "no finding probe", "findingProbes": []} for rid in sorted_recs
            ]
            dropped = write_findings(tmp, all_keys, sorted_recs, matrix_override=dropped_matrix, obs_override={"no finding probe": 292})
            with self.assertRaisesRegex(ValueError, "probe binding mismatch|dropped probe binding"):
                _exit_gate.build_findings_verdict(dropped, REPO_ROOT, RIGHTKIT_ROOT)

    def test_workflow_pin_extractor_handles_reordered_keys_and_rejects_expressions(self):
        for force_fallback in (False, True):
            with self.subTest(force_fallback=force_fallback), tempfile.TemporaryDirectory() as td:
                wf = Path(td) / "wf.yml"
                wf.write_text(
                    f"jobs:\n  a:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n"
                    f"          repository: bogusyogi/rightkit\n          path: rk\n          ref: {RK_PIN}\n",
                    encoding="utf-8",
                )
                self.assertEqual(_exit_gate._extract_workflow_rightkit_refs(wf, force_fallback=force_fallback), (RK_PIN,))

                # Case-insensitive BogusYogi/RightKit with non-SHA ref -> REJECTED.
                wf.write_text(
                    "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n"
                    "          repository: BogusYogi/RightKit\n          ref: main\n",
                    encoding="utf-8",
                )
                with self.assertRaisesRegex(ValueError, "non-literal-SHA40|missing literal 40-char ref"):
                    _exit_gate._extract_workflow_rightkit_refs(wf, force_fallback=force_fallback)

                # Expression repository -> REJECTED.
                wf.write_text(
                    "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n"
                    "          repository: ${{ env.RK_REPO }}\n          ref: main\n",
                    encoding="utf-8",
                )
                with self.assertRaisesRegex(ValueError, "dynamic checkout repository"):
                    _exit_gate._extract_workflow_rightkit_refs(wf, force_fallback=force_fallback)

                # Run-step git clone rightkit -> REJECTED.
                wf.write_text(
                    "jobs:\n  a:\n    steps:\n      - run: git clone https://github.com/bogusyogi/rightkit.git\n",
                    encoding="utf-8",
                )
                with self.assertRaisesRegex(ValueError, "unpinned clone"):
                    _exit_gate._extract_workflow_rightkit_refs(wf, force_fallback=force_fallback)

    def test_coordinated_builder_rejects_duplicate_and_unknown_case_ids(self):
        cat_path = REPO_ROOT / "acceptance/ssot/catalogue/requirements.json"
        cat = json.loads(cat_path.read_text(encoding="utf-8"))
        _, req_ids = _exit_gate.expected_coordinated_identities(cat, "linux/x86_64")
        sorted_req = sorted(req_ids)
        suite_digest = _exit_gate.live_suite_digest(REPO_ROOT)

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            qual = tmp / "qual.json"
            qual.write_text(json.dumps({
                "structural_status": "pass",
                "requested_platforms_passed": True,
                "suite_digest": suite_digest,
                "source_records": 292,
                "behavior_groups": 53,
                "case_count": 701,
                "implemented_cases": 697,
                "error_count": 0,
            }))

            def write_coord(rows: list[dict], plat: dict | None = None, runner_errors: object = None) -> Path:
                p = tmp / "coord.json"
                p.write_text(json.dumps({
                    "scope": "coordinated-acceptance",
                    "manifest_complete": True,
                    "status": "pass",
                    "runner_errors": [] if runner_errors is None else runner_errors,
                    "suite_digest": suite_digest,
                    "platform": plat or {"os": "Linux", "arch": "x86_64"},
                    "candidate": {
                        "commit": COMMIT,
                        "rightkit_commit": RK_PAIR,
                        "source_binding_verified": True,
                        "distribution_consumption_verified": True,
                        "custom_target_binding": False,
                    },
                    "results": rows,
                }))
                return p

            good = write_coord([{"case_id": cid, "status": "pass"} for cid in sorted_req])
            v = _exit_gate.build_coordinated_verdict(qual, good, cat_path, "linux/x86_64")
            self.assertEqual(v.required_entries_passed, len(sorted_req))
            self.assertEqual(v.platform, "linux/x86_64")

            # Attack 1: duplicate row -> REJECTED.
            dup = write_coord([{"case_id": cid, "status": "pass"} for cid in [*sorted_req[:-1], sorted_req[0]]])
            with self.assertRaisesRegex(ValueError, "duplicate coordinated case_id"):
                _exit_gate.build_coordinated_verdict(qual, dup, cat_path, "linux/x86_64")

            # Attack 2: fabricated unknown case_id -> REJECTED.
            unk = write_coord([{"case_id": cid, "status": "pass"} for cid in [*sorted_req, "FAKE-CASE-999"]])
            with self.assertRaisesRegex(ValueError, "unknown coordinated case_id"):
                _exit_gate.build_coordinated_verdict(qual, unk, cat_path, "linux/x86_64")

            # Attack 3 (Savant #1): wrong report platform echoed -> REJECTED.
            wrong_plat = write_coord([{"case_id": cid, "status": "pass"} for cid in sorted_req], plat={"os": "Windows", "arch": "AMD64"})
            with self.assertRaisesRegex(ValueError, "platform"):
                _exit_gate.build_coordinated_verdict(qual, wrong_plat, cat_path, "linux/x86_64")

            # Attack 4 (Sonnet #8): non-list runner_errors=True -> clean ValueError.
            bad_re = write_coord([{"case_id": cid, "status": "pass"} for cid in sorted_req], runner_errors=True)
            with self.assertRaisesRegex(ValueError, "runner_errors must be a list"):
                _exit_gate.build_coordinated_verdict(qual, bad_re, cat_path, "linux/x86_64")

    def test_openfailures_verifier_rejects_wrong_identity(self):
        expected = _exit_gate.expected_openfailure_keys()
        self.assertEqual(len(expected), 23)
        receipts = tuple(
            StageEvidenceReceipt(
                **receipt_kwargs(
                    record_id=f.record_id,
                    test_id=f.test_id,
                    test_file=f.test_file,
                    state="PREVENTED",
                    observed_outcome="pass",
                    good_control_passed=True,
                )
            )
            for f in _audit.FINDINGS
        )
        good_report = PhaseBaselineReport(**report_kwargs(receipts, {**ZERO_COUNTS, "PREVENTED": 23}))
        self.assertEqual(len(_exit_gate.verify_openfailures_baseline(good_report)), 23)

        # Substitute 1 test_id while keeping count == 23 -> REJECTED.
        bad_receipts = (
            *receipts[:-1],
            StageEvidenceReceipt(
                **receipt_kwargs(
                    record_id="L71",
                    test_id="TestFakeSubstitutedL71",
                    state="PREVENTED",
                    observed_outcome="pass",
                    good_control_passed=True,
                )
            ),
        )
        bad_report = PhaseBaselineReport(**report_kwargs(bad_receipts, {**ZERO_COUNTS, "PREVENTED": 23}))
        with self.assertRaisesRegex(ValueError, "openfailures identity-set mismatch"):
            _exit_gate.verify_openfailures_baseline(bad_report)


class PhaseLockSafetyTests(unittest.TestCase):
    def test_phase_lock_requires_both_repos_and_preserves_unrelated_uchg_logic(self):
        script = (REPO_ROOT / "tools/ssot-enforce/phase-lock.sh").read_text(encoding="utf-8")
        self.assertIn("require_both_repos", script)
        self.assertIn("require_non_agent_process", script)
        self.assertIn("UCHG_LIST=", script)
        self.assertIn("file_has_uchg", script)
        self.assertIn("LAST_APPLIED_COUNT", script)
        self.assertNotIn("$(apply_uchg_in", script)
        self.assertNotIn("find \"$dir\" -not -path", script)

        if platform.system() != "Windows":
            # Verify status explicitly reports MISSING when RightKit is absent.
            env = {**os.environ, "RIGHTKIT_ROOT": "/nonexistent-rightkit-path-for-test"}
            status_proc = subprocess.run(
                [str(REPO_ROOT / "tools/ssot-enforce/phase-lock.sh"), "status"],
                cwd=REPO_ROOT,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertIn("MISSING (/nonexistent-rightkit-path-for-test)", status_proc.stdout)

    def test_bash32_exit_trap_globals_succeed_and_clean_stage_dir(self):
        if platform.system() == "Windows":
            self.skipTest("POSIX /bin/bash EXIT trap test")
        script = (REPO_ROOT / "tools/ssot-enforce/phase-lock.sh").read_text(encoding="utf-8")
        # Confirm traps use global variables, never function-local variables that go unbound on return.
        self.assertIn("_TRANSITION_OK=0", script)
        self.assertIn("_PIN_OK=0", script)
        self.assertNotIn("local transition_ok", script)
        self.assertNotIn("local pin_ok", script)
        self.assertNotIn("local stage_dir", script)
        self.assertNotIn("local tmp_pair", script)

        def extract_fn(name: str) -> str:
            start = script.index(f"{name}() {{")
            depth = 0
            for idx in range(start, len(script)):
                if script[idx] == "{":
                    depth += 1
                elif script[idx] == "}":
                    depth -= 1
                    if depth == 0:
                        return script[start : idx + 1]
            raise AssertionError(f"unterminated function {name}")

        cleanup_transition_fn = extract_fn("cleanup_transition")
        cleanup_pin_rk_fn = extract_fn("cleanup_pin_rk")

        # Test LIVE extracted cleanup_transition on BOTH success and failure paths under /bin/bash.
        probe_ok = f"""
set -euo pipefail
_STAGE_DIR=""
_TRANSITION_OK=0
run_fn() {{
  _STAGE_DIR="$(mktemp -d "${{TMPDIR:-/tmp}}/ssot-trap-ok.XXXXXX")"
  _TRANSITION_OK=0
  {cleanup_transition_fn}
  trap cleanup_transition EXIT
  _TRANSITION_OK=1
  printf '%s' "$_STAGE_DIR"
}}
d="$(run_fn)"
test ! -e "$d"
"""
        res_ok = subprocess.run(["/bin/bash", "-c", probe_ok], capture_output=True, text=True, check=False)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

        with tempfile.TemporaryDirectory() as td:
            stage_marker = Path(td) / "stage_path.txt"
            probe_fail = f"""
set -euo pipefail
_STAGE_DIR=""
_TRANSITION_OK=0
run_fn() {{
  _STAGE_DIR="$(mktemp -d "{td}/stage-fail.XXXXXX")"
  printf '%s' "$_STAGE_DIR" > "{stage_marker}"
  _TRANSITION_OK=0
  {cleanup_transition_fn}
  trap cleanup_transition EXIT
  return 7
}}
run_fn
"""
            res_fail = subprocess.run(["/bin/bash", "-c", probe_fail], capture_output=True, text=True, check=False)
            self.assertEqual(res_fail.returncode, 7, res_fail.stdout + res_fail.stderr)
            self.assertIn("phase transition did not complete cleanly", res_fail.stderr)
            self.assertNotIn("unbound variable", res_fail.stderr)
            self.assertFalse(Path(stage_marker.read_text(encoding="utf-8")).exists())

            # Test LIVE extracted cleanup_pin_rk on failure path with previous lock restoration.
            fake_repo = Path(td) / "fake_rr"
            fake_repo.mkdir()
            subprocess.run(["git", "-C", str(fake_repo), "init", "-q"], check=True)
            subprocess.run(["git", "-C", str(fake_repo), "config", "user.name", "t"], check=True)
            subprocess.run(["git", "-C", str(fake_repo), "config", "user.email", "t@t"], check=True)
            subprocess.run(["git", "-C", str(fake_repo), "config", "commit.gpgsign", "false"], check=True)
            (fake_repo / "tracked.txt").write_text("orig\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(fake_repo), "add", "tracked.txt"], check=True)
            subprocess.run(["git", "-C", str(fake_repo), "commit", "-qm", "init"], check=True)
            pin_marker = Path(td) / "pin_tmp.txt"
            probe_pin_fail = f"""
set -euo pipefail
REPO_ROOT="{fake_repo}"
LOCK_FILE=".ssot-phase.lock.json"
_PIN_TMP_DIR=""
_PIN_HAD_PREV_LOCK=0
_PIN_OK=0
apply_uchg_in() {{ printf 'relocked:%s' "$2" > "{td}/relocked.txt"; }}
run_pin() {{
  _PIN_TMP_DIR="$(mktemp -d "{td}/pin-fail.XXXXXX")"
  printf '%s' "$_PIN_TMP_DIR" > "{pin_marker}"
  _PIN_HAD_PREV_LOCK=1
  printf '{{"phase":"PROD_FIX_ONLY"}}' > "$_PIN_TMP_DIR/prev.lock.json"
  printf 'tracked.txt\\n' > "$_PIN_TMP_DIR/prev.files"
  _PIN_OK=0
  {cleanup_pin_rk_fn}
  trap cleanup_pin_rk EXIT
  printf 'dirty\\n' > "$REPO_ROOT/tracked.txt"
  return 9
}}
run_pin
"""
            res_pin = subprocess.run(["/bin/bash", "-c", probe_pin_fail], capture_output=True, text=True, check=False)
            self.assertEqual(res_pin.returncode, 9, res_pin.stdout + res_pin.stderr)
            self.assertIn("pin-rk failed; rolling back", res_pin.stderr)
            self.assertNotIn("unbound variable", res_pin.stderr)
            self.assertEqual((fake_repo / "tracked.txt").read_text(encoding="utf-8"), "orig\n")
            self.assertEqual((fake_repo / ".ssot-phase.lock.json").read_text(encoding="utf-8"), '{"phase":"PROD_FIX_ONLY"}')
            self.assertTrue((Path(td) / "relocked.txt").is_file())
            self.assertFalse(Path(pin_marker.read_text(encoding="utf-8")).exists())

    def test_pin_scanner_rejects_gh_repo_clone_and_malformed_yaml_cleanly(self):
        with tempfile.TemporaryDirectory() as td:
            wf_gh = Path(td) / "gh-clone.yml"
            wf_gh.write_text(
                f"""jobs:
  ssot:
    steps:
      - uses: actions/checkout@abc
        with:
          repository: bogusyogi/rightkit
          ref: {RK_PIN}
      - run: gh repo clone bogusyogi/rightkit /tmp/rk
""",
                encoding="utf-8",
            )
            with self.assertRaisesRegex(ValueError, "unpinned|RightKit"):
                _exit_gate._extract_workflow_rightkit_refs(wf_gh)
            with self.assertRaisesRegex(ValueError, "unpinned|RightKit"):
                _exit_gate._extract_workflow_rightkit_refs(wf_gh, force_fallback=True)

            wf_bad = Path(td) / "bad.yml"
            wf_bad.write_text("jobs:\n  ssot: [\n    unclosed\n", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "invalid YAML|no literal"):
                _exit_gate._extract_workflow_rightkit_refs(wf_bad)

            # Verify CLI emits clean REFUSED: with exit 1 (no uncaught traceback) on malformed YAML.
            fake_rr = Path(td) / "rr"
            (fake_rr / ".github/workflows").mkdir(parents=True)
            (fake_rr / ".github/workflows/consolidated-gate-qualification.yml").write_text(
                "jobs:\n  ssot: [\n    unclosed\n", encoding="utf-8"
            )
            res = subprocess.run(
                [sys.executable, str(REPO_ROOT / "tools/ssot-enforce/verify_exit_gate.py"), "verify-pins", "--repo", str(fake_rr), "--rightkit", str(RIGHTKIT_ROOT)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            self.assertIn("REFUSED:", res.stderr)
            self.assertNotIn("Traceback", res.stderr)

    def test_pin_scanner_rejects_unpinned_rightkit_uses_and_non_dict_yaml_shapes(self):
        with tempfile.TemporaryDirectory() as td:
            for name, content, pattern in (
                (
                    "step-uses.yml",
                    f"jobs:\n  ssot:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n          repository: bogusyogi/rightkit\n          ref: {RK_PIN}\n      - uses: bogusyogi/rightkit/action@main\n",
                    "non-literal-SHA40",
                ),
                (
                    "job-uses.yml",
                    f"jobs:\n  reusable:\n    uses: bogusyogi/rightkit/.github/workflows/r22.yml@main\n",
                    "non-literal-SHA40",
                ),
                ("jobs-list.yml", "jobs: []\n", "YAML mapping"),
                ("jobs-empty.yml", "jobs:\n", "YAML mapping"),
                ("steps-int.yml", "jobs:\n  ssot:\n    steps: 5\n", "must be a list"),
            ):
                p = Path(td) / name
                p.write_text(content, encoding="utf-8")
                with self.assertRaisesRegex(ValueError, pattern):
                    _exit_gate._extract_workflow_rightkit_refs(p)
                if name in ("step-uses.yml", "job-uses.yml"):
                    with self.assertRaisesRegex(ValueError, pattern):
                        _exit_gate._extract_workflow_rightkit_refs(p, force_fallback=True)

    def test_verify_live_github_runs_requires_exact_workflow_path_event_and_repo(self):
        good_rk = json.dumps({
            "head_sha": RK_PAIR,
            "status": "completed",
            "conclusion": "success",
            "path": ".github/workflows/r22-qualification-proof.yml",
            "event": "workflow_dispatch",
            "head_repository": {"full_name": "bogusyogi/rightkit"},
        })
        fake_rr = json.dumps({
            "head_sha": COMMIT,
            "status": "completed",
            "conclusion": "success",
            "path": ".github/workflows/fake-consolidated-gate-qualification.yml",
            "event": "workflow_dispatch",
            "head_repository": {"full_name": "bogusyogi/rustright"},
        })
        with mock.patch.object(subprocess, "check_output", side_effect=[good_rk, fake_rr]):
            with self.assertRaisesRegex(ValueError, "workflow path"):
                _exit_gate.verify_live_github_runs(COMMIT, RK_PAIR, "111", "222")

        wrong_event_rr = json.dumps({
            "head_sha": COMMIT,
            "status": "completed",
            "conclusion": "success",
            "path": ".github/workflows/consolidated-gate-qualification.yml",
            "event": "push",
            "head_repository": {"full_name": "bogusyogi/rustright"},
        })
        with mock.patch.object(subprocess, "check_output", side_effect=[good_rk, wrong_event_rr]):
            with self.assertRaisesRegex(ValueError, "workflow_dispatch"):
                _exit_gate.verify_live_github_runs(COMMIT, RK_PAIR, "111", "222")

        fork_rr = json.dumps({
            "head_sha": COMMIT,
            "status": "completed",
            "conclusion": "success",
            "path": ".github/workflows/consolidated-gate-qualification.yml",
            "event": "workflow_dispatch",
            "head_repository": {"full_name": "attacker/rustright"},
        })
        with mock.patch.object(subprocess, "check_output", side_effect=[good_rk, fork_rr]):
            with self.assertRaisesRegex(ValueError, "head_repository"):
                _exit_gate.verify_live_github_runs(COMMIT, RK_PAIR, "111", "222")

        # GPT medium regression: GitHub response omitting head_repository must be rejected.
        missing_repo_rr = json.dumps({
            "head_sha": COMMIT,
            "status": "completed",
            "conclusion": "success",
            "path": ".github/workflows/consolidated-gate-qualification.yml",
            "event": "workflow_dispatch",
        })
        with mock.patch.object(subprocess, "check_output", side_effect=[good_rk, missing_repo_rr]):
            with self.assertRaisesRegex(ValueError, "missing head_repository"):
                _exit_gate.verify_live_github_runs(COMMIT, RK_PAIR, "111", "222")

    def test_phase_lock_dual_repo_rollback_and_required_expect_flags(self):
        if platform.system() == "Windows":
            self.skipTest("POSIX /bin/bash phase-lock test")
        script = (REPO_ROOT / "tools/ssot-enforce/phase-lock.sh").read_text(encoding="utf-8")
        self.assertIn("both --expect-rr <40-char-sha> and --expect-rk <40-char-sha> are required", script)
        self.assertIn("_TRANSITION_MUTATED=1", script)

        def extract_fn(name: str) -> str:
            start = script.index(f"{name}() {{")
            depth = 0
            for idx in range(start, len(script)):
                if script[idx] == "{":
                    depth += 1
                elif script[idx] == "}":
                    depth -= 1
                    if depth == 0:
                        return script[start : idx + 1]
            raise AssertionError(f"unterminated function {name}")

        cleanup_transition_fn = extract_fn("cleanup_transition")
        with tempfile.TemporaryDirectory() as td:
            rr = Path(td) / "rr"
            rk = Path(td) / "rk"
            rr.mkdir()
            rk.mkdir()
            (rr / ".ssot-phase.lock.json").write_text('{"phase":"TEST_ONLY","repo":"rr"}\n', encoding="utf-8")
            (rk / ".ssot-phase.lock.json").write_text('{"phase":"TEST_ONLY","repo":"rk"}\n', encoding="utf-8")
            probe = f"""
set -euo pipefail
REPO_ROOT="{rr}"
RIGHTKIT_ROOT="{rk}"
LOCK_FILE=".ssot-phase.lock.json"
UCHG_LIST=".ssot-phase.uchg.list"
_STAGE_DIR="$(mktemp -d "{td}/stage-dual.XXXXXX")"
_TRANSITION_OK=0
_TRANSITION_MUTATED=1
_PREV_RR_LOCK=1
_PREV_RK_LOCK=1
_PREV_RR_LIST=1
_PREV_RK_LIST=1
cp "$REPO_ROOT/$LOCK_FILE" "$_STAGE_DIR/prev-rr.lock.json"
cp "$RIGHTKIT_ROOT/$LOCK_FILE" "$_STAGE_DIR/prev-rk.lock.json"
printf 'a.go\\n' > "$_STAGE_DIR/prev-rr.uchg.list"
printf 'b.mjs\\n' > "$_STAGE_DIR/prev-rk.uchg.list"
clear_managed_uchg_in() {{ :; }}
apply_uchg_in() {{ printf 'reapplied:%s\\n' "$1" >> "{td}/reapplied.log"; }}
{cleanup_transition_fn}
trap cleanup_transition EXIT
printf '{{"phase":"BROKEN"}}' > "$REPO_ROOT/$LOCK_FILE"
rm -f "$RIGHTKIT_ROOT/$LOCK_FILE"
exit 11
"""
            res = subprocess.run(["/bin/bash", "-c", probe], capture_output=True, text=True, check=False)
            self.assertEqual(res.returncode, 11, res.stdout + res.stderr)
            self.assertIn("restoring both repositories' previous lock states", res.stderr)
            self.assertEqual((rr / ".ssot-phase.lock.json").read_text(encoding="utf-8"), '{"phase":"TEST_ONLY","repo":"rr"}\n')
            self.assertEqual((rk / ".ssot-phase.lock.json").read_text(encoding="utf-8"), '{"phase":"TEST_ONLY","repo":"rk"}\n')
            reapplied = (Path(td) / "reapplied.log").read_text(encoding="utf-8")
            self.assertIn(f"reapplied:{rr}", reapplied)
            self.assertIn(f"reapplied:{rk}", reapplied)

    def test_unrelated_uchg_flag_preserved_on_macos(self):
        if platform.system() != "Darwin":
            self.skipTest("macOS chflags uchg test")
        # Extract the EXACT live function definitions from phase-lock.sh (no duplicated copy!).
        script = (REPO_ROOT / "tools/ssot-enforce/phase-lock.sh").read_text(encoding="utf-8")

        def extract_fn(name: str) -> str:
            start = script.index(f"{name}() {{")
            depth = 0
            for idx in range(start, len(script)):
                if script[idx] == "{":
                    depth += 1
                elif script[idx] == "}":
                    depth -= 1
                    if depth == 0:
                        return script[start : idx + 1]
            raise AssertionError(f"unterminated function {name}")

        real_fns = "\n".join(extract_fn(n) for n in ("file_has_uchg", "clear_managed_uchg_in", "apply_uchg_in", "parse_expect_flags"))
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            (repo / "managed.txt").write_text("managed\n", encoding="utf-8")
            (repo / "prelocked.txt").write_text("prelocked\n", encoding="utf-8")
            (repo / "unrelated.txt").write_text("unrelated\n", encoding="utf-8")
            (repo / "zone.list").write_text("managed.txt\nprelocked.txt\n", encoding="utf-8")
            subprocess.run(["chflags", "uchg", str(repo / "prelocked.txt"), str(repo / "unrelated.txt")], check=True)
            try:
                helper = f"""
set -euo pipefail
LOCK_FILE=".ssot-phase.lock.json"
UCHG_LIST=".ssot-phase.uchg.list"
LAST_APPLIED_COUNT=0
require_non_agent_process() {{ :; }}
{real_fns}
apply_uchg_in "{repo}" "{repo}/zone.list"
test "$LAST_APPLIED_COUNT" = "1"
file_has_uchg "{repo}/managed.txt"
file_has_uchg "{repo}/prelocked.txt"
file_has_uchg "{repo}/unrelated.txt"
clear_managed_uchg_in "{repo}" rustright
! file_has_uchg "{repo}/managed.txt"
file_has_uchg "{repo}/prelocked.txt"
file_has_uchg "{repo}/unrelated.txt"
if ( parse_expect_flags --expect-rr ) 2>/dev/null; then exit 99; fi
"""
                res = subprocess.run(["bash", "-c", helper], capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            finally:
                subprocess.run(["chflags", "nouchg", str(repo / "prelocked.txt"), str(repo / "unrelated.txt")], check=False)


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
