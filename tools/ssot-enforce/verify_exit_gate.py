#!/usr/bin/env python3
"""Authoritative Pydantic verifier for full SSOT Linux-loop exit (Python 3.12+, pydantic>=2.10).

Enforces exact, unique identity-set equality (LR19N-2) across all 4 evidence inventories:
  1. 23 exact Go open-failure (record_id, test_id) receipts (audit_openfailures.FINDINGS)
  2. 56 exact TARGET-* case IDs (acceptance/ssot/catalogue/requirements.json)
  3. 32 exact Linux finding probes (20 Go + 12 RightKit) + 292 exact SSOT matrix records & bindings
  4. 701 catalogue cases / 686+ platform-required case IDs (run_acceptance.py + verify_pack.py --qualify)
Plus structural YAML RightKit PIN alignment across all workflow/consumer/README refs and OLD_GATE anchors.
"""

import argparse
import hashlib
import json
import re
import subprocess
import sys
import tempfile
import zipfile
from datetime import datetime, timedelta, timezone
from pathlib import Path

from pydantic import ValidationError

sys.path.insert(0, str(Path(__file__).resolve().parent))
import audit_openfailures  # noqa: E402
from contracts import (  # noqa: E402
    CIJoinExitReceipt,
    CombinedFindingsVerdict,
    CoordinatedQualificationVerdict,
    FullExitGateReceipt,
    PhaseBaselineReport,
    PinAlignmentVerdict,
    TargetSuiteVerdict,
)
from enforce_phase import (  # noqa: E402
    DEFAULT_RIGHTKIT_ROOT,
    INTERNAL_LOCK_FILES,
    REPO_ROOT,
    dirty_map,
    git,
    verify_rightkit_pins,
)

IST = timezone(timedelta(hours=5, minutes=30), "IST")
FINDING_FILE_RE = re.compile(r"^gate-ssot-r\d+-.+?-findings?\.test\.mjs$")
HEX40_RE = re.compile(r"^[0-9a-f]{40}$")
RIGHTKIT_UNPINNED_FETCH_RE = re.compile(
    r"(?:\bgit\s+(?:clone|fetch|ls-remote)\b|\bgh\s+repo\s+clone\b)[^\n]*rightkit"
    r"|\b(?:curl|wget)\b[^\n]*(?:bogusyogi/rightkit|rightkit\.git)",
    re.IGNORECASE,
)
RIGHTKIT_RUN_REF_RE = re.compile(r"(?:bogusyogi/rightkit|rightkit\.git)", re.IGNORECASE)


def now_ist() -> str:
    return datetime.now(IST).strftime("%Y-%m-%d %H:%M IST")


def file_sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def read_json(path: Path) -> dict:
    obj = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(obj, dict):
        raise ValueError(f"Expected JSON object in {path}")
    return obj


def live_suite_digest(repo_root: Path) -> str:
    lock = read_json(repo_root / "acceptance/ssot/manifest-lock.json")
    digest = lock.get("suite_digest")
    if not isinstance(digest, str) or not re.fullmatch(r"^[0-9a-f]{64}$", digest):
        raise ValueError("manifest-lock.json missing valid 64-hex suite_digest")
    return digest


def _exact_int(name: str, value: object) -> int:
    if type(value) is not int:
        raise ValueError(f"{name} must be an exact int (got {type(value).__name__}: {value!r})")
    return value


def _exact_bool(name: str, value: object) -> bool:
    if type(value) is not bool:
        raise ValueError(f"{name} must be an exact bool (got {type(value).__name__}: {value!r})")
    return value


def _exact_str(name: str, value: object) -> str:
    if type(value) is not str:
        raise ValueError(f"{name} must be a str (got {type(value).__name__}: {value!r})")
    return value


def _normalize_platform(plat: object) -> str:
    if not isinstance(plat, dict):
        raise ValueError(f"coordinated report platform must be an object (got {type(plat).__name__})")
    raw_os = str(plat.get("os", "")).strip().lower()
    raw_arch = str(plat.get("arch", "")).strip().lower()
    os_map = {"darwin": "macos", "macos": "macos", "linux": "linux", "windows": "windows", "win32": "windows"}
    arch_map = {"x86_64": "x86_64", "amd64": "x86_64", "arm64": "arm64", "aarch64": "arm64"}
    norm_os = os_map.get(raw_os)
    norm_arch = arch_map.get(raw_arch)
    if not norm_os or not norm_arch:
        raise ValueError(f"unrecognized coordinated report platform: {plat!r}")
    return f"{norm_os}/{norm_arch}"


# ---------------------------------------------------------------- canonical expected identity sets

def expected_openfailure_keys() -> set[str]:
    keys = {f"{f.record_id}:{f.test_id}" for f in audit_openfailures.FINDINGS}
    if len(keys) != 23:
        raise ValueError(f"Expected 23 unique openfailure specs, found {len(keys)}")
    return keys


def expected_target_case_ids(repo_root: Path) -> set[str]:
    cat = read_json(repo_root / "acceptance/ssot/catalogue/requirements.json")
    ids = {
        c["id"]
        for c in cat.get("cases", [])
        if isinstance(c, dict) and str(c.get("implementation", {}).get("file", "")).startswith("target/")
    }
    if len(ids) != 56 or not all(cid.startswith("TARGET-") for cid in ids):
        raise ValueError(f"Expected 56 TARGET-* cases in catalogue, found {len(ids)}")
    return ids


