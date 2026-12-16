#!/usr/bin/env python3
"""Typed contracts for the SSOT phase-enforcement tooling (pydantic>=2.10, Python 3.12+).

`contracts.py --export-schema` prints a JSON Schema bundle for every model.
"""

import argparse
import hashlib
import json
from typing import Annotated, Literal, Self, get_args

from pydantic import BaseModel, ConfigDict, Field, StringConstraints, model_validator

PhaseName = Literal["TEST_ONLY", "PROD_FIX_ONLY"]
RepoKind = Literal["rustright", "rightkit"]
StageName = Literal[
    "preflight",
    "plan",
    "compile",
    "cache_reuse",
    "test",
    "packaging_admission",
    "installed_qa",
    "publication_admission",
    "ci_dispatch",
    "diagnostics",
    "lifecycle",
    "workflow_sync",
]
EvidenceState = Literal["UNIMPLEMENTED", "BLOCKED", "INVALID_STAGE", "REPRODUCED", "PREVENTED"]
WorkerKind = Literal["claude-haiku", "claude-sonnet", "codex", "pi-savant"]
HostOS = Literal["linux", "macos", "windows"]

Hex40 = Annotated[str, StringConstraints(pattern=r"^[0-9a-f]{40}$")]
Hex64 = Annotated[str, StringConstraints(pattern=r"^[0-9a-f]{64}$")]
RecordId = Annotated[str, StringConstraints(pattern=r"^(L\d+|LR[A-Za-z0-9-]+|S[0-9.]+-[0-9]+)$")]
NonEmpty = Annotated[str, StringConstraints(min_length=1)]

_VERDICTS = ("REPRODUCED", "PREVENTED")


class StrictModel(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)


def sha256_model(model: BaseModel) -> str:
    """Deterministic sha256 hex of a model: canonical (sorted, compact) JSON."""
    canonical = json.dumps(
        model.model_dump(mode="json"), sort_keys=True, separators=(",", ":"), ensure_ascii=True
    )
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


class TreeSnapshot(StrictModel):
    repo_kind: RepoKind = "rustright"
    head_commit: Hex40
    prod_go_tree_sha: Hex64
    test_tree_sha: Hex64
    oracle_tree_sha: Hex64
    prod_file_count: int = Field(ge=0)
    test_file_count: int = Field(ge=0)
    oracle_file_count: int = Field(ge=0)


class PhaseLock(StrictModel):
    schema_version: Literal["rustright.ssot-phase-lock/1"] = "rustright.ssot-phase-lock/1"
    repo_kind: RepoKind = "rustright"
    phase: PhaseName
    candidate_commit: Hex40
    locked_at_ist: str
    snapshot: TreeSnapshot
    protected_globs: tuple[str, ...]
    allowed_globs: tuple[str, ...]


class StageEvidenceReceipt(StrictModel):
    record_id: RecordId
    test_id: NonEmpty
    test_file: NonEmpty
    candidate_commit: Hex40
    host_os: HostOS
    target_stage: StageName
    reached_stage: StageName
    good_control_passed: bool
    expected_behavior: NonEmpty
    observed_outcome: Literal["pass", "fail", "skip", "blocked", "timeout"]
    observed_diagnostic: str
    inherited_from: str | None = None
    state: EvidenceState
    raw_log_sha256: Hex64

    @model_validator(mode="after")
    def _check_state(self) -> Self:
        verdict = self.state in _VERDICTS
        if self.inherited_from is not None and verdict:
            raise ValueError("inherited verdicts are forbidden")
        if self.reached_stage != self.target_stage and verdict:
            raise ValueError("reached_stage != target_stage requires state INVALID_STAGE")
        if self.observed_outcome == "skip" and verdict:
            raise ValueError("a skip is BLOCKED, never REPRODUCED/PREVENTED")
        if self.state == "PREVENTED" and not (
            self.observed_outcome == "pass" and self.good_control_passed
        ):
            raise ValueError("PREVENTED requires outcome 'pass' and a passing good control")
        if self.state == "REPRODUCED" and not (
            self.observed_outcome == "fail"
            and self.good_control_passed
            and self.reached_stage == self.target_stage
        ):
            raise ValueError(
                "REPRODUCED requires outcome 'fail', a passing good control and the target stage"
            )
        if self.state == "BLOCKED" and self.observed_outcome not in ("skip", "blocked", "timeout"):
            raise ValueError("BLOCKED requires outcome skip, blocked or timeout")
        if self.state == "INVALID_STAGE" and not (
            self.reached_stage != self.target_stage or not self.good_control_passed
        ):
            raise ValueError("INVALID_STAGE requires a stage mismatch or a failed good control")
        return self


