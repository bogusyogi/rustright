"""Identity and validation shared by the acceptance runner and its tracker.

These checks protect the evidence system. They are not gate qualification.
"""
from pathlib import Path, PureWindowsPath
import ast
import hashlib
import json
import re

SCHEMA = "rustright.acceptance-results/1"
STATUSES = {"pass", "fail", "blocked", "not_run"}
SOURCE_DIRS = ("suite", "controls", "catalogue", "tools", "target", "transport", "consumers", "history", "upstream", "product", "hosted")


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def source_files(root):
    root = Path(root)
    paths = []
    for name in SOURCE_DIRS:
        folder = root / name
        if folder.exists():
            paths.extend(p for p in folder.rglob("*") if p.is_file()
                         and "__pycache__" not in p.parts
                         and p.suffix in {".py", ".json", ".go", ".mod", ".sum", ".toml", ".yaml", ".yml", ".mjs", ".js", ".cjs", ".rs", ".sh", ".ps1", ".cmd", ".c", ".h", ".patch"})
    if (root / "tracker.template.html").is_file():
        paths.append(root / "tracker.template.html")
    return sorted(paths, key=lambda p: p.relative_to(root).as_posix())


def suite_digest(root):
    root = Path(root)
    material = "".join(p.relative_to(root).as_posix() + "\0" + digest(p) + "\n"
                       for p in source_files(root))
    return hashlib.sha256(material.encode()).hexdigest()


def safe_relative(root, name):
    if (not isinstance(name, str) or not name or Path(name).is_absolute() or
            PureWindowsPath(name).drive or ".." in PureWindowsPath(name).parts):
        raise ValueError("PATH: expected a relative path")
    root = Path(root).resolve()
    p = (root / name).resolve()
    if not p.is_relative_to(root):
        raise ValueError("PATH: relative path escapes the pack")
    return p


def catalogue_errors(catalogue):
    errors = []
    def unique(items, label):
        ids = [x.get("id") for x in items]
        if any(not isinstance(x, str) or not x for x in ids) or len(ids) != len(set(ids)):
            errors.append("IDS: " + label + " has missing or duplicate IDs")
        return set(ids)
    records = catalogue.get("records", [])
    groups = catalogue.get("groups", [])
    cases = catalogue.get("cases", [])
    record_ids = unique(records, "records")
    group_ids = unique(groups, "groups")
    case_ids = unique(cases, "cases")
    expected = {"L" + str(n) for n in range(215)}
    actual = {x for x in record_ids if isinstance(x, str) and re.fullmatch(r"L\d+", x)}
    if actual != expected:
        errors.append("INVENTORY: numbered L0-L214 source records changed")
    if len([x for x in records if str(x.get("id", "")).startswith(("LR", "S"))]) != 77:
        errors.append("INVENTORY: expected the 77 overlapping annex records")
    if len(groups) != 53:
        errors.append("INVENTORY: expected 53 reviewed behavior groups")
    by_case = {c.get("id"): c for c in cases}
    for record in records:
        rid = str(record.get("id"))
        if not record.get("original_text") or not record.get("provenance"):
            errors.append("SOURCE: " + rid + " lost original text or provenance")
        if not record.get("disposition"):
            errors.append("DISPOSITION: " + rid + " has no disposition")
        if set(record.get("group_ids", [])) - group_ids:
            errors.append("LINK: " + rid + " names an absent group")
        if set(record.get("case_ids", [])) - case_ids:
            errors.append("LINK: " + rid + " names an absent test case")
        if not record.get("case_ids") and not record.get("review_note"):
            errors.append("LINK: " + rid + " has no tests or explained exclusion")
    for group in groups:
        for key, polarity in (("positive_case_ids", "positive"), ("negative_case_ids", "negative")):
            ids = group.get(key, [])
            if not ids or any(i not in by_case for i in ids):
                errors.append("PAIR: " + str(group.get("id")) + " lacks its " + polarity + " control")
            elif any(by_case[i].get("polarity") != polarity for i in ids):
                errors.append("PAIR: " + str(group.get("id")) + " has an incorrect polarity")
    for case in cases:
        cid = str(case.get("id"))
        if case.get("group_id") not in group_ids:
            errors.append("LINK: " + cid + " has an absent group")
        for key in ("title", "action", "expected", "oracle"):
            if not case.get(key):
                errors.append("ASSERTION: " + cid + " lacks " + key)
        if case.get("polarity") not in ("positive", "negative"):
            errors.append("POLARITY: " + cid)
    return errors