def expected_finding_bindings(rightkit_root: Path) -> dict[str, set[str]]:
    """Derive exact per-record Linux finding probe bindings directly from RightKit's tracker source
    (same rules as acceptance/run-findings.mjs lines 26-45) so probe swaps across records fail closed."""
    docs = rightkit_root / "docs/gate-acceptance"
    ledger = (docs / "README.md").read_text(encoding="utf-8")
    data = read_json(docs / "tracker-data.json")
    all_hosts = ["linux", "windows", "macos"]

    def _cited(kind: str, url: str, name: str) -> list[dict]:
        if kind == "caught":
            return []
        if kind in ("RR", "RE"):
            f = re.sub(r"#L\d+$", "", re.sub(r"^[0-9a-f]{40}/", "", url.split("/blob/", 1)[1]))
            inner = (
                f.split("/qualification-gate/src/", 1)[1]
                if "/qualification-gate/src/" in f
                else re.sub(r"^qualification-gate/src/", "", f)
            )
            pkg = "testkit" if f.startswith("testkit/") else "/".join(["gate", *inner.split("/")[:-1]])
            hosts = (
                ["windows"]
                if f.endswith("_windows_test.go")
                else (["linux", "macos"] if f.endswith("_unix_test.go") else all_hosts)
            )
            return [{"kind": "engine", "file": f, "key": f"{pkg}:{name}", "hosts": hosts}]
        f = url[6:]
        if name == "nativeJourney":
            return [{"kind": "packaged", "file": f, "key": f"{f}:{name}", "hosts": ["windows", "macos"]}]
        names = [name.replace("${host}", h) for h in ("windows", "macos")] if "${host}" in name else [name]
        return [{"kind": "rightkit", "file": f, "key": f"{f}:{title}", "hosts": ["linux"]} for title in names]

    def _named(t: dict) -> dict:
        f = str(t["file"])
        test_name = str(t["test"])
        if t.get("repo") == "rustright":
            inner = re.sub(r"^qualification-gate/src/", "", f)
            pkg = "testkit" if f.startswith("testkit/") else "/".join(["gate", *inner.split("/")[:-1]])
            hosts = (
                ["windows"]
                if f.endswith("_windows_test.go")
                else (["linux", "macos"] if f.endswith("_unix_test.go") else all_hosts)
            )
            return {"kind": "engine", "file": f, "key": f"{pkg}:{test_name}", "hosts": hosts}
        if test_name == "nativeJourney":
            return {"kind": "packaged", "file": f, "key": f"{f}:{test_name}", "hosts": ["windows", "macos"]}
        return {
            "kind": "rightkit",
            "file": f,
            "key": f"{f}:{test_name}",
            "hosts": list(t.get("hosts") or ["linux"]),
        }

    rows_map = data.get("rows", {})
    numbered: list[dict] = []
    for line in ledger.splitlines():
        if not line.startswith("| L"):
            continue
        parts = [s.strip() for s in line.split("|")]
        rid, proof = parts[1], parts[6]
        tests: list[dict] = []
        for m in re.finditer(r' \[(RR|RE|RK|caught)\]\((\S+) "([^"]+)"\)', proof):
            tests.extend(_cited(m.group(1), m.group(2), m.group(3)))
        more = rows_map.get(rid, {})
        have = {t["key"] for t in tests}
        for nt in (_named(x) for x in more.get("tests", [])):
            if nt["key"] not in have:
                tests.append(nt)
                have.add(nt["key"])
        numbered.append({"id": rid, "tests": tests})

    by_id = {r["id"]: r for r in numbered}
    extra: list[dict] = []
    for a in data.get("annex", []):
        tests = [_named(x) for x in a.get("tests", [])]
        for sid in a.get("same_as", []):
            if sid in by_id:
                tests.extend(t for t in by_id[sid]["tests"] if t["kind"] != "fault")
        dedup = list({t["key"]: t for t in tests}.values())
        extra.append({"id": a["id"], "tests": dedup})

    bindings: dict[str, set[str]] = {}
    for row in numbered + extra:
        keys = {
            t["key"]
            for t in row["tests"]
            if "finding" in (t.get("file") or "") and "linux" in t["hosts"]
        }
        if row["id"] == "L154":
            keys.add("managed:L154")
        bindings[row["id"]] = keys
    if len(bindings) != 292:
        raise ValueError(f"Expected 292 tracker bindings under {docs}, found {len(bindings)}")
    return bindings


def expected_finding_identities(repo_root: Path, rightkit_root: Path) -> tuple[set[str], set[str], set[str], dict[str, set[str]]]:
    go_dir = repo_root / "qualification-gate/src/e2e"
    go_keys: set[str] = set()
    for f in sorted(go_dir.glob("*_finding_test.go")):
        for m in re.finditer(r"^func (Test\w+)\(", f.read_text(encoding="utf-8"), re.MULTILINE):
            go_keys.add("gate/e2e:" + m.group(1))
    if len(go_keys) != 20:
        raise ValueError(f"Expected 20 Go finding probes under {go_dir}, found {len(go_keys)}")

    hosted_dir = rightkit_root / "scripts/ci/hosted"
    if not hosted_dir.is_dir():
        raise ValueError(f"RightKit hosted probes directory missing: {hosted_dir}")
    rk_keys: set[str] = {"managed:L154"}
    for f in sorted(hosted_dir.iterdir()):
        if not f.is_file() or not FINDING_FILE_RE.fullmatch(f.name):
            continue
        if "-windows-" in f.name or "-macos-" in f.name:
            continue
        rel = f.relative_to(rightkit_root).as_posix()
        for m in re.finditer(r'^test\("([^"]+)"', f.read_text(encoding="utf-8"), re.MULTILINE):
            rk_keys.add(f"{rel}:{m.group(1)}")
    if len(rk_keys) != 12:
        raise ValueError(f"Expected 12 RightKit Linux finding probes under {hosted_dir}, found {len(rk_keys)}")

    cat = read_json(repo_root / "acceptance/ssot/catalogue/requirements.json")
    record_ids = {r["id"] for r in cat.get("records", []) if isinstance(r, dict) and isinstance(r.get("id"), str)}
    if len(record_ids) != 292:
        raise ValueError(f"Expected 292 SSOT records in catalogue, found {len(record_ids)}")

    bindings = expected_finding_bindings(rightkit_root)
    if set(bindings.keys()) != record_ids:
        raise ValueError("RightKit tracker binding record IDs differ from RustRight 292-record catalogue")
    bound_union = set().union(*bindings.values())
    if bound_union != (go_keys | rk_keys):
        raise ValueError(
            f"Tracker probe binding union differs from live 32 probes: "
            f"missing={sorted((go_keys | rk_keys) - bound_union)[:5]} extra={sorted(bound_union - (go_keys | rk_keys))[:5]}"
        )

    return go_keys, rk_keys, record_ids, bindings