class WorkerRunReceipt(StrictModel):
    schema_version: Literal["rustright.ssot-worker-run/1"] = "rustright.ssot-worker-run/1"
    repo_kind: RepoKind = "rustright"
    run_id: str
    started_at_ist: str
    finished_at_ist: str
    worker: WorkerKind
    phase: PhaseName
    before: TreeSnapshot
    after: TreeSnapshot
    allowed_globs: tuple[str, ...]
    changed_files: tuple[str, ...]
    reverted_files: tuple[str, ...]
    exit_code: int
    accepted: bool
    violation_reasons: tuple[str, ...] = ()

    @model_validator(mode="after")
    def _check_accepted(self) -> Self:
        b, a = self.before, self.after
        if self.phase == "TEST_ONLY":
            drifted = (
                b.prod_go_tree_sha != a.prod_go_tree_sha
                or b.oracle_tree_sha != a.oracle_tree_sha
            )
        else:
            drifted = (
                b.test_tree_sha != a.test_tree_sha or b.oracle_tree_sha != a.oracle_tree_sha
            )
        if self.accepted and (drifted or self.reverted_files or self.violation_reasons):
            raise ValueError(
                "accepted must be False when a forbidden zone drifted, files were reverted "
                "or violations were recorded"
            )
        return self


class PhaseBaselineReport(StrictModel):
    schema_version: Literal["rustright.ssot-phase-baseline/1"] = "rustright.ssot-phase-baseline/1"
    generated_at_ist: str
    phase: PhaseName
    candidate_commit: Hex40
    host_os: HostOS
    snapshot: TreeSnapshot
    receipts: tuple[StageEvidenceReceipt, ...]
    counts: dict[EvidenceState, int]

    @model_validator(mode="after")
    def _check_receipts(self) -> Self:
        keys = [(r.record_id, r.test_id) for r in self.receipts]
        if len(keys) != len(set(keys)):
            raise ValueError("duplicate (record_id, test_id) receipts")
        bad_commits = [r.test_id for r in self.receipts if r.candidate_commit != self.candidate_commit]
        if bad_commits:
            raise ValueError(f"receipt candidate_commit mismatch for {bad_commits}")
        expected = dict.fromkeys(get_args(EvidenceState), 0)
        for r in self.receipts:
            expected[r.state] += 1
        if self.counts != expected:
            raise ValueError(f"counts {self.counts} do not equal receipt tally {expected}")
        return self


class PinAlignmentVerdict(StrictModel):
    """Proves RustRight's 3 RightKit PIN locations match and prepare_pair.py can bind cleanly."""

    rightkit_base_pin: Hex40
    workflow_pin: Hex40
    consumers_pin: Hex40
    readme_pin: Hex40
    old_gate_anchor_intact: Literal[True]

    @model_validator(mode="after")
    def _check_pins(self) -> Self:
        if len({self.rightkit_base_pin, self.workflow_pin, self.consumers_pin, self.readme_pin}) != 1:
            raise ValueError(
                "RightKit base PIN mismatch across workflow, run_consumers.py, README.md, or target commit"
            )
        return self


class TargetSuiteVerdict(StrictModel):
    """Requires 56/56 real executed target acceptance cases on the exact candidate and suite digest."""

    candidate_commit: Hex40
    suite_digest: Hex64
    binding_sha256: Hex64
    total_cases: Literal[56]
    passed: Literal[56]
    failed: Literal[0]
    blocked: Literal[0]
    not_run: Literal[0]
    results_sha256: Hex64


class CombinedFindingsVerdict(StrictModel):
    """Requires 32/32 Linux finding probes (20 Go + 12 RightKit) on the exact matched pair."""

    candidate_commit: Hex40
    rightkit_pair_commit: Hex40
    go_exit: Literal[0]
    total_probes: Literal[32]
    go_probes_passed: Literal[20]
    rightkit_probes_passed: Literal[12]
    failed_probes: Literal[0]
    missing_probes: Literal[0]
    skipped_probes: Literal[0]
    unmapped_probes: tuple[str, ...] = ()
    matrix_records: Literal[292]
    results_sha256: Hex64

    @model_validator(mode="after")
    def _check_unmapped(self) -> Self:
        if self.unmapped_probes:
            raise ValueError(f"unmapped finding probes are forbidden: {self.unmapped_probes}")
        return self


