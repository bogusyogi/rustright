#!/usr/bin/env python3
"""Authoritative Pydantic verifier for full SSOT Linux-loop exit (Python 3.12+, pydantic>=2.10).

Rejects partial subsets (such as 23/23 Go receipts alone or verify_pack.py hash checks alone).
Requires exact cross-artifact commit, suite_digest, and RightKit pair parity across:
  1. 23/23 PREVENTED Go open-failure receipts (PhaseBaselineReport)
  2. 3-way RightKit base PIN parity + prepare_pair.py OLD_GATE anchor (PinAlignmentVerdict)
  3. 56/56 executed target acceptance cases (TargetSuiteVerdict)
  4. 32/32 executed Linux finding probes: 20 Go + 12 RightKit (CombinedFindingsVerdict)
  5. 686+/686+ required coordinated SSOT acceptance entries + verify_pack.py --qualify (CoordinatedQualificationVerdict)
"""

import argparse
import hashlib
import json
import re
import sys
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo

sys.path.insert(0, str(Path(__file__).resolve().parent))
from contracts import (  # noqa: E402
    CombinedFindingsVerdict,
    CoordinatedQualificationVerdict,
    FullExitGateReceipt,
    PhaseBaselineReport,
    PinAlignmentVerdict,
    TargetSuiteVerdict,
)
from enforce_phase import DEFAULT_RIGHTKIT_ROOT, REPO_ROOT, verify_rightkit_pins  # noqa: E402

IST = ZoneInfo("Asia/Kolkata")


def now_ist() -> str:
    return datetime.now(IST).strftime("%Y-%m-%d %H:%M IST")


