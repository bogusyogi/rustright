#!/usr/bin/env python3
"""Baseline the open-failure Go finding tests as SSOT stage-evidence receipts.

Runs `go test -json -tags=openfailure` for the finding tests in qualification-gate/src (or parses
an existing `--go-jsonl` file without running Go), maps each test to its record receipt(s), and
writes baseline.json, go-openfailure.jsonl, baseline-summary.md and go-test.jsonl into --out-dir.
Never writes inside the repository.
"""

import argparse
import hashlib
import importlib.util
import json
import os
import platform
import re
import subprocess
import sys
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import get_args


def _sibling(name: str):
    """Load a module from this directory by path (the directory name has a hyphen, so no package import).

    Registered in sys.modules first so enforce_phase's own `from contracts import ...` reuses it.
    """
    path = Path(__file__).resolve().parent / f"{name}.py"
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


_contracts = _sibling("contracts")
_enforce = _sibling("enforce_phase")
EvidenceState = _contracts.EvidenceState
PhaseBaselineReport = _contracts.PhaseBaselineReport
StageEvidenceReceipt = _contracts.StageEvidenceReceipt
IST = _enforce.IST
REPO_ROOT = _enforce.REPO_ROOT
compute_snapshot = _enforce.compute_snapshot
now_ist = _enforce.now_ist

SRC_DIR = "qualification-gate/src"
E2E_DIR = "qualification-gate/src/e2e"
GO_TIMEOUT = "20m"
DEFAULT_OUT_ROOT = Path("/Volumes/D/scratch/rustright-ssot-runs")
DIAGNOSTIC_LIMIT = 4000
HOST_OS = {"Darwin": "macos", "Linux": "linux", "Windows": "windows"}
PHASE = "TEST_ONLY"


@dataclass(frozen=True)
class Finding:
    record_id: str
    test_id: str
    test_file: str
    target_stage: str
    expected_behavior: str
    expected_repro_regex: str  # matches only the intended target defect assertion in the failure output


def F(
    record_id: str, test_id: str, file_name: str, target_stage: str, expected: str, expected_repro_regex: str
) -> Finding:
    return Finding(record_id, test_id, f"{E2E_DIR}/{file_name}", target_stage, expected, expected_repro_regex)


