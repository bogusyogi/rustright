#!/usr/bin/env python3
"""Typed contracts for the SSOT phase-enforcement tooling (pydantic>=2.10, Python 3.12+).

`contracts.py --export-schema` prints a JSON Schema bundle for every model.
"""

import argparse
import hashlib
import json
from typing import Annotated, Literal, Self, get_args

from pydantic import BaseModel, ConfigDict, Field, StrictBool, StrictInt, StringConstraints, model_validator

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
CURRENT_CLASSIFIER_VERSION = 2


class StrictModel(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)


def sha256_model(model: BaseModel) -> str:
    """Deterministic sha256 hex of a model: canonical (sorted, compact) JSON."""
    canonical = json.dumps(
        model.model_dump(mode="json"), sort_keys=True, separators=(",", ":"), ensure_ascii=True
    )
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


def _check_unique_sorted(label: str, items: tuple[str, ...], expected_len: int | None = None) -> None:
    if expected_len is not None and len(items) != expected_len:
        raise ValueError(f"{label} must contain exactly {expected_len} entries, got {len(items)}")
    if len(set(items)) != len(items):
        raise ValueError(f"{label} contains duplicate identities (LR19N-2 equal-count substitution forbidden)")
    if tuple(sorted(items)) != items:
        raise ValueError(f"{label} must be canonically sorted")


def _require_exact_int(label: str, value: object, expected: int | None = None, min_value: int | None = None) -> None:
    if type(value) is not int:
        raise ValueError(f"{label} must be an exact int (got {type(value).__name__}: {value!r})")
    if expected is not None and value != expected:
        raise ValueError(f"{label} must equal {expected}, got {value}")
    if min_value is not None and value < min_value:
        raise ValueError(f"{label} must be >= {min_value}, got {value}")


def _require_exact_bool(label: str, value: object, expected: bool | None = None) -> None:
    if type(value) is not bool:
        raise ValueError(f"{label} must be an exact bool (got {type(value).__name__}: {value!r})")
    if expected is not None and value is not expected:
        raise ValueError(f"{label} must be {expected}, got {value}")


class TreeSnapshot(StrictModel):
    repo_kind: RepoKind = "rustright"
    head_commit: Hex40
    prod_go_tree_sha: Hex64
    test_tree_sha: Hex64
    oracle_tree_sha: Hex64
    prod_file_count: StrictInt = Field(ge=0)
    test_file_count: StrictInt = Field(ge=0)
    oracle_file_count: StrictInt = Field(ge=0)


class PhaseLock(StrictModel):
    schema_version: Literal["rustright.ssot-phase-lock/1"] = "rustright.ssot-phase-lock/1"
    classifier_version: StrictInt = CURRENT_CLASSIFIER_VERSION
    repo_kind: RepoKind = "rustright"
    phase: PhaseName
    candidate_commit: Hex40
    locked_at_ist: NonEmpty
    snapshot: TreeSnapshot
    protected_globs: tuple[NonEmpty, ...]
    allowed_globs: tuple[NonEmpty, ...]

    @model_validator(mode="after")
    def _check_consistency(self) -> Self:
        if self.candidate_commit != self.snapshot.head_commit:
            raise ValueError(
                f"PhaseLock candidate_commit ({self.candidate_commit}) != snapshot.head_commit ({self.snapshot.head_commit})"
            )
        if self.repo_kind != self.snapshot.repo_kind:
            raise ValueError(
                f"PhaseLock repo_kind ({self.repo_kind}) != snapshot.repo_kind ({self.snapshot.repo_kind})"
            )
        if not self.protected_globs or not self.allowed_globs:
            raise ValueError("PhaseLock protected_globs and allowed_globs must be non-empty")
        return self