def file_sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def read_json(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def live_suite_digest(repo_root: Path) -> str:
    lock = read_json(repo_root / "acceptance/ssot/manifest-lock.json")
    return lock["suite_digest"]


def extract_pins(repo_root: Path) -> tuple[str, str, str]:
    wf = (repo_root / ".github/workflows/consolidated-gate-qualification.yml").read_text(encoding="utf-8")
    m_wf = re.search(r"repository:\s*bogusyogi/rightkit\s+ref:\s*([0-9a-f]{40})", wf)
    if not m_wf:
        raise ValueError("Could not parse RightKit ref from consolidated-gate-qualification.yml")

    rc = (repo_root / "acceptance/ssot/consumers/run_consumers.py").read_text(encoding="utf-8")
    m_rc = re.search(r"^PIN\s*=\s*['\"]([0-9a-f]{40})['\"]", rc, re.MULTILINE)
    if not m_rc:
        raise ValueError("Could not parse PIN from acceptance/ssot/consumers/run_consumers.py")

    rm = (repo_root / "acceptance/ssot/README.md").read_text(encoding="utf-8")
    m_rm = re.search(r"RightKit checkout at `([0-9a-f]{40})`", rm)
    if not m_rm:
        raise ValueError("Could not parse RightKit baseline SHA from acceptance/ssot/README.md")

    return m_wf.group(1), m_rc.group(1), m_rm.group(1)


def build_pin_verdict(repo_root: Path, rightkit_root: Path, expected_pin: str | None = None) -> PinAlignmentVerdict:
    wf_pin, rc_pin, rm_pin = extract_pins(repo_root)
    target_pin = expected_pin or rc_pin
    if not rightkit_root.is_dir():
        raise ValueError(f"RightKit checkout directory missing: {rightkit_root}")
    anchor_ok = len(verify_rightkit_pins(rightkit_root)) == 0
    return PinAlignmentVerdict(
        rightkit_base_pin=target_pin,
        workflow_pin=wf_pin,
        consumers_pin=rc_pin,
        readme_pin=rm_pin,
        old_gate_anchor_intact=anchor_ok,  # type: ignore[arg-type]
    )


def build_target_verdict(results_path: Path, expected_suite_digest: str | None = None) -> TargetSuiteVerdict:
    data = read_json(results_path)
    counts = data.get("counts", {})
    suite_digest = data.get("suite_digest", "")
    if expected_suite_digest is not None and suite_digest != expected_suite_digest:
        raise ValueError(f"target suite_digest {suite_digest} != live manifest-lock {expected_suite_digest}")
    rows = data.get("results", [])
    row_pass = sum(1 for r in rows if isinstance(r, dict) and r.get("status") == "pass")
    row_fail = sum(1 for r in rows if isinstance(r, dict) and r.get("status") == "fail")
    row_blocked = sum(1 for r in rows if isinstance(r, dict) and r.get("status") == "blocked")
    row_not_run = sum(1 for r in rows if isinstance(r, dict) and r.get("status") == "not_run")
    if (row_pass, row_fail, row_blocked, row_not_run) != (
        counts.get("pass"),
        counts.get("fail"),
        counts.get("blocked"),
        counts.get("not_run"),
    ):
        raise ValueError("target counts summary disagrees with individual row statuses")
    return TargetSuiteVerdict(
        candidate_commit=data.get("candidate", {}).get("commit", ""),
        suite_digest=suite_digest,
        binding_sha256=data.get("binding_sha256", ""),
        total_cases=len(rows),
        passed=row_pass,
        failed=row_fail,
        blocked=row_blocked,
        not_run=row_not_run,
        results_sha256=file_sha256(results_path),
    )


def build_findings_verdict(results_path: Path) -> CombinedFindingsVerdict:
    data = read_json(results_path)
    summary = data.get("summary", {})
    tests = data.get("tests", [])
    matrix = data.get("matrix", [])
    go_pass = sum(1 for t in tests if str(t.get("key", "")).startswith("gate/e2e:") and t.get("state") == "pass")
    rk_pass = sum(1 for t in tests if not str(t.get("key", "")).startswith("gate/e2e:") and t.get("state") == "pass")
    failed = sum(1 for t in tests if t.get("state") == "fail")
    missing = sum(1 for t in tests if t.get("state") == "missing")
    skipped = sum(1 for t in tests if t.get("state") == "skip")
    return CombinedFindingsVerdict(
        candidate_commit=summary.get("revision", ""),
        rightkit_pair_commit=summary.get("pair", ""),
        go_exit=summary.get("goExit", -1),
        total_probes=len(tests),
        go_probes_passed=go_pass,
        rightkit_probes_passed=rk_pass,
        failed_probes=failed,
        missing_probes=missing,
        skipped_probes=skipped,
        unmapped_probes=tuple(summary.get("unmapped", ())),
        matrix_records=len(matrix),
        results_sha256=file_sha256(results_path),
    )


def build_coordinated_verdict(
    qualification_path: Path,
    coordinated_path: Path,
    catalogue_path: Path,
    platform: str = "linux/x86_64",
) -> CoordinatedQualificationVerdict:
    qual = read_json(qualification_path)
    coord = read_json(coordinated_path)
    catalogue = read_json(catalogue_path)

    os_name = platform.split("/")[0]
    terminal = {row["case_id"]: row for row in coord.get("results", [])}
    req_total = 0
    req_pass = 0
    req_non_pass = 0
    for case in catalogue.get("cases", []):
        if case.get("execution_kind") == "documentary" or case.get("required_for_current_delivery") is False:
            continue
        applies = case.get("platforms", [])
        norm_applies = ["macos" if p == "darwin" else p for p in applies]
        if applies and os_name not in norm_applies and not (os_name == "windows" and "windows-interactive" in applies):
            continue
        req_total += 1
        row = terminal.get(case["id"])
        if row and row.get("status") == "pass" and case.get("implementation", {}).get("status") == "implemented":
            req_pass += 1
        else:
            req_non_pass += 1

    cand = coord.get("candidate", {})
    return CoordinatedQualificationVerdict(
        candidate_commit=cand.get("commit", ""),
        rightkit_pair_commit=cand.get("rightkit_commit", ""),
        suite_digest=qual.get("suite_digest", ""),
        platform=platform,  # type: ignore[arg-type]
        structural_status=qual.get("structural_status", "fail"),
        requested_platforms_passed=qual.get("requested_platforms_passed", False),
        source_binding_verified=cand.get("source_binding_verified", False),
        distribution_consumption_verified=cand.get("distribution_consumption_verified", False),
        custom_target_binding=cand.get("custom_target_binding", True),
        source_records=qual.get("source_records", 0),
        behavior_groups=qual.get("behavior_groups", 0),
        case_count=qual.get("case_count", 0),
        implemented_cases=qual.get("implemented_cases", 0),
        required_entries_total=req_total,
        required_entries_passed=req_pass,
        required_entries_non_passing=req_non_pass,  # type: ignore[arg-type]
        error_count=qual.get("error_count", -1),
        qualification_json_sha256=file_sha256(qualification_path),
        coordinated_results_sha256=file_sha256(coordinated_path),
    )


def verify_live_ci_and_pair(
    repo_root: Path,
    rightkit_root: Path,
    candidate_commit: str,
    rightkit_base_pin: str,
    rightkit_pair_commit: str,
    rightkit_run_id: str,
    rustright_run_id: str,
    evidence_zip: Path,
    platform: str,
) -> dict:
    """Independently verify live GitHub Actions run states, deterministic prepare_pair.py SHA,
    and run verify_pack.py --qualify --check-evidence against the evidence ZIP directly."""
    import subprocess
    import tempfile

    # 1. Verify prepare_pair.py reproduces the exact rightkit_pair_commit from rightkit_base_pin + candidate_commit.
    with tempfile.TemporaryDirectory(prefix="verify-pair-", dir="/Volumes/D/scratch/rustright-ssot-runs") as td:
        td_path = Path(td)
        base_clone = td_path / "base"
        base_clone.mkdir()
        subprocess.run(["git", "-C", str(base_clone), "init", "-q"], check=True)
        subprocess.run(["git", "-C", str(base_clone), "fetch", "-q", "--depth=1", str(rightkit_root), rightkit_base_pin], check=True)
        subprocess.run(["git", "-C", str(base_clone), "checkout", "-q", "--detach", "FETCH_HEAD"], check=True)
        out = subprocess.check_output(
            [sys.executable, str(repo_root / "acceptance/ssot/consumers/prepare_pair.py"), str(base_clone), str(td_path / "pair")],
            cwd=repo_root,
            text=True,
        )
        pair_info = json.loads(out)
        if pair_info.get("engine") != candidate_commit or pair_info.get("rightkit") != rightkit_pair_commit:
            raise ValueError(
                f"prepare_pair.py produced engine={pair_info.get('engine')} pair={pair_info.get('rightkit')}, "
                f"expected engine={candidate_commit} pair={rightkit_pair_commit}"
            )

    # 2. Query live GitHub Actions runs via gh api so local run IDs cannot be fabricated.
    for slug, run_id, expected_sha, expected_wf in (
        ("bogusyogi/rightkit", rightkit_run_id, rightkit_pair_commit, "r22-qualification-proof.yml"),
        ("bogusyogi/rustright", rustright_run_id, candidate_commit, "consolidated-gate-qualification.yml"),
    ):
        if not re.fullmatch(r"\d+", run_id):
            raise ValueError(f"GitHub run id must be numeric: {run_id!r}")
        gh_raw = subprocess.check_output(["gh", "api", f"repos/{slug}/actions/runs/{run_id}"], text=True)
        gh_run = json.loads(gh_raw)
        if gh_run.get("head_sha") != expected_sha:
            raise ValueError(f"{slug} run {run_id} head_sha {gh_run.get('head_sha')} != {expected_sha}")
        if gh_run.get("status") != "completed" or gh_run.get("conclusion") != "success":
            raise ValueError(f"{slug} run {run_id} is {gh_run.get('status')}/{gh_run.get('conclusion')}, require completed/success")
        if not str(gh_run.get("path", "")).endswith(expected_wf):
            raise ValueError(f"{slug} run {run_id} workflow path {gh_run.get('path')} != {expected_wf}")

    # 3. Re-execute verify_pack.py --qualify --check-evidence directly on the exported evidence ZIP!
    vp = subprocess.run(
        [
            sys.executable,
            str(repo_root / "acceptance/ssot/tools/verify_pack.py"),
            "--json",
            "--qualify",
            "--check-evidence",
            "--platform",
            platform,
            "--candidate-commit",
            candidate_commit,
            "--results",
            str(evidence_zip),
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if vp.returncode != 0:
        raise ValueError(f"Live verify_pack.py --qualify --check-evidence failed (rc={vp.returncode}): {vp.stdout or vp.stderr}")
    return json.loads(vp.stdout)


def cmd_verify_pins(args: argparse.Namespace) -> int:
    verdict = build_pin_verdict(Path(args.repo).resolve(), Path(args.rightkit).resolve(), args.expected_pin)
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_target(args: argparse.Namespace) -> int:
    repo = Path(args.repo).resolve()
    verdict = build_target_verdict(Path(args.results).resolve(), live_suite_digest(repo))
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_findings(args: argparse.Namespace) -> int:
    verdict = build_findings_verdict(Path(args.results).resolve())
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_full_exit(args: argparse.Namespace) -> int:
    repo = Path(args.repo).resolve()
    rk = Path(args.rightkit).resolve()
    expected_digest = live_suite_digest(repo)

    baseline = PhaseBaselineReport.model_validate_json(Path(args.openfailures_json).read_text(encoding="utf-8"))
    pins = build_pin_verdict(repo, rk)
    target = build_target_verdict(Path(args.target_results).resolve(), expected_digest)
    findings = build_findings_verdict(Path(args.findings_results).resolve())
    evidence_zip = Path(args.evidence_zip).resolve()
    live_qual = verify_live_ci_and_pair(
        repo,
        rk,
        baseline.candidate_commit,
        pins.rightkit_base_pin,
        findings.rightkit_pair_commit,
        args.rightkit_run_id,
        args.rustright_run_id,
        evidence_zip,
        args.platform,
    )
    live_qual_path = evidence_zip.parent / "verified-qualification.json"
    live_qual_path.write_text(json.dumps(live_qual, indent=2) + "\n", encoding="utf-8")
    coord = build_coordinated_verdict(
        live_qual_path,
        Path(args.coordinated_results).resolve(),
        repo / "acceptance/ssot/catalogue/requirements.json",
        args.platform,
    )

    receipt = FullExitGateReceipt(
        verified_at_ist=now_ist(),
        candidate_commit=baseline.candidate_commit,
        rightkit_base_pin=pins.rightkit_base_pin,
        rightkit_pair_commit=findings.rightkit_pair_commit,
        suite_digest=expected_digest,
        github_rightkit_run_id=args.rightkit_run_id,
        github_rustright_run_id=args.rustright_run_id,
        openfailures_prevented=baseline.counts.get("PREVENTED", 0),  # type: ignore[arg-type]
        openfailures_total=len(baseline.receipts),  # type: ignore[arg-type]
        pin_alignment=pins,
        target_suite=target,
        findings_suite=findings,
        coordinated_qualification=coord,
    )
    payload = receipt.model_dump_json(indent=2) + "\n"
    if args.out:
        out_path = Path(args.out).resolve()
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(payload, encoding="utf-8")
    print(payload, end="")
    return 0


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="command", required=True)

    s = sub.add_parser("verify-pins")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--rightkit", default=str(DEFAULT_RIGHTKIT_ROOT))
    s.add_argument("--expected-pin")
    s.set_defaults(func=cmd_verify_pins)

    s = sub.add_parser("verify-target")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--results", required=True)
    s.set_defaults(func=cmd_verify_target)

    s = sub.add_parser("verify-findings")
    s.add_argument("--results", required=True)
    s.set_defaults(func=cmd_verify_findings)

    s = sub.add_parser("verify-full-exit")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--rightkit", default=str(DEFAULT_RIGHTKIT_ROOT))
    s.add_argument("--openfailures-json", required=True)
    s.add_argument("--target-results", required=True)
    s.add_argument("--findings-results", required=True)
    s.add_argument("--evidence-zip", required=True, help="Exported ssot-evidence.zip verified live via verify_pack.py --qualify --check-evidence")
    s.add_argument("--coordinated-results", required=True)
    s.add_argument("--rightkit-run-id", required=True)
    s.add_argument("--rustright-run-id", required=True)
    s.add_argument("--platform", default="linux/x86_64")
    s.add_argument("--out")
    s.set_defaults(func=cmd_verify_full_exit)
    return p


def main() -> int:
    args = build_parser().parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
