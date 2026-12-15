#!/usr/bin/env python3
"""Verify inventory, executable bindings, report identities and proof coverage.

A successful structural verification is NOT a passing gate acceptance run.
Use --qualify to require actual complete evidence for every mandatory case.
"""
import argparse
from contextlib import nullcontext
from zipfile import BadZipFile

from export_evidence import evidence_directory
import hashlib
import json
import re
from pathlib import Path
import sys

from packlib import (catalogue_errors, digest, implementation_errors, normalize_platform, read_json,
                     result_errors, safe_relative, source_files, suite_digest)


def lock_payload(root, catalogue):
    return {"schema": "rustright.acceptance-lock/1", "suite_digest": suite_digest(root),
            "files": {p.relative_to(root).as_posix(): digest(p) for p in source_files(root)},
            "records": {r["id"]: hashlib.sha256(r["original_text"].encode()).hexdigest() for r in catalogue["records"]},
            "cases": sorted(c["id"] for c in catalogue["cases"])}


def lock_errors(root, catalogue):
    try:
        locked = read_json(root / "manifest-lock.json")
    except (OSError, ValueError) as exc:
        return ["LOCK: " + str(exc)]
    current = lock_payload(root, catalogue)
    errors = []
    if locked.get("records") != current["records"]:
        errors.append("LOCK: source records were removed or changed")
    if locked.get("cases") != current["cases"]:
        errors.append("LOCK: a required case was added, removed or renamed without a new suite identity")
    if locked.get("files") != current["files"] or locked.get("suite_digest") != current["suite_digest"]:
        errors.append("LOCK: suite source differs from the delivered manifest")
    return errors


def qualification_errors(catalogue, reports, candidate_commit, platforms):
    """Exact candidate, explicit native platforms, and all required controls.

    This does not authenticate report authors. Trusted CI must supply the files;
    source digests and structural validation prevent accidental stale mixing.
    """
    errors = []
    if not re.fullmatch("[0-9a-f]{40}", candidate_commit or ""):
        return ["QUALIFICATION: --candidate-commit must be an exact source commit"]
    pairs = {r["candidate"].get("rightkit_commit") for r in reports
             if r.get("candidate", {}).get("commit")==candidate_commit and r.get("scope")=="coordinated-acceptance"}
    if len(pairs)>1:
        errors.append("QUALIFICATION: incompatible RightKit commits")
    distributions = {json.dumps(r["candidate"].get("distribution"), sort_keys=True) for r in reports
                     if r.get("candidate", {}).get("commit") == candidate_commit
                     and r.get("scope") == "coordinated-acceptance"}
    if len(distributions) > 1:
        errors.append("QUALIFICATION: native reports refer to different hosted attempts or archive bytes")
    products = {json.dumps(r["candidate"]["product"], sort_keys=True) for r in reports
                if r.get("candidate", {}).get("commit") == candidate_commit and "product" in r["candidate"]
                and r.get("scope") == "coordinated-acceptance"}
    if len(products) > 1:
        errors.append("QUALIFICATION: native installations use different applications, commits, trees or release configurations")
    for platform in platforms:
        os_name = platform.split("/")[0]
        selected = [r for r in reports if r.get("candidate", {}).get("commit") == candidate_commit and normalize_platform(r.get("platform", {})) == platform]
        if not selected:
            errors.append("QUALIFICATION: no run for " + platform + " at " + candidate_commit)
            continue
        selected = [r for r in selected if r.get("scope") == "coordinated-acceptance" and r.get("manifest_complete") is True]
        if not selected:
            errors.append("QUALIFICATION: no complete coordinator report for " + platform)
            continue
        identities = {json.dumps(r["candidate"], sort_keys=True) for r in selected}
        if len(identities) != 1:
            errors.append("QUALIFICATION: incompatible distribution/standard/tool identities for " + platform)
            continue
        # Select one complete report. Never union older green cases over later
        # failures or missing cases, and never combine different standards.
        selected.sort(key=lambda r: r.get("finished_at", ""))
        report = selected[-1]
        if (not report.get("synthetic_component_input_only") and
                (report["candidate"].get("custom_target_binding") is not False or not report["candidate"].get("target_binding_sha256"))):
            errors.append("QUALIFICATION: expected the sealed target command bindings for " + platform)
        distribution = report.get("candidate", {}).get("distribution", {})
        if distribution.get("profile") == "linux-loop" and set(platforms) != {"linux/x86_64"}:
            errors.append("QUALIFICATION: a Linux loop cannot supply release or desktop qualification")
        if report.get("candidate", {}).get("source_binding_verified") is not True:
            errors.append("QUALIFICATION: source-to-binary provenance has not been independently established for " + platform)
        if report.get("candidate", {}).get("distribution_consumption_verified") is not True:
            errors.append("QUALIFICATION: exact distributed archives have not been exercised on " + platform)
        if any(c["id"].startswith("RK-") and c.get("required_for_current_delivery", True) for c in catalogue["cases"]):
            if not re.fullmatch("[0-9a-f]{40}", report["candidate"].get("rightkit_commit") or ""):
                errors.append("QUALIFICATION: missing paired RightKit SHA for " + platform)
        if report.get("runner_errors"):
            errors.append("QUALIFICATION: unresolved runner errors for " + platform)
        if report.get("status") != "pass":
            errors.append("QUALIFICATION: latest complete report is " + str(report.get("status")) + " on " + platform)
        terminal = {row["case_id"]: row for row in report["results"]}
        for case in catalogue["cases"]:
            if case.get("execution_kind") == "documentary" or case.get("required_for_current_delivery") is False:
                continue
            applies = case.get("platforms", [])
            if applies and os_name not in ["macos" if p == "darwin" else p for p in applies] and not (os_name == "windows" and "windows-interactive" in applies):
                continue
            row = terminal.get(case["id"])
            if case.get("implementation", {}).get("status") != "implemented":
                errors.append("QUALIFICATION: " + platform + " " + case["id"] + " is not implemented")
            elif not row or row.get("status") != "pass":
                errors.append("QUALIFICATION: " + platform + " " + case["id"] + " is " + (row.get("status", "missing") if row else "missing"))
            elif "windows-interactive" in applies and row.get("interactive_host_witness") is not True:
                errors.append("QUALIFICATION: " + case["id"] + " lacks an interactive Windows host witness")
    return errors