class CoordinatedQualificationVerdict(StrictModel):
    """Requires verify_pack.py --qualify --check-evidence + coordinated run_acceptance.py passing."""

    candidate_commit: Hex40
    rightkit_pair_commit: Hex40
    suite_digest: Hex64
    platform: Literal["linux/x86_64", "macos/arm64", "windows/x86_64"]
    structural_status: Literal["pass"]
    requested_platforms_passed: Literal[True]
    source_binding_verified: Literal[True]
    distribution_consumption_verified: Literal[True]
    custom_target_binding: Literal[False]
    source_records: Literal[292]
    behavior_groups: Literal[53]
    case_count: Literal[701]
    implemented_cases: int = Field(ge=697)
    required_entries_total: int = Field(ge=686)
    required_entries_passed: int = Field(ge=686)
    required_entries_non_passing: Literal[0]
    error_count: Literal[0]
    qualification_json_sha256: Hex64
    coordinated_results_sha256: Hex64

    @model_validator(mode="after")
    def _check_required_entries(self) -> Self:
        if self.required_entries_passed != self.required_entries_total:
            raise ValueError(
                f"required_entries_passed ({self.required_entries_passed}) != "
                f"required_entries_total ({self.required_entries_total})"
            )
        return self


class FullExitGateReceipt(StrictModel):
    """The single authoritative SSOT Linux-loop exit verdict. Cannot pass on partial subsets."""

    schema_version: Literal["rustright.ssot-full-exit/1"] = "rustright.ssot-full-exit/1"
    verified_at_ist: NonEmpty
    candidate_commit: Hex40
    rightkit_base_pin: Hex40
    rightkit_pair_commit: Hex40
    suite_digest: Hex64
    github_rightkit_run_id: NonEmpty
    github_rustright_run_id: NonEmpty
    openfailures_prevented: Literal[23]
    openfailures_total: Literal[23]
    pin_alignment: PinAlignmentVerdict
    target_suite: TargetSuiteVerdict
    findings_suite: CombinedFindingsVerdict
    coordinated_qualification: CoordinatedQualificationVerdict

    @model_validator(mode="after")
    def _check_cross_artifact_identity(self) -> Self:
        if self.pin_alignment.rightkit_base_pin != self.rightkit_base_pin:
            raise ValueError("pin_alignment.rightkit_base_pin differs from receipt rightkit_base_pin")
        for label, sub_commit in (
            ("target_suite", self.target_suite.candidate_commit),
            ("findings_suite", self.findings_suite.candidate_commit),
            ("coordinated_qualification", self.coordinated_qualification.candidate_commit),
        ):
            if sub_commit != self.candidate_commit:
                raise ValueError(f"{label}.candidate_commit ({sub_commit}) != {self.candidate_commit}")
        for label, sub_digest in (
            ("target_suite", self.target_suite.suite_digest),
            ("coordinated_qualification", self.coordinated_qualification.suite_digest),
        ):
            if sub_digest != self.suite_digest:
                raise ValueError(f"{label}.suite_digest ({sub_digest}) != {self.suite_digest}")
        for label, sub_pair in (
            ("findings_suite", self.findings_suite.rightkit_pair_commit),
            ("coordinated_qualification", self.coordinated_qualification.rightkit_pair_commit),
        ):
            if sub_pair != self.rightkit_pair_commit:
                raise ValueError(f"{label}.rightkit_pair_commit ({sub_pair}) != {self.rightkit_pair_commit}")
        return self


MODELS: tuple[type[BaseModel], ...] = (
    TreeSnapshot,
    PhaseLock,
    StageEvidenceReceipt,
    WorkerRunReceipt,
    PhaseBaselineReport,
    PinAlignmentVerdict,
    TargetSuiteVerdict,
    CombinedFindingsVerdict,
    CoordinatedQualificationVerdict,
    FullExitGateReceipt,
)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--export-schema", action="store_true", required=True)
    parser.parse_args()
    bundle = {m.__name__: m.model_json_schema() for m in MODELS}
    print(json.dumps(bundle, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