# One entry per receipt. TestL87L197... and TestL202L213... each yield two receipts.
FINDINGS: tuple[Finding, ...] = (
    F("LR17A-6", "TestAnnexLR17A6FindingSpellingsOfAPathDependencyOrMemberListOrProfileTheStandardReadsDifferently",
      "ssot2_annex_a_finding_test.go", "preflight",
      "Spellings of a path dependency, member list or profile are read the same way.",
      r"spelling\(s\) are read differently"),
    F("L144", "TestL144TheQualificationWorkflowKeepsAGoBuildCacheOfItsOwn",
      "ssot2_ci_finding_test.go", "workflow_sync",
      "The qualification workflow uses the shared Go build cache, not one of its own.",
      r"turns Go's cache off and no actions/cache"),
    F("L129", "TestL129TheFailureOfAGeneratorThatWroteElsewhereNamesTheDeclaredOutputPath",
      "ssot2_compile_finding_test.go", "diagnostics",
      "A generator that wrote elsewhere is named with its declared output path.",
      r"does not name the declared output path"),
    F("L28", "TestL28TheGateRecordsTheMachinesCPULoadWithEveryJob",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "Every job records the machine's CPU load.",
      r"holds no CPU load of the machine"),
    F("L87", "TestL87L197AJobSaysWhereItsElapsedTimeWentAndStatesWhatItCannotAttribute",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "A job says where its elapsed time went and states what it cannot attribute.",
      r"does not divide its elapsed time|unattributed time .* is not what"),
    F("L197", "TestL87L197AJobSaysWhereItsElapsedTimeWentAndStatesWhatItCannotAttribute",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "A job says where its elapsed time went and states what it cannot attribute.",
      r"does not divide its elapsed time|unattributed time .* is not what"),
    F("L111", "TestL111TheGateStatusATextPersonReadsSaysARunningRecordIsUnreadable",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "The gate status text says when a running record is unreadable.",
      r"does not say its record is unreadable"),
    F("L202", "TestL202L213AnInterruptedJobNamesTheStepThatWasRunningAndKeepsItsLastOutput",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "An interrupted job names the step that was running and keeps its last output.",
      r"interrupted job's result does not name the step"),
    F("L213", "TestL202L213AnInterruptedJobNamesTheStepThatWasRunningAndKeepsItsLastOutput",
      "ssot2_diagnostics_finding_test.go", "diagnostics",
      "An interrupted job names the step that was running and keeps its last output.",
      r"interrupted job's result does not name the step"),
    F("L203", "TestL203FindingACancelledWaiterIsToldItWaitedForTheWorkspaceRetentionLock",
      "ssot2_lifecycle_finding_test.go", "lifecycle",
      "A cancelled waiter is told it waited for the workspace retention lock.",
      r"FINDING L203:"),
    F("L98", "TestL98FindingACancelledRunRecordsWhoAskedForTheCancel",
      "ssot2_lifecycle_finding_test.go", "lifecycle",
      "A cancelled run records who asked for the cancel.",
      r"FINDING L98:"),
    F("L96", "TestL96FindingAJobsResultSeparatesItsNecessaryQueueWaitFromReadyButIdleTime",
      "ssot2_lifecycle_finding_test.go", "lifecycle",
      "A job's result separates necessary queue wait from ready-but-idle time.",
      r"FINDING L96:"),
    F("L112", "TestL112FindingAJobCancelledWhileQueuedCarriesHowLongItWaited",
      "ssot2_lifecycle_finding_test.go", "lifecycle",
      "A job cancelled while queued carries how long it waited.",
      r"FINDING L112:"),
    F("L48", "TestL48AWorkspaceWhoseTestsAreAllForAnotherSystemIsNotAPass",
      "ssot2_native_a_finding_test.go", "test",
      "A workspace whose tests are all for another system is not a pass.",
      r"workspace with no test for .* was accepted|not refused by name"),
    F("L6", "TestL6AnInvalidFlagAndAStaleGeneratedStepListAreRefusedTogetherInOneAnswer",
      "ssot2_preflight_a_finding_test.go", "preflight",
      "An invalid flag and a stale generated step list are refused together in one answer.",
      r"a wrong flag and a stale step list in one request"),
    F("L105", "TestL105AMissingProgramAndAFailingCheckAreNamedInOneAnswer",
      "ssot2_preflight_a_finding_test.go", "preflight",
      "A missing program and a failing check are named in one answer.",
      r"a missing program and a failing check in one request"),
    F("L155", "TestL155AMissingHostLibraryIsReportedAsTheMachinesBeforeAnyNativeWorkIsScheduled",
      "ssot2_preflight_b_finding_test.go", "preflight",
      "A missing host library is reported as the machine's before any native work is scheduled.",
      r"native work was scheduled and run|missing host library ends as the outcome"),
    F("L175", "TestL175ANodeWrappedCargoCannotCleanTheBuildFolderOrCompileIntoAFolderOfItsOwn",
      "ssot2_preflight_b_finding_test.go", "compile",
      "A Node-wrapped cargo cannot clean the build folder or compile into a folder of its own.",
      r"cargo clean.*ran before anything refused|made a build folder outside"),
    F("L187", "TestL187APackageStepThatMakesNoArchiveIsNotCreditedWithAStaleOneFromAnEarlierRun",
      "ssot2_release_finding_test.go", "packaging_admission",
      "A package step that makes no archive is not credited with a stale one from an earlier run.",
      r"stale archive was credited to a step that made none"),
    F("L121", "TestL121ABuildScriptNamingDotGitRefsTagsByPathRunsAgainOnlyWhenTheRefsChange",
      "ssot2_replay_a_finding_test.go", "cache_reuse",
      "A build script naming .git refs as tags by path runs again only when the refs change.",
      r"compile without lease: core_lib|an edit to app alone:"),
    F("L121", "TestL121ANewTagOnAnUnchangedCommitBuildsAgainWhatStampsTheTag",
      "ssot2_replay_a_finding_test.go", "cache_reuse",
      "A new tag on an unchanged commit builds again what stamps the tag.",
      r"new tag on the same commit was answered from what was built before|after the tag the build says"),
    F("L191", "TestL191AWorkflowWhoseChainOfJobLimitsPassesSixtyMinutesIsRefusedBeforeAnythingRuns",
      "ssot2_replay_b_finding_test.go", "ci_dispatch",
      "A workflow whose chain of job limits passes sixty minutes is refused before anything runs.",
      r"workflow whose critical path is 80 minutes was started"),
    F("L71", "TestL71PerCratePlansWithRealGateStandardCompileSharedCrateOnce",
      "ssot_l71_openfailure_test.go", "plan",
      "Per-crate plans with the real gate-standard are admitted and compile the shared crate once.",
      r"L71 real gate-standard refused valid per-crate plan|compiled by the per-crate plans"),
)