def expected_coordinated_identities(catalogue: dict, platform: str) -> tuple[set[str], set[str]]:
    os_name = platform.split("/")[0]
    all_ids: set[str] = set()
    required_ids: set[str] = set()
    for case in catalogue.get("cases", []):
        cid = case["id"]
        all_ids.add(cid)
        if case.get("execution_kind") == "documentary" or case.get("required_for_current_delivery") is False:
            continue
        applies = case.get("platforms", [])
        norm_applies = ["macos" if p == "darwin" else p for p in applies]
        if applies and os_name not in norm_applies and not (os_name == "windows" and "windows-interactive" in applies):
            continue
        required_ids.add(cid)
    return all_ids, required_ids


# ---------------------------------------------------------------- pin alignment (structural YAML)

def _check_rightkit_uses(wf_path: Path, loc: str, uses_val: object, refs: list[str]) -> None:
    if not isinstance(uses_val, str):
        return
    cleaned = uses_val.strip()
    if "bogusyogi/rightkit" not in cleaned.lower():
        return
    if "${{" in cleaned or "@" not in cleaned:
        raise ValueError(f"{wf_path}: {loc} uses unpinned/dynamic RightKit reference {cleaned!r}")
    ref = cleaned.rsplit("@", 1)[1].strip()
    if not HEX40_RE.fullmatch(ref):
        raise ValueError(f"{wf_path}: {loc} uses RightKit with non-literal-SHA40 ref {ref!r}")
    refs.append(ref)


def _extract_workflow_rightkit_refs(wf_path: Path, force_fallback: bool = False) -> tuple[str, ...]:
    text = wf_path.read_text(encoding="utf-8")
    if RIGHTKIT_UNPINNED_FETCH_RE.search(text):
        raise ValueError(f"{wf_path}: unpinned clone/fetch/download of RightKit in workflow is forbidden")

    refs: list[str] = []
    yaml_mod = None
    if not force_fallback:
        try:
            import yaml as yaml_mod  # type: ignore[import-untyped]
        except ImportError:
            yaml_mod = None

    if yaml_mod is not None:
        try:
            doc = yaml_mod.load(text, Loader=yaml_mod.SafeLoader)
        except yaml_mod.YAMLError as exc:
            raise ValueError(f"{wf_path}: invalid YAML: {exc}") from exc
        if not isinstance(doc, dict):
            raise ValueError(f"{wf_path}: workflow root must be a YAML mapping")
        jobs = doc.get("jobs")
        if not isinstance(jobs, dict):
            raise ValueError(f"{wf_path}: workflow 'jobs' must be a YAML mapping")
        for job_name, job in jobs.items():
            if not isinstance(job, dict):
                raise ValueError(f"{wf_path}: job {job_name!r} must be a YAML mapping")
            _check_rightkit_uses(wf_path, f"job {job_name}", job.get("uses"), refs)
            steps = job.get("steps")
            if steps is None:
                continue
            if not isinstance(steps, list):
                raise ValueError(f"{wf_path}: job {job_name} 'steps' must be a list")
            for idx, step in enumerate(steps):
                if not isinstance(step, dict):
                    continue
                _check_rightkit_uses(wf_path, f"job {job_name} step #{idx + 1}", step.get("uses"), refs)
                run_script = step.get("run")
                if isinstance(run_script, str) and RIGHTKIT_RUN_REF_RE.search(run_script):
                    raise ValueError(
                        f"{wf_path}: job {job_name} step #{idx + 1} references RightKit inside a run script (must use pinned actions/checkout)"
                    )
                with_cfg = step.get("with")
                if not isinstance(with_cfg, dict) or "repository" not in with_cfg:
                    continue
                repo_val = str(with_cfg.get("repository", "")).strip()
                if "${{" in repo_val:
                    raise ValueError(
                        f"{wf_path}: job {job_name} step #{idx + 1} uses dynamic checkout repository {repo_val!r}"
                    )
                if repo_val.lower() == "bogusyogi/rightkit":
                    ref = with_cfg.get("ref")
                    if not isinstance(ref, str) or not HEX40_RE.fullmatch(ref):
                        raise ValueError(
                            f"{wf_path}: job {job_name} step #{idx + 1} checks out bogusyogi/rightkit "
                            f"with non-literal-SHA40 ref {ref!r}"
                        )
                    refs.append(ref)
    else:
        lines = text.splitlines()
        for i, line in enumerate(lines):
            m_uses = re.match(r"^\s*(?:-\s*)?uses:\s*['\"]?([^'\"#]+?)['\"]?\s*(?:#.*)?$", line)
            if m_uses:
                _check_rightkit_uses(wf_path, f"line {i + 1}", m_uses.group(1), refs)
            m_repo = re.match(r"^(\s+)repository:\s*['\"]?([^'\"#]+?)['\"]?\s*(?:#.*)?$", line)
            if not m_repo:
                continue
            indent = len(m_repo.group(1))
            repo_val = m_repo.group(2).strip()
            if "${{" in repo_val:
                raise ValueError(f"{wf_path}:{i + 1}: dynamic checkout repository {repo_val!r} is forbidden")
            if repo_val.lower() != "bogusyogi/rightkit":
                continue
            found_ref: str | None = None
            for rng in (range(i - 1, -1, -1), range(i + 1, len(lines))):
                for j in rng:
                    candidate_line = lines[j]
                    if not candidate_line.strip() or candidate_line.lstrip().startswith("#"):
                        continue
                    cur = len(candidate_line) - len(candidate_line.lstrip(" "))
                    if cur < indent:
                        break
                    if cur == indent:
                        m_ref = re.match(r"^\s+ref:\s*['\"]?([^'\"\s#]+)['\"]?\s*(?:#.*)?$", candidate_line)
                        if m_ref:
                            found_ref = m_ref.group(1)
                            break
                if found_ref is not None:
                    break
            if not found_ref or not HEX40_RE.fullmatch(found_ref):
                raise ValueError(
                    f"{wf_path}:{i + 1}: bogusyogi/rightkit checkout missing literal 40-char ref (found {found_ref!r})"
                )
            refs.append(found_ref)

    if not refs:
        raise ValueError(f"No bogusyogi/rightkit checkout refs found in {wf_path}")
    return tuple(refs)