SHIPPED_PLATFORMS = ["windows/x86_64", "macos/arm64", "linux/x86_64"]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    p.add_argument("--results", action="append", default=[], help="Coordinator results.json or exported evidence ZIP. Repeat for each host.")
    p.add_argument("--check-evidence", action="store_true")
    mode = p.add_mutually_exclusive_group()
    mode.add_argument("--qualify", action="store_true")
    mode.add_argument("--exercise-verifier", action="store_true",
                      help="Exercise the decision logic with synthetic inputs only. Never issue a platform pass.")
    p.add_argument("--candidate-commit")
    p.add_argument("--platform", action="append", help="Required OS/arch; defaults to the three shipped distributions")
    p.add_argument("--seal", action="store_true", help="Explicitly seal a reviewed changed suite; not done automatically by any test runner")
    p.add_argument("--json", action="store_true")
    args = p.parse_args()
    root = Path(args.root).resolve()
    catalogue = read_json(root / "catalogue/requirements.json")
    errors = catalogue_errors(catalogue) + implementation_errors(root, catalogue)
    if args.seal and not errors:
        (root / "manifest-lock.json").write_text(json.dumps(lock_payload(root, catalogue), indent=2) + "\n")
    elif not args.seal:
        errors += lock_errors(root, catalogue)
    reports = []
    expected = suite_digest(root)
    for name in args.results:
        try:
            source = Path(name).resolve()
            zipped = source.suffix.lower() == ".zip"
            with evidence_directory(source) if zipped else nullcontext(source) as path:
                report = read_json(path)
                errors.extend(str(source) + ": " + error for error in result_errors(
                    report, catalogue, expected, path.parent if args.check_evidence or zipped else None))
            if isinstance(report,dict) and isinstance(report.get("candidate"), dict) and isinstance(report.get("platform"), dict) and isinstance(report.get("results"),list) and all(isinstance(r,dict) and isinstance(r.get("case_id"),str) for r in report["results"]):
                reports.append(report)
            else:
                errors.append("REPORT: malformed result envelope")
        except (ValueError, OSError, TypeError, KeyError, AttributeError, BadZipFile, NotImplementedError) as exc:
            errors.append("REPORT: " + str(exc))
    structural = "fail" if errors else "pass"
    requested = args.platform or SHIPPED_PLATFORMS
    all_hosts = set(SHIPPED_PLATFORMS).issubset(requested)
    if args.qualify or args.exercise_verifier:
        errors += qualification_errors(catalogue, reports, args.candidate_commit, requested)
    if args.exercise_verifier and (not reports or not all(r.get("synthetic_component_input_only") is True for r in reports)):
        errors.append("FIXTURE: verifier exercise requires only synthetic component input")
    if args.qualify:
        if set(requested) - set(SHIPPED_PLATFORMS):
            errors.append("QUALIFICATION: unknown host requested")
        if not args.check_evidence:
            errors.append("QUALIFICATION: platform verification requires --check-evidence")
        if any(r.get("synthetic_component_input_only") for r in reports):
            errors.append("QUALIFICATION: synthetic reports cannot qualify a platform")
    result = {"structural_status": structural, "full_qualification": bool(args.qualify and all_hosts and not errors),
              "requested_platforms_passed": bool(args.qualify and not errors),
              "fixture_accepted": bool(args.exercise_verifier and not errors),
              "suite_digest": expected, "source_records": len(catalogue["records"]), "behavior_groups": len(catalogue["groups"]),
              "case_count": len(catalogue["cases"]), "implemented_cases": sum(c.get("implementation", {}).get("status") == "implemented" for c in catalogue["cases"]),
              "report_count": len(reports), "error_count": len(errors), "errors": errors,
              "note": "Structural validity alone does not establish a gate pass. Historical/outside obligations retain separate dispositions."}
    print(json.dumps(result, indent=2) if args.json else "\n".join([result["structural_status"].upper() + ": " + result["note"], *errors[:30],
                                                              (str(len(errors) - 30) + " additional errors; use --json") if len(errors) > 30 else ""]))
    return 1 if errors else 0


if __name__ == "__main__":
    raise SystemExit(main())