GO_TEST_NAMES: tuple[str, ...] = tuple(dict.fromkeys(f.test_id for f in FINDINGS))


@dataclass
class TestRun:
    terminal: str | None = None  # "pass" | "fail" | "skip" for the top-level test
    output: list[str] = field(default_factory=list)
    raw: list[str] = field(default_factory=list)


def go_command() -> list[str]:
    pattern = "^(" + "|".join(GO_TEST_NAMES) + ")$"
    return [
        "go", "test", "-count=1", f"-timeout={GO_TIMEOUT}", "-json", "-tags=openfailure",
        "-run", pattern, "./e2e",
    ]


def _toolchain_version(bin_dir: Path) -> tuple[int, ...]:
    """Version key from a rustup toolchain directory name such as `1.100.0-aarch64-apple-darwin`."""
    return tuple(int(part) for part in bin_dir.parent.name.split("-", 1)[0].split(".") if part.isdigit())


def go_env() -> dict[str, str]:
    """Environment for `go test`: the newest rustup 1.100.x bin directory goes first on PATH when installed."""
    env = dict(os.environ)
    toolchains = [path for path in Path.home().glob(".rustup/toolchains/1.100.*/bin") if path.is_dir()]
    if toolchains:
        newest = str(max(toolchains, key=_toolchain_version))
        entries = env.get("PATH", "").split(os.pathsep)
        if entries[0] != newest:
            env["PATH"] = os.pathsep.join([newest, *entries])
    return env


def parse_go_json(lines: list[str]) -> dict[str, TestRun]:
    """Group `go test -json` events by top-level test name (subtests fold into their parent)."""
    runs: dict[str, TestRun] = {}
    for line in lines:
        text = line.strip()
        if not text.startswith("{"):
            continue
        try:
            event = json.loads(text)
        except json.JSONDecodeError:
            continue
        name = event.get("Test")
        if not name:
            continue
        root = name.split("/", 1)[0]
        run = runs.setdefault(root, TestRun())
        run.raw.append(text)
        action = event.get("Action")
        if action == "output":
            run.output.append(event.get("Output", ""))
        elif name == root and action in ("pass", "fail", "skip"):
            run.terminal = action
    return runs


def receipt_for(finding: Finding, run: TestRun | None, commit: str, host_os: str) -> StageEvidenceReceipt:
    run = run or TestRun()
    output = "".join(run.output)
    terminal = run.terminal
    reached, good = finding.target_stage, True
    outcome = terminal or "timeout"

    if terminal == "fail" and not re.search(finding.expected_repro_regex, output):
        # Failed, but not on the intended target assertion (local identity or good arm): result is untrustworthy.
        reached = "plan" if finding.target_stage == "preflight" else "preflight"
        good, state = False, "INVALID_STAGE"
    elif terminal == "fail":
        state = "REPRODUCED"
    elif terminal == "pass":
        state = "PREVENTED"
    elif terminal == "skip":
        state, good = "BLOCKED", False  # good control not demonstrated
    else:
        state, good = "BLOCKED", False  # no terminal event: timed out or never ran

    return StageEvidenceReceipt(
        record_id=finding.record_id,
        test_id=finding.test_id,
        test_file=finding.test_file,
        candidate_commit=commit,
        host_os=host_os,
        target_stage=finding.target_stage,
        reached_stage=reached,
        good_control_passed=good,
        expected_behavior=finding.expected_behavior,
        observed_outcome=outcome,
        observed_diagnostic=output.strip()[-DIAGNOSTIC_LIMIT:] or "no test output",
        inherited_from=None,
        state=state,
        raw_log_sha256=hashlib.sha256("\n".join(run.raw).encode("utf-8")).hexdigest(),
    )


