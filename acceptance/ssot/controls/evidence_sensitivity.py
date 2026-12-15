#!/usr/bin/env python3
"""Necessary focused controls for the verifier itself, never gate pass evidence.

Exercise the evidence admission boundary with a minimal valid report and then
one deliberate mutation at a time. Synthetic reports stay inside this test.
"""
import copy
from datetime import datetime, timezone
import json
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools"))
from packlib import catalogue_errors, result_errors
from verify_pack import qualification_errors


def run_controls():
    catalogue = {"cases": [{"id": "SELF-P", "polarity": "positive", "implementation": {"status": "implemented"}},
                           {"id": "SELF-N", "polarity": "negative", "implementation": {"status": "implemented"}}]}
    suite = "a" * 64
    valid = {"schema": "rustright.acceptance-results/1", "run_id": "verifier-selftest-only", "suite_digest": suite,
             "candidate": {"commit": "b" * 40, "binary_sha256": "c" * 64}, "platform": {"os": "linux", "arch": "x86_64"},
             "finished_at": "2026-12-14T00:00:00+00:00", "results": [
                 {"case_id": "SELF-P", "polarity": "positive", "status": "pass", "observed": "valid controlled input", "evidence": ["control.log"]},
                 {"case_id": "SELF-N", "polarity": "negative", "status": "pass", "observed": "expected rejection observed", "evidence": ["negative.log"]}]}
    checks = []
    def check(name, change, prefix):
        r = copy.deepcopy(valid)
        c = copy.deepcopy(catalogue)
        change(r, c)
        errors = result_errors(r, c, suite)
        ok = any(e.startswith(prefix) for e in errors)
        checks.append({"control": name, "expected_reason": prefix, "observed": errors, "status": "pass" if ok else "fail"})
    base = result_errors(valid, catalogue, suite)
    checks.append({"control": "valid report accepted", "observed": base, "status": "pass" if not base else "fail"})
    check("old suite cannot provide green", lambda r,c: r.update(suite_digest="d"*64), "IDENTITY:")
    check("unbound candidate cannot provide green", lambda r,c: r["candidate"].pop("binary_sha256"), "IDENTITY:")
    check("unknown test cannot provide green", lambda r,c: r["results"][0].update(case_id="invented"), "UNKNOWN:")
    check("deleted test cannot provide green", lambda r,c: c["cases"].pop(), "UNKNOWN:")
    check("unimplemented test cannot provide green", lambda r,c: c["cases"][0].update(implementation={"status":"unbound"}), "PROOF:")
    check("partial test cannot provide full case green", lambda r,c: c["cases"][0].update(implementation={"status":"partial"}), "PROOF:")
    check("negative must not be labelled positive", lambda r,c: r["results"][1].update(polarity="positive"), "POLARITY:")
    check("skipped is not a passing result", lambda r,c: r["results"][1].update(status="skip"), "STATUS:")
    check("duplicate terminal results refused", lambda r,c: r["results"].append(copy.deepcopy(r["results"][0])), "DUPLICATE:")
    check("absent evidence refused", lambda r,c: r["results"][0].update(evidence=[]), "PROOF:")
    check("unfinished report refused", lambda r,c: r.pop("finished_at"), "TERMINAL:")
    check("mocked gate is not runtime proof", lambda r,c: r["results"][0].update(gate_mocked=True,scope="engine-process"), "PROOF:")
    # The selected delivery must not be blocked by preserved reference cases.
    # This is an isolated verifier control, never a claim about a real candidate.
    scoped_catalogue = copy.deepcopy(catalogue)
    deferred = {"id":"REFERENCE-P", "polarity":"positive", "implementation":{"status":"unbound"}, "required_for_current_delivery":False}
    scoped_catalogue["cases"].append(deferred)
    scoped_report = copy.deepcopy(valid)
    scoped_report.update(scope="coordinated-acceptance", manifest_complete=True, status="pass", synthetic_component_input_only=True)
    scoped_report["candidate"].update(source_binding_verified=True, distribution_consumption_verified=True)
    scoped_report["results"].append({"case_id":"REFERENCE-P", "polarity":"positive", "status":"not_run"})
    errors = qualification_errors(scoped_catalogue, [scoped_report], "b"*40, ["linux/x86_64"])
    checks.append({"control":"reference-only case does not block current delivery", "observed":errors,"status":"pass" if not errors else "fail"})
    deferred["required_for_current_delivery"] = True
    errors = qualification_errors(scoped_catalogue, [scoped_report], "b"*40, ["linux/x86_64"])
    checks.append({"control":"same case made mandatory must block without implementation", "observed":errors,"status":"pass" if any("REFERENCE-P is not implemented" in e for e in errors) else "fail"})
    report = {"schema":"rustright.verifier-selftest/1", "scope":"Evidence verifier sensitivity only; synthetic controls never imported as product tests", "finished_at":datetime.now(timezone.utc).isoformat(),
              "checks":checks,"counts":{"pass":sum(x["status"]=="pass" for x in checks),"fail":sum(x["status"]=="fail" for x in checks)}}
    return report


if __name__ == "__main__":
    result = run_controls()
    print(json.dumps(result,indent=2))
    raise SystemExit(bool(result["counts"]["fail"]))