def extract_pins(repo_root: Path) -> tuple[tuple[str, ...], str, str]:
    wf_pins = _extract_workflow_rightkit_refs(repo_root / ".github/workflows/consolidated-gate-qualification.yml")

    rc = (repo_root / "acceptance/ssot/consumers/run_consumers.py").read_text(encoding="utf-8")
    rc_pins = re.findall(r"^PIN\s*=\s*['\"]([0-9a-f]{40})['\"]", rc, re.MULTILINE)
    if len(rc_pins) != 1:
        raise ValueError(f"Expected exactly 1 PIN in run_consumers.py, found {len(rc_pins)}")

    rm = (repo_root / "acceptance/ssot/README.md").read_text(encoding="utf-8")
    rm_pins = re.findall(r"RightKit checkout at `([0-9a-f]{40})`", rm)
    if len(rm_pins) != 1:
        raise ValueError(f"Expected exactly 1 RightKit baseline SHA in acceptance/ssot/README.md, found {len(rm_pins)}")

    return wf_pins, rc_pins[0], rm_pins[0]


def build_pin_verdict(
    repo_root: Path,
    rightkit_root: Path,
    expected_pin: str | None = None,
    require_head_match: bool = False,
) -> PinAlignmentVerdict:
    wf_pins, rc_pin, rm_pin = extract_pins(repo_root)
    target_pin = expected_pin or rc_pin
    if not (rightkit_root / ".git").exists():
        raise ValueError(f"RightKit git repository missing: {rightkit_root}")
    rk_head = git(rightkit_root, "rev-parse", "HEAD").decode("utf-8").strip()
    if require_head_match:
        if rk_head != target_pin:
            raise ValueError(f"RightKit HEAD {rk_head} != required pin {target_pin}")
        dirty = {k: v for k, v in dirty_map(rightkit_root).items() if k not in INTERNAL_LOCK_FILES}
        if dirty:
            raise ValueError(f"RightKit checkout at {rightkit_root} is dirty: {sorted(dirty)[:5]}")
    pin_errors = verify_rightkit_pins(rightkit_root, pin_commit=target_pin)
    if pin_errors:
        raise ValueError("RightKit prepare_pair.py pin check failed: " + "; ".join(pin_errors))
    return PinAlignmentVerdict(
        rightkit_base_pin=target_pin,
        workflow_pins=wf_pins,
        consumers_pin=rc_pin,
        readme_pin=rm_pin,
        rightkit_head_commit=rk_head,
        head_matches_pin=(rk_head == target_pin),
        old_gate_anchor_intact=True,
    )


# ---------------------------------------------------------------- inventory builders (LR19N-2 strict)

def build_target_verdict(
    results_path: Path,
    repo_root: Path,
    expected_suite_digest: str | None = None,
) -> TargetSuiteVerdict:
    data = read_json(results_path)
    counts = data.get("counts")
    if not isinstance(counts, dict):
        raise ValueError("target counts must be an object")
    cand = data.get("candidate")
    if not isinstance(cand, dict):
        raise ValueError("target candidate must be an object")
    suite_digest = _exact_str("target suite_digest", data.get("suite_digest"))
    if expected_suite_digest is not None and suite_digest != expected_suite_digest:
        raise ValueError(f"target suite_digest {suite_digest} != live manifest-lock {expected_suite_digest}")

    rows = data.get("results")
    if not isinstance(rows, list):
        raise ValueError("target results must be a list")

    seen: set[str] = set()
    duplicates: list[str] = []
    mocked: list[str] = []
    row_pass = row_fail = row_blocked = row_not_run = 0
    passed_ids: list[str] = []

    for row in rows:
        if not isinstance(row, dict) or type(row.get("case_id")) is not str:
            raise ValueError("malformed target result row")
        cid = row["case_id"]
        if cid in seen:
            duplicates.append(cid)
        seen.add(cid)
        if row.get("gate_mocked") is not False:
            mocked.append(cid)
        st = row.get("status")
        if st == "pass":
            row_pass += 1
            passed_ids.append(cid)
        elif st == "fail":
            row_fail += 1
        elif st == "blocked":
            row_blocked += 1
        elif st == "not_run":
            row_not_run += 1
        else:
            raise ValueError(f"unexpected target status {st!r} for {cid}")

    if duplicates:
        raise ValueError(f"duplicate target case_id(s) rejected (LR19N-2): {sorted(set(duplicates))}")
    if mocked:
        raise ValueError(f"mocked target case(s) rejected: {sorted(mocked)}")
    cnt_tuple = (
        _exact_int("counts.pass", counts.get("pass")),
        _exact_int("counts.fail", counts.get("fail")),
        _exact_int("counts.blocked", counts.get("blocked")),
        _exact_int("counts.not_run", counts.get("not_run")),
    )
    if (row_pass, row_fail, row_blocked, row_not_run) != cnt_tuple:
        raise ValueError("target counts summary disagrees with individual row statuses")

    expected_ids = expected_target_case_ids(repo_root)
    missing = sorted(expected_ids - seen)
    extra = sorted(seen - expected_ids)
    if missing or extra:
        raise ValueError(
            f"target identity-set mismatch (LR19N-2): missing={missing[:10]} extra={extra[:10]}"
        )
    if set(passed_ids) != expected_ids:
        non_passing = sorted(expected_ids - set(passed_ids))
        raise ValueError(f"non-passing target case_id(s): {non_passing[:10]}")

    return TargetSuiteVerdict(
        candidate_commit=_exact_str("target candidate.commit", cand.get("commit")),
        suite_digest=suite_digest,
        binding_sha256=_exact_str("target binding_sha256", data.get("binding_sha256")),
        total_cases=len(rows),
        passed=row_pass,
        failed=row_fail,
        blocked=row_blocked,
        not_run=row_not_run,
        verified_case_ids=tuple(sorted(passed_ids)),
        results_sha256=file_sha256(results_path),
    )