class StageEvidenceReceipt(StrictModel):
    record_id: RecordId
    test_id: NonEmpty
    test_file: NonEmpty
    candidate_commit: Hex40
    host_os: HostOS
    target_stage: StageName
    reached_stage: StageName
    good_control_passed: StrictBool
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
    exit_code: StrictInt
    accepted: StrictBool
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
        head_moved = b.head_commit != a.head_commit
        if self.accepted and (drifted or head_moved or self.reverted_files or self.violation_reasons):
            raise ValueError(
                "accepted must be False when HEAD moved, a forbidden zone drifted, files were reverted "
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
    counts: dict[EvidenceState, StrictInt]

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
    """Proves all RightKit PIN locations in RustRight agree and prepare_pair.py's 8 anchors hold."""

    rightkit_base_pin: Hex40
    workflow_pins: tuple[Hex40, ...]
    consumers_pin: Hex40
    readme_pin: Hex40
    rightkit_head_commit: Hex40
    head_matches_pin: StrictBool
    old_gate_anchor_intact: StrictBool

    @model_validator(mode="after")
    def _check_pins(self) -> Self:
        _require_exact_bool("old_gate_anchor_intact", self.old_gate_anchor_intact, True)
        if not self.workflow_pins:
            raise ValueError("workflow_pins must contain at least one RightKit checkout ref")
        all_pins = {self.rightkit_base_pin, self.consumers_pin, self.readme_pin, *self.workflow_pins}
        if len(all_pins) != 1:
            raise ValueError(
                f"RightKit base PIN mismatch across workflow {self.workflow_pins}, "
                f"run_consumers.py {self.consumers_pin}, README.md {self.readme_pin}, target {self.rightkit_base_pin}"
            )
        if self.head_matches_pin and self.rightkit_head_commit != self.rightkit_base_pin:
            raise ValueError("head_matches_pin is True but rightkit_head_commit != rightkit_base_pin")
        if not self.head_matches_pin and self.rightkit_head_commit == self.rightkit_base_pin:
            raise ValueError("head_matches_pin is False but rightkit_head_commit == rightkit_base_pin")
        return self


class TargetSuiteVerdict(StrictModel):
    """Requires all 56 unique TARGET-* cases passing on the exact candidate and suite digest."""

    candidate_commit: Hex40
    suite_digest: Hex64
    binding_sha256: Hex64
    total_cases: StrictInt
    passed: StrictInt
    failed: StrictInt
    blocked: StrictInt
    not_run: StrictInt
    verified_case_ids: tuple[NonEmpty, ...]
    results_sha256: Hex64

    @model_validator(mode="after")
    def _check_identities(self) -> Self:
        _require_exact_int("total_cases", self.total_cases, 56)
        _require_exact_int("passed", self.passed, 56)
        _require_exact_int("failed", self.failed, 0)
        _require_exact_int("blocked", self.blocked, 0)
        _require_exact_int("not_run", self.not_run, 0)
        _check_unique_sorted("verified_case_ids", self.verified_case_ids, 56)
        if not all(cid.startswith("TARGET-") for cid in self.verified_case_ids):
            raise ValueError("all verified_case_ids in TargetSuiteVerdict must be TARGET-* IDs")
        return self


class CombinedFindingsVerdict(StrictModel):
    """Requires exact 20 Go + 12 RightKit unique Linux finding probes and 292 unique matrix records."""

    candidate_commit: Hex40
    rightkit_pair_commit: Hex40
    go_exit: StrictInt
    total_probes: StrictInt
    go_probes_passed: StrictInt
    rightkit_probes_passed: StrictInt
    failed_probes: StrictInt
    missing_probes: StrictInt
    skipped_probes: StrictInt
    unmapped_probes: tuple[str, ...] = ()
    matrix_records: StrictInt
    verified_go_probe_keys: tuple[NonEmpty, ...]
    verified_rightkit_probe_keys: tuple[NonEmpty, ...]
    results_sha256: Hex64

    @model_validator(mode="after")
    def _check_probes(self) -> Self:
        _require_exact_int("go_exit", self.go_exit, 0)
        _require_exact_int("total_probes", self.total_probes, 32)
        _require_exact_int("go_probes_passed", self.go_probes_passed, 20)
        _require_exact_int("rightkit_probes_passed", self.rightkit_probes_passed, 12)
        _require_exact_int("failed_probes", self.failed_probes, 0)
        _require_exact_int("missing_probes", self.missing_probes, 0)
        _require_exact_int("skipped_probes", self.skipped_probes, 0)
        _require_exact_int("matrix_records", self.matrix_records, 292)
        if self.unmapped_probes:
            raise ValueError(f"unmapped finding probes are forbidden: {self.unmapped_probes}")
        _check_unique_sorted("verified_go_probe_keys", self.verified_go_probe_keys, 20)
        _check_unique_sorted("verified_rightkit_probe_keys", self.verified_rightkit_probe_keys, 12)
        if not all(k.startswith("gate/e2e:") for k in self.verified_go_probe_keys):
            raise ValueError("verified_go_probe_keys must all start with 'gate/e2e:'")
        if any(k.startswith("gate/e2e:") for k in self.verified_rightkit_probe_keys):
            raise ValueError("verified_rightkit_probe_keys must not contain 'gate/e2e:' entries")
        return self


class CoordinatedQualificationVerdict(StrictModel):
    """Requires verify_pack.py --qualify --check-evidence + exact unique required case IDs passing."""

    candidate_commit: Hex40
    rightkit_pair_commit: Hex40
    suite_digest: Hex64
    platform: Literal["linux/x86_64", "macos/arm64", "windows/x86_64"]
    structural_status: Literal["pass"]
    requested_platforms_passed: StrictBool
    full_qualification: StrictBool = False
    source_binding_verified: StrictBool
    distribution_consumption_verified: StrictBool
    custom_target_binding: StrictBool
    source_records: StrictInt
    behavior_groups: StrictInt
    case_count: StrictInt
    implemented_cases: StrictInt
    required_entries_total: StrictInt
    required_entries_passed: StrictInt
    required_entries_non_passing: StrictInt
    verified_required_case_ids: tuple[NonEmpty, ...]
    error_count: StrictInt
    qualification_json_sha256: Hex64
    coordinated_results_sha256: Hex64

    @model_validator(mode="after")
    def _check_required_entries(self) -> Self:
        _require_exact_bool("requested_platforms_passed", self.requested_platforms_passed, True)
        _require_exact_bool("source_binding_verified", self.source_binding_verified, True)
        _require_exact_bool("distribution_consumption_verified", self.distribution_consumption_verified, True)
        _require_exact_bool("custom_target_binding", self.custom_target_binding, False)
        _require_exact_int("source_records", self.source_records, 292)
        _require_exact_int("behavior_groups", self.behavior_groups, 53)
        _require_exact_int("case_count", self.case_count, 701)
        _require_exact_int("implemented_cases", self.implemented_cases, min_value=697)
        _require_exact_int("required_entries_total", self.required_entries_total, min_value=686)
        _require_exact_int("required_entries_passed", self.required_entries_passed, min_value=686)
        _require_exact_int("required_entries_non_passing", self.required_entries_non_passing, 0)
        _require_exact_int("error_count", self.error_count, 0)
        if self.required_entries_passed != self.required_entries_total:
            raise ValueError(
                f"required_entries_passed ({self.required_entries_passed}) != "
                f"required_entries_total ({self.required_entries_total})"
            )
        _check_unique_sorted(
            "verified_required_case_ids", self.verified_required_case_ids, self.required_entries_total
        )
        return self


class CIJoinExitReceipt(StrictModel):
    """Pydantic exit gate executed inside consolidated-gate-qualification.yml acceptance join job."""

    schema_version: Literal["rustright.ssot-ci-join-exit/1"] = "rustright.ssot-ci-join-exit/1"
    verified_at_ist: NonEmpty
    linux_loop: StrictBool
    candidate_commit: Hex40
    rightkit_base_pin: Hex40
    rightkit_pair_commit: Hex40
    suite_digest: Hex64
    openfailures_prevented: StrictInt
    openfailures_total: StrictInt
    verified_openfailure_keys: tuple[NonEmpty, ...]
    pin_alignment: PinAlignmentVerdict
    target_suite: TargetSuiteVerdict
    findings_suite: CombinedFindingsVerdict
    coordinated_qualification: CoordinatedQualificationVerdict

    @model_validator(mode="after")
    def _check_cross_artifact_identity(self) -> Self:
        _require_exact_int("openfailures_prevented", self.openfailures_prevented, 23)
        _require_exact_int("openfailures_total", self.openfailures_total, 23)
        _check_unique_sorted("verified_openfailure_keys", self.verified_openfailure_keys, 23)
        if not self.linux_loop and not self.coordinated_qualification.full_qualification:
            raise ValueError("non-linux-loop release join requires coordinated_qualification.full_qualification=True")
        if not self.pin_alignment.head_matches_pin:
            raise ValueError("CI join requires RightKit checkout HEAD to equal rightkit_base_pin")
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


class FullExitGateReceipt(StrictModel):
    """The single authoritative SSOT Linux-loop exit verdict combining live CI + all 4 inventories."""

    schema_version: Literal["rustright.ssot-full-exit/1"] = "rustright.ssot-full-exit/1"
    verified_at_ist: NonEmpty
    linux_loop: StrictBool = True
    candidate_commit: Hex40
    rightkit_base_pin: Hex40
    rightkit_pair_commit: Hex40
    suite_digest: Hex64
    github_rightkit_run_id: NonEmpty
    github_rustright_run_id: NonEmpty
    openfailures_prevented: StrictInt
    openfailures_total: StrictInt
    verified_openfailure_keys: tuple[NonEmpty, ...]
    pin_alignment: PinAlignmentVerdict
    target_suite: TargetSuiteVerdict
    findings_suite: CombinedFindingsVerdict
    coordinated_qualification: CoordinatedQualificationVerdict

    @model_validator(mode="after")
    def _check_cross_artifact_identity(self) -> Self:
        _require_exact_int("openfailures_prevented", self.openfailures_prevented, 23)
        _require_exact_int("openfailures_total", self.openfailures_total, 23)
        _check_unique_sorted("verified_openfailure_keys", self.verified_openfailure_keys, 23)
        if not self.linux_loop and not self.coordinated_qualification.full_qualification:
            raise ValueError("non-linux-loop exit requires coordinated_qualification.full_qualification=True")
        if not self.pin_alignment.head_matches_pin:
            raise ValueError("FullExitGateReceipt requires RightKit checkout HEAD to equal rightkit_base_pin")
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
    CIJoinExitReceipt,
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