def implementation_errors(root, catalogue):
    """Only implemented cases require executable bindings; unbound is visible debt."""
    errors = []
    parsed_symbols = {}
    for case in catalogue.get("cases", []):
        imp = case.get("implementation") or {}
        if imp.get("status") not in ("implemented", "partial"):
            continue
        binding = imp.get("file")
        symbol = imp.get("function")
        if not binding or not symbol:
            errors.append("IMPLEMENTATION: " + case["id"] + " has no file/function binding")
            continue
        try:
            p = safe_relative(root, binding)
            if p not in parsed_symbols:
                tree = ast.parse(p.read_text(encoding="utf-8"))
                parsed_symbols[p] = {n.name for n in ast.walk(tree) if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef))}
            symbols = parsed_symbols[p]
            if symbol not in symbols:
                errors.append("IMPLEMENTATION: missing function " + binding + ":" + symbol)
        except (ValueError, OSError, SyntaxError) as exc:
            errors.append("IMPLEMENTATION: " + case["id"] + ": " + str(exc))
    return errors


def result_errors(report, catalogue, expected_digest, evidence_root=None):
    errors = []
    if report.get("schema") != SCHEMA:
        errors.append("SCHEMA: unknown result schema")
    if not isinstance(report.get("run_id"), str) or not report["run_id"]:
        errors.append("IDENTITY: missing run ID")
    if report.get("suite_digest") != expected_digest:
        errors.append("IDENTITY: suite digest mismatch")
    candidate = report.get("candidate", {})
    if not isinstance(candidate, dict) or not re.fullmatch(r"[0-9a-f]{64}", str(candidate.get("binary_sha256", ""))):
        errors.append("IDENTITY: measured candidate binary SHA256 is absent")
    platform = report.get("platform", {})
    if not isinstance(platform, dict) or not platform.get("os") or not platform.get("arch"):
        errors.append("IDENTITY: host OS and architecture are required")
    if not report.get("finished_at"):
        errors.append("TERMINAL: result has no completion timestamp")
    rows = report.get("results")
    if not isinstance(rows, list):
        return errors + ["RESULTS: expected a list of case results"]
    by_case = {c["id"]: c for c in catalogue.get("cases", [])}
    seen = set()
    for row in rows:
        if not isinstance(row, dict) or not isinstance(row.get("case_id"), str):
            return errors + ["RESULTS: every result needs a string case ID"]
        cid = row.get("case_id")
        if not isinstance(row.get("evidence", []), list) or not all(isinstance(f, str) for f in row.get("evidence", [])):
            return errors + ["EVIDENCE: expected a list of relative paths for " + cid]
        if cid in seen:
            errors.append("DUPLICATE: terminal result repeated for " + str(cid))
        seen.add(cid)
        if cid not in by_case:
            errors.append("UNKNOWN: unregistered case " + str(cid))
            continue
        case = by_case[cid]
        if row.get("status") not in STATUSES:
            errors.append("STATUS: unsupported result for " + cid)
        if row.get("polarity") != case.get("polarity"):
            errors.append("POLARITY: result mismatches " + cid)
        if row.get("status") == "pass":
            implementation = case.get("implementation", {}).get("status")
            if implementation != "implemented":
                errors.append("PROOF: unimplemented or partial case claims a pass: " + cid)
            if not row.get("observed") or not row.get("evidence"):
                errors.append("PROOF: no observation or evidence for " + cid)
            if row.get("gate_mocked") is True:
                errors.append("PROOF: gate mock cannot establish runtime acceptance: " + cid)
            if case.get("requires_valid_baseline") is True and row.get("baseline_passed") is not True:
                errors.append("ORACLE: passing negative lacks its valid baseline: " + cid)
            if case.get("expected_refusal") and row.get("expected_refusal"):
                if row.get("expected_refusal") != case["expected_refusal"] or row.get("observed_refusal") != case["expected_refusal"]:
                    errors.append("ORACLE: expected refusal differs from observed refusal: " + cid)
            elif case.get("requires_valid_baseline") is True and case.get("expected_refusal"):
                errors.append("ORACLE: missing intended refusal observation: " + cid)
        if evidence_root:
            for path in row.get("evidence", []):
                if not isinstance(path, str):
                    errors.append("EVIDENCE: expected a relative filename: " + cid)
                    continue
                try:
                    file = safe_relative(evidence_root, path)
                    if not file.is_file():
                        errors.append("EVIDENCE: missing " + path)
                except ValueError as exc:
                    errors.append("EVIDENCE: " + str(exc))
    if report.get("scope") == "coordinated-acceptance":
        if report.get("manifest_complete") is not True or set(by_case) != seen:
            errors.append("MANIFEST: missing or extra terminal rows: " + str(sorted(set(by_case) ^ seen)))
        if "counts" in report and report["counts"] != {s: sum(r.get("status") == s for r in rows) for s in STATUSES}:
            errors.append("COUNTS: summary differs from terminal rows")
        hashes = report.get("evidence_sha256", {})
        if not isinstance(hashes, dict):
            return errors + ["EVIDENCE: file hashes must be a mapping"]
        origins = {}
        by_id = {r["case_id"]: r for r in rows}
        for row in rows:
            cid = row["case_id"]
            case = by_case.get(cid, {})
            if row.get("status") == "pass" and case.get("assertion_ids"):
                leaves = list(case["assertion_ids"])
                if case["polarity"] == "negative":
                    baseline = by_case[case["paired_case_id"]]
                    leaves = list(dict.fromkeys(baseline.get("assertion_ids", []) + leaves))
                if any(by_id.get(i, {}).get("status") != "pass" for i in leaves):
                    errors.append("PROOF: non-passing prerequisite for " + cid)
                paths = {p for i in leaves for p in by_id.get(i, {}).get("evidence", [])}
                if paths != set(row.get("evidence", [])):
                    errors.append("PROOF: composite evidence mismatch for " + cid)
            if evidence_root and row.get("status") == "pass" and not case.get("assertion_ids"):
                origin = row.get("origin_report")
                if not origin or origin not in hashes:
                    errors.append("EVIDENCE: missing original runner report for " + cid)
                else:
                    try:
                        if origin not in origins:
                            original = read_json(safe_relative(evidence_root, origin))
                            source = original.get("candidate", {})
                            if (source.get("commit") != candidate.get("commit") or
                                    source.get("binary_sha256") != candidate.get("binary_sha256") or
                                    original.get("suite_digest") != expected_digest):
                                errors.append("IDENTITY: runner evidence mismatch in " + origin)
                            origins[origin] = (original.get("run_id"), {r["case_id"]: r for r in original["results"]})
                        run_id, originals = origins[origin]
                        original = originals.get(cid, {})
                        files = [origin.split("/")[0] + "/" + f.replace(chr(92), "/") for f in original.get("evidence", [])]
                        if (row.get("origin_run_id") != run_id or original.get("status") != "pass"
                                or row.get("observed") != original.get("observed")
                                or set(files) != set(row.get("evidence", []))):
                            errors.append("EVIDENCE: original runner observation differs for " + cid)
                    except (OSError, ValueError, KeyError, TypeError) as exc:
                        errors.append("EVIDENCE: unreadable runner report for " + cid + ": " + str(exc))
            if evidence_root and set(row.get("evidence", [])) - hashes.keys():
                errors.append("EVIDENCE: missing file digest for " + cid)
        if evidence_root:
            for path, expected in hashes.items():
                try:
                    if digest(safe_relative(evidence_root, path)) != expected:
                        errors.append("EVIDENCE: bytes changed for " + path)
                except (OSError, ValueError) as exc:
                    errors.append("EVIDENCE: " + str(exc))
    return errors


def read_json(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))
