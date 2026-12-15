#!/usr/bin/env python3
"""Run the delivered acceptance pack and create one exact-candidate report.

Engine, policy and target contract journeys share the supplied built executables.
The --native option permits local compilation. Only --disposable-product opts
in to application installation. Existing hosted results are read on request.
A custom target binding is diagnostic and cannot qualify a platform.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
import json
from pathlib import Path
import os
import platform
import subprocess
import sys
import time

from provenance import verify_build
from packlib import (acceptance_summary, artifact_identity, digest, distribution_identity,
                     read_json, result_errors, suite_digest)
from verify_pack import lock_errors, catalogue_errors, implementation_errors, normalize_platform


def now():
    return datetime.now(timezone.utc).isoformat()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gate", required=True)
    parser.add_argument("--standard", help="Built gate-standard from the same candidate")
    parser.add_argument("--candidate-commit", required=True)
    parser.add_argument("--go", help="Actual Go compiler path, not the unrelated GNU Go board game")
    parser.add_argument("--previous-source", type=Path, help="Clean legacy parser checkout at the revision in history/upgrade.py")
    parser.add_argument("--native", action="store_true")
    parser.add_argument("--interactive-windows", action="store_true", help="Permit one deliberate visible control on a disposable Windows desktop")
    parser.add_argument("--disposable-product", type=Path, help="Opt in to real application packaging and installation in this disposable native checkout")
    parser.add_argument("--product-commit", help="Exact application source SHA, defaults to audited selection")
    parser.add_argument("--product-config", help="Path to the release configuration relative to the product root")
    parser.add_argument("--rightkit", type=Path, help="Exact RightKit checkout with its pinned dependencies")
    parser.add_argument("--rightkit-commit", help="Expected consumer Git SHA, defaults to the audited baseline")
    parser.add_argument("--linux-loop", action="store_true",
                        help="Require the Linux-only hosted job and its live child, without a release qualification")
    parser.add_argument("--hosted-run", help="Existing GitHub RightKit qualification run ID for the exact paired commit")
    parser.add_argument("--hosted-attempt", help="Exact attempt of the RightKit run to verify, read only")
    parser.add_argument("--hosted-artifact-dir", type=Path,
                        help="Read original <artifact-name>.zip files locally and verify against live GitHub metadata")
    parser.add_argument("--target-binding", help="Local diagnostic override for target operations. Excluded from qualification.")
    parser.add_argument("--out", required=True, help="A new directory; never reuses or overwrites a previous run")
    parser.add_argument("--parallel", type=int, choices=range(1,9), default=2)
    parser.add_argument("--timeout", type=int, default=3000, help="Bounded wall deadline per journey process in seconds")
    args = parser.parse_args()
    if (args.product_commit or args.product_config) and not args.disposable_product:
        parser.error("Product selection needs --disposable-product")
    if args.disposable_product and not (args.native and args.rightkit and args.standard):
        parser.error("Application QA requires --native, --rightkit and --standard")
    if bool(args.hosted_run) != bool(args.hosted_attempt):
        parser.error("--hosted-run and --hosted-attempt must be supplied together")
    if args.hosted_artifact_dir and not (args.hosted_run and args.hosted_artifact_dir.is_dir()):
        parser.error("--hosted-artifact-dir requires a directory and the exact hosted run and attempt")
    # Keep the optional report-read credential out of all candidate programs.
    report_token = os.environ.pop("SSOT_REPORT_TOKEN", None)
    pack = Path(__file__).resolve().parents[1]
    catalogue = read_json(pack / "catalogue/requirements.json")
    errors = catalogue_errors(catalogue) + implementation_errors(pack, catalogue) + lock_errors(pack, catalogue)
    if errors:
        print(json.dumps({"status":"invalid-suite", "errors":errors},indent=2))
        return 2
    gate = Path(args.gate).resolve(strict=True)
    standard = Path(args.standard).resolve(strict=True) if args.standard else None
    real_go = Path(args.go).resolve(strict=True) if args.go else None
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=False)
    suite_id = suite_digest(pack)
    artifacts = {"gate": digest(gate)}
    if standard: artifacts["standard"] = digest(standard)
    if real_go: artifacts["go_toolchain"] = digest(real_go)
    candidate = {"commit":args.candidate_commit, "binary_sha256":artifacts["gate"],
                 "artifacts":artifacts, "source_binding":"Independent clean reconstruction of both executables. See candidate-build.json.",
                 "source_binding_verified":verify_build(pack, out, args.candidate_commit, gate, standard, real_go),
                 "distribution_consumption_verified":False, "custom_target_binding":bool(args.target_binding)}
    started = now()
    timer = time.monotonic()
    common = ["--gate", str(gate), "--candidate-commit", args.candidate_commit]
    commands = {"runtime": [sys.executable, str(pack/"suite/run.py"), *common, "--out", str(out/"runtime"), "--parallel", str(args.parallel)]}
    if real_go: commands["runtime"] += ["--go",str(real_go)]
    if args.native: commands["runtime"] += ["--native"]
    if standard:
        commands["policy"] = [sys.executable,str(pack/"controls/policy_journey.py"),*common,"--standard",str(standard),"--out",str(out/"policy")]
    transport = pack/"transport/run_transport.py"
    if transport.is_file():
        commands["transport"] = [sys.executable,str(transport),*common,"--out",str(out/"transport")]
        if real_go: commands["transport"] += ["--go",str(real_go)]
    # A custom binding is diagnostic only. The default uses the verified standard.
    target = pack/"target/run_target.py"
    if target.is_file():
        commands["target"] = [sys.executable,str(target),*common,"--out",str(out/"target")]
        if args.native:
            commands["target"].append("--native")
        if args.target_binding:
            commands["target"] += ["--binding", str(Path(args.target_binding).resolve(strict=True))]
        elif standard:
            sys.path.insert(0, str(pack / "target"))
            from commands import binding as command_binding
            binding = out / "target-binding.json"
            binding.write_text(json.dumps(command_binding(standard, args.rightkit, args.rightkit_commit),
                                          indent=2) + "\n", encoding="utf-8")
            commands["target"] += ["--binding", str(binding)]
            candidate["target_binding_sha256"] = digest(binding)
    for lane, runner in (("go_ssot", "history/run_go.py"), ("history", "history/run_history.py"), ("upstream", "upstream/run_upstream.py"),
                         ("consumers", "consumers/run_consumers.py"), ("hosted", "hosted/run_hosted.py"), ("evidence", "catalogue/evidence_cli.py")):
        commands[lane] = [sys.executable, str(pack / runner), *common, "--out", str(out / lane)]
        if lane in ("history", "upstream", "go_ssot"):
            commands[lane] += ["--parallel", str(args.parallel)]
            if real_go:
                commands[lane] += ["--go", str(real_go)]
        if args.native and lane not in ("evidence","hosted"):
            commands[lane].append("--native")
    if standard:
        commands["history"] += ["--standard", str(standard)]
    if args.previous_source:
        commands["history"] += ["--previous-source", str(args.previous_source.resolve(strict=True))]
    commands["upstream"] += ["--source", str(pack.parents[1]), "--timeout", str(max(1, args.timeout - 60))]
    for lane in ("consumers", "hosted"):
        if standard:
            commands[lane] += ["--standard", str(standard)]
        if args.rightkit:
            commands[lane] += ["--rightkit", str(args.rightkit.resolve())]
        if args.rightkit_commit:
            commands[lane] += ["--rightkit-commit", args.rightkit_commit]
    if args.disposable_product:
        commands["consumers"] += ["--disposable-product", str(args.disposable_product.resolve(strict=True))]
        if args.product_commit:
            commands["consumers"] += ["--product-commit", args.product_commit]
        if args.product_config:
            commands["consumers"] += ["--product-config", args.product_config]
    if args.interactive_windows:
        commands["consumers"].append("--interactive-windows")
    if args.linux_loop:
        if sys.platform != "linux":
            parser.error("--linux-loop requires a Linux host")
        commands["hosted"].append("--linux-loop")
    if args.hosted_artifact_dir:
        commands["hosted"] += ["--hosted-artifact-dir", str(args.hosted_artifact_dir.resolve())]
    if args.hosted_run:
        commands["hosted"] += ["--hosted-run", args.hosted_run, "--hosted-attempt", args.hosted_attempt]
    env = dict(os.environ, PYTHONUTF8="1", PYTHONDONTWRITEBYTECODE="1")
    if real_go:
        env["PATH"] = str(real_go.parent) + os.pathsep + env.get("PATH", "")
    execution = []
    def invoke(name, argv):
        at = time.monotonic()
        try:
            child_env = dict(env, GH_TOKEN=report_token) if report_token and name == "hosted" else env
            proc = subprocess.run(argv,cwd=pack,env=child_env,capture_output=True,encoding="utf-8",errors="replace",timeout=args.timeout)
            rc, stdout, stderr = proc.returncode, proc.stdout, proc.stderr
        except subprocess.TimeoutExpired as exc:
            rc = 124
            stdout = exc.stdout.decode(errors="replace") if isinstance(exc.stdout,bytes) else exc.stdout or ""
            stderr = "Coordinator deadline expired. Child fixture logs are retained. " + str(exc)
        (out/(name+".stdout.log")).write_text(stdout)
        (out/(name+".stderr.log")).write_text(stderr)
        return {"name":name,"argv":argv,"exit_code":rc,"duration_seconds":round(time.monotonic()-at,3),"stdout":name+".stdout.log","stderr":name+".stderr.log"}
    # Policy only scans files; it can run concurrently with engine processes.
    # The target lane runs afterwards so native bindings do not accidentally
    # compete with the engine's native qualification lane.
    with ThreadPoolExecutor(max_workers=2) as pool:
        futures = [pool.submit(invoke,name,argv) for name,argv in commands.items() if name in ("runtime", "policy")]
        for future in as_completed(futures): execution.append(future.result())
    if "transport" in commands: execution.append(invoke("transport",commands["transport"]))
    if "target" in commands: execution.append(invoke("target",commands["target"]))
    for name in ("history", "upstream", "consumers", "hosted", "evidence", "go_ssot"):
        execution.append(invoke(name, commands[name]))
    results = {}
    runner_errors = []
    if not candidate["source_binding_verified"]:
        runner_errors.append("Gate and standard must reproduce from the clean candidate revision")
    for command in execution:
        name = command["name"]
        path = out/name/"results.json"
        if not path.is_file():
            runner_errors.append(name+" produced no report; see "+name+".stderr.log")
            continue
        try:
            report = read_json(path)
        except (OSError, ValueError) as exc:
            runner_errors.append(f"{name}: unreadable report {exc}")
            continue
        if command["exit_code"] not in (0, 1, 2) or report.get("runner_errors"):
            runner_errors.append(f"{name} did not complete cleanly. See {name}/results.json")
        if report.get("candidate", {}).get("commit") != args.candidate_commit:
            runner_errors.append(name + " reported a different source commit")
            continue
        if normalize_platform(report.get("platform", {})) != normalize_platform({"os": platform.system(), "arch": platform.machine()}):
            runner_errors.append(name + " reported a different host")
            continue
        if name == "target" and not args.target_binding and report.get("binding_sha256") != candidate.get("target_binding_sha256"):
            runner_errors.append("Target command bindings changed during execution")
            continue
        if name == "consumers":
            candidate["rightkit_commit"] = report["candidate"].get("rightkit_commit")
            if "product" in report["candidate"]:
                candidate["product"] = report["candidate"]["product"]
        if command["exit_code"] and all(r.get("status") == "pass" for r in report.get("results", [])):
            runner_errors.append(name + " exited nonzero without a non-passing result")
        validation = result_errors(report,catalogue,suite_id,path.parent)
        if report.get("candidate",{}).get("binary_sha256") != artifacts["gate"]:
            validation.append("Candidate executable differs from coordinator")
        if validation:
            runner_errors.extend(name+": "+x for x in validation)
            continue
        if name == "hosted" and report.get("status") == "pass":
            proof = report.get("distribution")
            if not proof or candidate.get("rightkit_commit") != report["candidate"].get("rightkit_commit"):
                runner_errors.append("The original hosted evidence does not name the matched pair")
                continue
            candidate["distribution"] = distribution_identity(proof)
            candidate["distribution_consumption_verified"] = True
        for original in report["results"]:
            row = dict(original)
            cid = row["case_id"]
            if cid in results:
                runner_errors.append("Duplicate case supplied by independent runners: "+cid)
                continue
            row["evidence"] = [name + "/" + Path(rel).as_posix() for rel in row.get("evidence", [])]
            row["origin_run_id"] = report["run_id"]
            row["origin_report"] = name+"/results.json"
            results[cid] = row
    sys.path.insert(0, str(pack / "catalogue"))
    from bindings import evaluate
    host = normalize_platform({"os": platform.system(), "arch": platform.machine()}).split("/")[0]
    evaluate(catalogue, results, host)
    for case in catalogue["cases"]:
        if case["id"] in results: continue
        implemented = case.get("implementation",{}).get("status") == "implemented"
        reason = ("Registered executable did not produce a terminal result" if implemented else
                  "Specified control has no complete executable binding yet; source anchors and related phases do not count as coverage")
        if case.get("execution_kind") == "documentary": reason = "Outside gate runtime: review the dated owner instruction and actual action; no binary test can certify it"
        if case.get("required_for_current_delivery") is False and case.get("execution_kind") != "documentary":
            reason = "Deferred by the current delivery scope. Kept for traceability and excluded from qualification."
        results[case["id"]] = {"case_id":case["id"],"group_id":case["group_id"],"polarity":case["polarity"],
                              "status":"blocked" if implemented else "not_run","reason":reason,"observed":reason,"evidence":[],"scope":case.get("execution_kind","unspecified"),"gate_mocked":False}
    if suite_digest(pack) != suite_id: runner_errors.append("Suite source changed during execution")
    for name,path in (("gate",gate),("standard",standard),("go_toolchain",real_go)):
        if path and digest(path) != artifacts[name]: runner_errors.append(name+" executable changed during execution")
    artifact_set = artifact_identity(candidate)
    candidate["artifact_set_sha256"] = artifact_set
    rows = sorted(results.values(),key=lambda row:row["case_id"])
    counts = {status:sum(r["status"]==status for r in rows) for status in ("pass","fail","blocked","not_run")}
    required_counts, reference_count, status = acceptance_summary(catalogue["cases"], rows, host, runner_errors)
    report = {"schema":"rustright.acceptance-results/1","run_id":"coordinated-"+started.replace(":", "")+"-"+artifact_set[:10],
              "scope":"coordinated-acceptance","manifest_complete":True,"candidate":candidate,
              "platform":{"os":platform.system().lower(),"arch":platform.machine()},"suite_digest":suite_id,
              "started_at":started,"finished_at":now(),"duration_seconds":round(time.monotonic()-timer,3),"status":status,"full_qualification":False,
              "results":rows,"counts":counts,"current_required_counts":required_counts,"reference_only_count":reference_count,"commands":execution,"runner_errors":runner_errors,
              "coverage_note":"Every catalogue case is accounted for. The host result covers only its required controls. Release qualification requires separate verification of all shipped hosts."}
    report["interactive"] = any(r.get("interactive_host_witness") is True and r["status"] == "pass" for r in rows)
    paths = {p for row in rows for p in row.get("evidence", [])}
    paths.update(x["origin_report"] for x in rows if x.get("origin_report"))
    paths.update(command[key] for command in execution for key in ("stdout","stderr"))
    if (out / "target-binding.json").is_file():
        paths.add("target-binding.json")
    if (out/"candidate-build.json").is_file():
        paths.add("candidate-build.json")
    report["evidence_sha256"] = {rel:digest(out/rel) for rel in sorted(paths)}
    (out/"results.json").write_text(json.dumps(report,indent=2)+"\n")
    (out/"summary.txt").write_text(status.upper()+"\n"+json.dumps(counts)+"\n"+"\n".join(runner_errors)+"\n")
    print(json.dumps({"status":status,"counts":counts,"duration_seconds":report["duration_seconds"],"report":str(out/"results.json"),"runner_errors":runner_errors},indent=2))
    return 1 if status=="fail" else 2 if status=="incomplete" else 0


if __name__ == "__main__":
    raise SystemExit(main())