def build_findings_verdict(
    results_path: Path,
    repo_root: Path,
    rightkit_root: Path,
) -> CombinedFindingsVerdict:
    data = read_json(results_path)
    summary = data.get("summary")
    if not isinstance(summary, dict):
        raise ValueError("findings summary must be an object")
    tests = data.get("tests")
    matrix = data.get("matrix")
    if not isinstance(tests, list) or not isinstance(matrix, list):
        raise ValueError("findings tests and matrix must be lists")

    go_exit = _exact_int("findings summary.goExit", summary.get("goExit"))
    unmapped = summary.get("unmapped")
    if not isinstance(unmapped, list) or not all(type(u) is str for u in unmapped):
        raise ValueError(f"findings summary.unmapped must be a list of strings (got {unmapped!r})")

    expected_go, expected_rk, expected_records, expected_bindings = expected_finding_identities(repo_root, rightkit_root)
    expected_all = expected_go | expected_rk

    seen_keys: set[str] = set()
    dup_keys: list[str] = []
    go_passed: list[str] = []
    rk_passed: list[str] = []
    state_counts: dict[str, int] = {}

    for t in tests:
        if not isinstance(t, dict) or type(t.get("key")) is not str:
            raise ValueError("malformed findings test entry")
        key = t["key"]
        if key in seen_keys:
            dup_keys.append(key)
        seen_keys.add(key)
        st = t.get("state")
        if type(st) is not str or st not in ("pass", "fail", "skip", "missing"):
            raise ValueError(f"invalid finding probe state {st!r} for {key}")
        state_counts[st] = state_counts.get(st, 0) + 1
        if st == "pass":
            if key.startswith("gate/e2e:"):
                go_passed.append(key)
            else:
                rk_passed.append(key)

    if dup_keys:
        raise ValueError(f"duplicate finding probe key(s) rejected (LR19N-2): {sorted(set(dup_keys))}")
    raw_probes = summary.get("probes")
    if not isinstance(raw_probes, dict) or any(type(v) is not int for v in raw_probes.values()) or raw_probes != state_counts:
        raise ValueError(f"findings summary.probes {raw_probes} != row tally {state_counts}")

    missing_probes = sorted(expected_all - seen_keys)
    extra_probes = sorted(seen_keys - expected_all)
    if missing_probes or extra_probes:
        raise ValueError(
            f"findings probe identity-set mismatch (LR19N-2): missing={missing_probes[:5]} extra={extra_probes[:5]}"
        )
    if set(go_passed) != expected_go:
        raise ValueError(f"Go finding probe(s) did not pass: {sorted(expected_go - set(go_passed))[:5]}")
    if set(rk_passed) != expected_rk:
        raise ValueError(f"RightKit finding probe(s) did not pass: {sorted(expected_rk - set(rk_passed))[:5]}")

    seen_records: set[str] = set()
    dup_records: list[str] = []
    obs_counts: dict[str, int] = {}
    matrix_bound_probes: set[str] = set()
    for row in matrix:
        if not isinstance(row, dict) or type(row.get("id")) is not str:
            raise ValueError("malformed findings matrix row")
        rid = row["id"]
        if rid in seen_records:
            dup_records.append(rid)
        seen_records.add(rid)

        obs = row.get("observation")
        if type(obs) is not str or obs not in ("pass", "no finding probe"):
            raise ValueError(f"findings matrix row {rid} has non-passing/invalid observation {obs!r}")
        probes = row.get("findingProbes")
        if not isinstance(probes, list) or not all(type(k) is str for k in probes):
            raise ValueError(f"findings matrix row {rid} has malformed findingProbes {probes!r}")
        if len(probes) != len(set(probes)):
            raise ValueError(f"findings matrix row {rid} contains duplicate findingProbes: {probes!r}")
        if rid in expected_bindings and set(probes) != expected_bindings[rid]:
            raise ValueError(
                f"findings matrix row {rid} probe binding mismatch "
                f"(expected {sorted(expected_bindings[rid])}, got {sorted(set(probes))})"
            )
        if probes:
            if obs != "pass":
                raise ValueError(f"findings matrix row {rid} has bound probes {probes} but observation={obs!r}")
            unknown_row_probes = sorted(set(probes) - expected_all)
            if unknown_row_probes:
                raise ValueError(f"findings matrix row {rid} cites unknown finding probe(s): {unknown_row_probes}")
            matrix_bound_probes.update(probes)
        else:
            if obs != "no finding probe":
                raise ValueError(f"findings matrix row {rid} has empty findingProbes but observation={obs!r}")
        obs_counts[obs] = obs_counts.get(obs, 0) + 1

    if dup_records:
        raise ValueError(f"duplicate findings matrix record(s): {sorted(set(dup_records))}")
    if seen_records != expected_records:
        raise ValueError(
            f"findings matrix record-set mismatch: missing={sorted(expected_records - seen_records)[:5]} "
            f"extra={sorted(seen_records - expected_records)[:5]}"
        )
    if matrix_bound_probes != expected_all:
        raise ValueError(
            f"findings matrix dropped probe binding(s): missing={sorted(expected_all - matrix_bound_probes)[:5]}"
        )
    raw_obs = summary.get("observations")
    if not isinstance(raw_obs, dict) or any(type(v) is not int for v in raw_obs.values()) or raw_obs != obs_counts:
        raise ValueError(f"findings summary.observations {raw_obs} != matrix tally {obs_counts}")

    return CombinedFindingsVerdict(
        candidate_commit=_exact_str("findings summary.revision", summary.get("revision")),
        rightkit_pair_commit=_exact_str("findings summary.pair", summary.get("pair")),
        go_exit=go_exit,
        total_probes=len(tests),
        go_probes_passed=len(go_passed),
        rightkit_probes_passed=len(rk_passed),
        failed_probes=state_counts.get("fail", 0),
        missing_probes=state_counts.get("missing", 0),
        skipped_probes=state_counts.get("skip", 0),
        unmapped_probes=tuple(unmapped),
        matrix_records=len(matrix),
        verified_go_probe_keys=tuple(sorted(go_passed)),
        verified_rightkit_probe_keys=tuple(sorted(rk_passed)),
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

    cand = coord.get("candidate")
    if not isinstance(cand, dict):
        raise ValueError("coordinated report candidate must be an object")
    if coord.get("scope") != "coordinated-acceptance":
        raise ValueError(f"expected scope 'coordinated-acceptance', got {coord.get('scope')!r}")
    if coord.get("manifest_complete") is not True:
        raise ValueError("coordinated report is not manifest_complete")
    if coord.get("status") != "pass":
        raise ValueError(f"coordinated report status is {coord.get('status')!r}, require 'pass'")

    runner_errors = coord.get("runner_errors")
    if not isinstance(runner_errors, list):
        raise ValueError(f"coordinated report runner_errors must be a list (got {type(runner_errors).__name__})")
    if runner_errors:
        raise ValueError(f"coordinated report has runner_errors: {runner_errors[:5]}")

    derived_platform = _normalize_platform(coord.get("platform"))
    if derived_platform != platform:
        raise ValueError(f"coordinated report platform {derived_platform!r} != expected {platform!r}")

    qual_digest = _exact_str("qualification suite_digest", qual.get("suite_digest"))
    if coord.get("suite_digest") != qual_digest:
        raise ValueError(f"coordinated suite_digest {coord.get('suite_digest')} != qualification {qual_digest}")

    all_ids, required_ids = expected_coordinated_identities(catalogue, derived_platform)
    case_by_id = {c["id"]: c for c in catalogue.get("cases", [])}

    rows = coord.get("results")
    if not isinstance(rows, list):
        raise ValueError("coordinated results must be a list")

    terminal: dict[str, dict] = {}
    dup_ids: list[str] = []
    for row in rows:
        if not isinstance(row, dict) or type(row.get("case_id")) is not str:
            raise ValueError("malformed coordinated result row")
        cid = row["case_id"]
        if cid in terminal:
            dup_ids.append(cid)
        terminal[cid] = row

    if dup_ids:
        raise ValueError(f"duplicate coordinated case_id(s) rejected (LR19N-2): {sorted(set(dup_ids))[:10]}")
    unknown = sorted(set(terminal) - all_ids)
    if unknown:
        raise ValueError(f"unknown coordinated case_id(s) outside 701-case catalogue: {unknown[:10]}")

    passed_required: list[str] = []
    non_passing_required: list[str] = []
    for cid in sorted(required_ids):
        row = terminal.get(cid)
        impl_status = case_by_id[cid].get("implementation", {}).get("status")
        if row and row.get("status") == "pass" and impl_status == "implemented":
            passed_required.append(cid)
        else:
            non_passing_required.append(f"{cid}:{row.get('status') if row else 'missing'}")

    if non_passing_required:
        raise ValueError(f"required coordinated case(s) not passing: {non_passing_required[:10]}")

    return CoordinatedQualificationVerdict(
        candidate_commit=_exact_str("coordinated candidate.commit", cand.get("commit")),
        rightkit_pair_commit=_exact_str("coordinated candidate.rightkit_commit", cand.get("rightkit_commit")),
        suite_digest=qual_digest,
        platform=derived_platform,  # type: ignore[arg-type]
        structural_status=_exact_str("qualification structural_status", qual.get("structural_status")),  # type: ignore[arg-type]
        requested_platforms_passed=_exact_bool("qualification requested_platforms_passed", qual.get("requested_platforms_passed")),
        full_qualification=_exact_bool("qualification full_qualification", qual.get("full_qualification", False)),
        source_binding_verified=_exact_bool("coordinated source_binding_verified", cand.get("source_binding_verified")),
        distribution_consumption_verified=_exact_bool("coordinated distribution_consumption_verified", cand.get("distribution_consumption_verified")),
        custom_target_binding=_exact_bool("coordinated custom_target_binding", cand.get("custom_target_binding")),
        source_records=_exact_int("qualification source_records", qual.get("source_records")),
        behavior_groups=_exact_int("qualification behavior_groups", qual.get("behavior_groups")),
        case_count=_exact_int("qualification case_count", qual.get("case_count")),
        implemented_cases=_exact_int("qualification implemented_cases", qual.get("implemented_cases")),
        required_entries_total=len(required_ids),
        required_entries_passed=len(passed_required),
        required_entries_non_passing=len(non_passing_required),
        verified_required_case_ids=tuple(passed_required),
        error_count=_exact_int("qualification error_count", qual.get("error_count")),
        qualification_json_sha256=file_sha256(qualification_path),
        coordinated_results_sha256=file_sha256(coordinated_path),
    )


def verify_openfailures_baseline(baseline: PhaseBaselineReport) -> tuple[str, ...]:
    expected = expected_openfailure_keys()
    observed = {f"{r.record_id}:{r.test_id}" for r in baseline.receipts}
    if observed != expected:
        raise ValueError(
            f"openfailures identity-set mismatch (LR19N-2): "
            f"missing={sorted(expected - observed)[:5]} extra={sorted(observed - expected)[:5]}"
        )
    not_prevented = [f"{r.record_id}:{r.test_id}" for r in baseline.receipts if r.state != "PREVENTED"]
    if not_prevented:
        raise ValueError(f"openfailures not PREVENTED: {not_prevented[:5]}")
    return tuple(sorted(observed))


# ---------------------------------------------------------------- live CI & pair verification

def verify_pair_reproduction(
    repo_root: Path,
    rightkit_root: Path,
    candidate_commit: str,
    rightkit_base_pin: str,
    rightkit_pair_commit: str,
) -> None:
    with tempfile.TemporaryDirectory(prefix="verify-pair-") as td:
        td_path = Path(td)
        base_clone = td_path / "base"
        base_clone.mkdir()
        subprocess.run(["git", "-C", str(base_clone), "init", "-q"], check=True)
        subprocess.run(
            ["git", "-C", str(base_clone), "fetch", "-q", "--depth=1", str(rightkit_root), rightkit_base_pin],
            check=True,
        )
        subprocess.run(["git", "-C", str(base_clone), "checkout", "-q", "--detach", "FETCH_HEAD"], check=True)
        out = subprocess.check_output(
            [sys.executable, str(repo_root / "acceptance/ssot/consumers/prepare_pair.py"), str(base_clone), str(td_path / "pair")],
            cwd=repo_root,
            text=True,
            encoding="utf-8",
            errors="replace",
        )
        pair_info = json.loads(out)
        if pair_info.get("engine") != candidate_commit or pair_info.get("rightkit") != rightkit_pair_commit:
            raise ValueError(
                f"prepare_pair.py produced engine={pair_info.get('engine')} pair={pair_info.get('rightkit')}, "
                f"expected engine={candidate_commit} pair={rightkit_pair_commit}"
            )


def run_live_verify_pack(
    repo_root: Path,
    candidate_commit: str,
    evidence_zip: Path,
    platform: str,
) -> dict:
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
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if vp.returncode != 0:
        raise ValueError(f"Live verify_pack.py --qualify --check-evidence failed (rc={vp.returncode}): {vp.stdout or vp.stderr}")
    return json.loads(vp.stdout)


def verify_live_github_runs(
    candidate_commit: str,
    rightkit_pair_commit: str,
    rightkit_run_id: str,
    rustright_run_id: str,
) -> None:
    for slug, run_id, expected_sha, expected_wf in (
        ("bogusyogi/rightkit", rightkit_run_id, rightkit_pair_commit, "r22-qualification-proof.yml"),
        ("bogusyogi/rustright", rustright_run_id, candidate_commit, "consolidated-gate-qualification.yml"),
    ):
        if not re.fullmatch(r"\d+", run_id):
            raise ValueError(f"GitHub run id must be numeric: {run_id!r}")
        gh_raw = subprocess.check_output(
            ["gh", "api", f"repos/{slug}/actions/runs/{run_id}"],
            text=True,
            encoding="utf-8",
            errors="replace",
        )
        gh_run = json.loads(gh_raw)
        if gh_run.get("head_sha") != expected_sha:
            raise ValueError(f"{slug} run {run_id} head_sha {gh_run.get('head_sha')} != {expected_sha}")
        if gh_run.get("status") != "completed" or gh_run.get("conclusion") != "success":
            raise ValueError(f"{slug} run {run_id} is {gh_run.get('status')}/{gh_run.get('conclusion')}, require completed/success")
        expected_path = f".github/workflows/{expected_wf}"
        if gh_run.get("path") != expected_path:
            raise ValueError(f"{slug} run {run_id} workflow path {gh_run.get('path')!r} != {expected_path!r}")
        if gh_run.get("event") != "workflow_dispatch":
            raise ValueError(f"{slug} run {run_id} event {gh_run.get('event')!r} != 'workflow_dispatch'")
        head_repo = gh_run.get("head_repository")
        if not isinstance(head_repo, dict):
            raise ValueError(f"{slug} run {run_id} missing head_repository object")
        full_name = str(head_repo.get("full_name", ""))
        if full_name.lower() != slug.lower():
            raise ValueError(f"{slug} run {run_id} head_repository {full_name!r} != {slug!r}")


def extract_zip_member(archive: Path, member: str, dest: Path) -> Path:
    with zipfile.ZipFile(archive, "r") as zf:
        names = zf.namelist()
        if names.count(member) != 1:
            raise ValueError(f"Archive {archive} must contain member {member!r} exactly once (found {names.count(member)})")
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(zf.read(member))
    return dest


# ---------------------------------------------------------------- CLI commands

def cmd_verify_pins(args: argparse.Namespace) -> int:
    verdict = build_pin_verdict(
        Path(args.repo).resolve(),
        Path(args.rightkit).resolve(),
        expected_pin=args.expected_pin,
        require_head_match=args.require_head_match,
    )
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_target(args: argparse.Namespace) -> int:
    repo = Path(args.repo).resolve()
    verdict = build_target_verdict(Path(args.results).resolve(), repo, live_suite_digest(repo))
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_findings(args: argparse.Namespace) -> int:
    verdict = build_findings_verdict(
        Path(args.results).resolve(),
        Path(args.repo).resolve(),
        Path(args.rightkit).resolve(),
    )
    print(verdict.model_dump_json(indent=2))
    return 0


def cmd_verify_ci_exit(args: argparse.Namespace) -> int:
    """Authoritative CI-side exit gate run inside consolidated-gate-qualification.yml acceptance job."""
    repo = Path(args.repo).resolve()
    rk = Path(args.rightkit).resolve()
    expected_digest = live_suite_digest(repo)
    candidate_commit = args.candidate_commit or git(repo, "rev-parse", "HEAD").decode("utf-8").strip()

    baseline = PhaseBaselineReport.model_validate_json(Path(args.openfailures_json).read_text(encoding="utf-8"))
    if baseline.candidate_commit != candidate_commit:
        raise ValueError(f"openfailures baseline candidate_commit {baseline.candidate_commit} != {candidate_commit}")
    verified_openfailures = verify_openfailures_baseline(baseline)
    pins = build_pin_verdict(repo, rk, require_head_match=True)
    evidence_zip = Path(args.evidence_zip).resolve()
    findings_path = Path(args.findings_results).resolve()
    qual_path = Path(args.qualification_json).resolve()

    with tempfile.TemporaryDirectory(prefix="verify-ci-exit-") as td:
        td_path = Path(td)
        coord_path = extract_zip_member(evidence_zip, "results.json", td_path / "results.json")
        target_path = extract_zip_member(evidence_zip, "target/results.json", td_path / "target/results.json")
        coord_raw = read_json(coord_path)
        ev_sha = coord_raw.get("evidence_sha256")
        if not isinstance(ev_sha, dict) or ev_sha.get("target/results.json") != file_sha256(target_path):
            raise ValueError("target/results.json digest does not match coordinated results.json evidence_sha256")

        target = build_target_verdict(target_path, repo, expected_digest)
        findings = build_findings_verdict(findings_path, repo, rk)
        verify_pair_reproduction(repo, rk, candidate_commit, pins.rightkit_base_pin, findings.rightkit_pair_commit)
        coord = build_coordinated_verdict(
            qual_path,
            coord_path,
            repo / "acceptance/ssot/catalogue/requirements.json",
            args.platform,
        )

    receipt = CIJoinExitReceipt(
        verified_at_ist=now_ist(),
        linux_loop=args.linux_loop,
        candidate_commit=candidate_commit,
        rightkit_base_pin=pins.rightkit_base_pin,
        rightkit_pair_commit=findings.rightkit_pair_commit,
        suite_digest=expected_digest,
        openfailures_prevented=baseline.counts.get("PREVENTED", 0),
        openfailures_total=len(baseline.receipts),
        verified_openfailure_keys=verified_openfailures,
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


def cmd_verify_full_exit(args: argparse.Namespace) -> int:
    repo = Path(args.repo).resolve()
    rk = Path(args.rightkit).resolve()
    expected_digest = live_suite_digest(repo)

    baseline = PhaseBaselineReport.model_validate_json(Path(args.openfailures_json).read_text(encoding="utf-8"))
    verified_openfailures = verify_openfailures_baseline(baseline)
    pins = build_pin_verdict(repo, rk, require_head_match=True)
    evidence_zip = Path(args.evidence_zip).resolve()
    findings = build_findings_verdict(Path(args.findings_results).resolve(), repo, rk)

    verify_pair_reproduction(repo, rk, baseline.candidate_commit, pins.rightkit_base_pin, findings.rightkit_pair_commit)
    verify_live_github_runs(
        baseline.candidate_commit,
        findings.rightkit_pair_commit,
        args.rightkit_run_id,
        args.rustright_run_id,
    )
    live_qual = run_live_verify_pack(repo, baseline.candidate_commit, evidence_zip, args.platform)

    with tempfile.TemporaryDirectory(prefix="verify-full-exit-") as td:
        td_path = Path(td)
        live_qual_path = td_path / "verified-qualification.json"
        live_qual_path.write_text(json.dumps(live_qual, indent=2) + "\n", encoding="utf-8")
        zip_coord = extract_zip_member(evidence_zip, "results.json", td_path / "results.json")
        zip_target = extract_zip_member(evidence_zip, "target/results.json", td_path / "target/results.json")
        coord_path = Path(args.coordinated_results).resolve() if args.coordinated_results else zip_coord
        target_path = Path(args.target_results).resolve() if args.target_results else zip_target
        if coord_path != zip_coord and file_sha256(coord_path) != file_sha256(zip_coord):
            raise ValueError("--coordinated-results does not match results.json inside --evidence-zip")
        if target_path != zip_target and file_sha256(target_path) != file_sha256(zip_target):
            raise ValueError("--target-results does not match target/results.json inside --evidence-zip")
        coord_raw = read_json(coord_path)
        ev_sha = coord_raw.get("evidence_sha256")
        if not isinstance(ev_sha, dict) or ev_sha.get("target/results.json") != file_sha256(target_path):
            raise ValueError("target/results.json digest does not match coordinated results.json evidence_sha256")
        target = build_target_verdict(target_path, repo, expected_digest)
        coord = build_coordinated_verdict(
            live_qual_path,
            coord_path,
            repo / "acceptance/ssot/catalogue/requirements.json",
            args.platform,
        )

    receipt = FullExitGateReceipt(
        verified_at_ist=now_ist(),
        linux_loop=not args.release_join,
        candidate_commit=baseline.candidate_commit,
        rightkit_base_pin=pins.rightkit_base_pin,
        rightkit_pair_commit=findings.rightkit_pair_commit,
        suite_digest=expected_digest,
        github_rightkit_run_id=args.rightkit_run_id,
        github_rustright_run_id=args.rustright_run_id,
        openfailures_prevented=baseline.counts.get("PREVENTED", 0),
        openfailures_total=len(baseline.receipts),
        verified_openfailure_keys=verified_openfailures,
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
    s.add_argument("--require-head-match", action="store_true")
    s.set_defaults(func=cmd_verify_pins)

    s = sub.add_parser("verify-target")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--results", required=True)
    s.set_defaults(func=cmd_verify_target)

    s = sub.add_parser("verify-findings")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--rightkit", default=str(DEFAULT_RIGHTKIT_ROOT))
    s.add_argument("--results", required=True)
    s.set_defaults(func=cmd_verify_findings)

    s = sub.add_parser("verify-ci-exit")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--rightkit", required=True)
    s.add_argument("--candidate-commit")
    s.add_argument("--openfailures-json", required=True)
    s.add_argument("--evidence-zip", required=True)
    s.add_argument("--qualification-json", required=True)
    s.add_argument("--findings-results", required=True)
    s.add_argument("--platform", default="linux/x86_64")
    mode = s.add_mutually_exclusive_group(required=True)
    mode.add_argument("--linux-loop", dest="linux_loop", action="store_true")
    mode.add_argument("--release-join", dest="linux_loop", action="store_false")
    s.add_argument("--out")
    s.set_defaults(func=cmd_verify_ci_exit)

    s = sub.add_parser("verify-full-exit")
    s.add_argument("--repo", default=str(REPO_ROOT))
    s.add_argument("--rightkit", default=str(DEFAULT_RIGHTKIT_ROOT))
    s.add_argument("--openfailures-json", required=True)
    s.add_argument("--target-results")
    s.add_argument("--findings-results", required=True)
    s.add_argument("--evidence-zip", required=True, help="Exported ssot-evidence.zip verified live via verify_pack.py --qualify --check-evidence")
    s.add_argument("--coordinated-results")
    s.add_argument("--rightkit-run-id", required=True)
    s.add_argument("--rustright-run-id", required=True)
    s.add_argument("--platform", default="linux/x86_64")
    s.add_argument("--release-join", action="store_true")
    s.add_argument("--out")
    s.set_defaults(func=cmd_verify_full_exit)
    return p


def main() -> int:
    args = build_parser().parse_args()
    try:
        return args.func(args)
    except (ValueError, KeyError, OSError, json.JSONDecodeError, ValidationError, zipfile.BadZipFile, subprocess.CalledProcessError) as exc:
        print(f"REFUSED: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