def summary_markdown(report: PhaseBaselineReport, go_exit: int | None) -> str:
    counts = ", ".join(f"{state}={n}" for state, n in report.counts.items())
    go_status = "not run (--go-jsonl)" if go_exit is None else str(go_exit)
    lines = [
        "# SSOT open-failure baseline",
        "",
        f"- Generated: {report.generated_at_ist}",
        f"- Candidate commit: `{report.candidate_commit}`",
        f"- Host OS: {report.host_os}",
        f"- Go exit code: {go_status}",
        f"- Counts: {counts}",
        "",
        "| Record | Test | Target | Reached | State | Outcome | Good control |",
        "|---|---|---|---|---|---|---|",
    ]
    for r in report.receipts:
        lines.append(
            f"| {r.record_id} | `{r.test_id}` | {r.target_stage} | {r.reached_stage} | "
            f"{r.state} | {r.observed_outcome} | {r.good_control_passed} |"
        )
    return "\n".join(lines) + "\n"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--go-jsonl", type=Path, help="parse this existing `go test -json` file; do not run Go")
    parser.add_argument("--out-dir", type=Path,
                        help="default: /Volumes/D/scratch/rustright-ssot-runs/baseline-<timestamp>")
    args = parser.parse_args(argv)

    repo = REPO_ROOT
    stamp = datetime.now(IST).strftime("%Y%m%d-%H%M%S")
    out = (args.out_dir or DEFAULT_OUT_ROOT / f"baseline-{stamp}").resolve()
    if out == repo or repo in out.parents:
        print(f"refusing to write inside the repository: {out}", file=sys.stderr)
        return 2
    host_os = HOST_OS.get(platform.system())
    if host_os is None:
        print(f"unsupported host: {platform.system()}", file=sys.stderr)
        return 2

    before = compute_snapshot(repo)
    go_exit: int | None = None
    raw_go: str | None = None
    if args.go_jsonl:
        raw_go = args.go_jsonl.read_text(encoding="utf-8")
    else:
        try:
            proc = subprocess.run(
                go_command(), cwd=repo / SRC_DIR, capture_output=True, text=True, check=False, env=go_env(),
            )
        except FileNotFoundError as exc:
            print(f"go not found: {exc}", file=sys.stderr)
            return 2
        go_exit, raw_go = proc.returncode, proc.stdout
    after = compute_snapshot(repo)
    if after != before:
        print("repository changed while the finding tests ran; nothing written", file=sys.stderr)
        return 3

    runs = parse_go_json(raw_go.splitlines())
    receipts = tuple(receipt_for(f, runs.get(f.test_id), before.head_commit, host_os) for f in FINDINGS)
    counts: dict[EvidenceState, int] = dict.fromkeys(get_args(EvidenceState), 0)
    for receipt in receipts:
        counts[receipt.state] += 1
    report = PhaseBaselineReport(
        generated_at_ist=now_ist(),
        phase=PHASE,
        candidate_commit=before.head_commit,
        host_os=host_os,
        snapshot=before,
        receipts=receipts,
        counts=counts,
    )

    out.mkdir(parents=True, exist_ok=True)
    (out / "baseline.json").write_text(report.model_dump_json(indent=2) + "\n", encoding="utf-8")
    (out / "go-openfailure.jsonl").write_text(
        "".join(r.model_dump_json() + "\n" for r in receipts), encoding="utf-8"
    )
    (out / "baseline-summary.md").write_text(summary_markdown(report, go_exit), encoding="utf-8")
    if not args.go_jsonl:
        (out / "go-test.jsonl").write_text(raw_go or "", encoding="utf-8")

    print(json.dumps({
        "out_dir": str(out),
        "candidate_commit": before.head_commit,
        "generated_at_ist": report.generated_at_ist,
        "go_exit_code": go_exit,
        "receipts": len(receipts),
        "counts": counts,
    }, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
