"""Identity and validation shared by the acceptance runner and its tracker.

These checks protect the evidence system. They are not gate qualification.
"""
from pathlib import Path, PureWindowsPath
import ast
import csv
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
    for name in ("Right-Suite-Delivery-Matrix.csv", "apps-baseline.json", "target/requirements.txt"):
        if (root / name).is_file():
            paths.append(root / name)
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
    by_record = {r.get("id"): r for r in records}
    for record in records:
        rid = str(record.get("id"))
        if not record.get("original_text") or not record.get("provenance"):
            errors.append("SOURCE: " + rid + " lost original text or provenance")
        if not record.get("disposition"):
            errors.append("DISPOSITION: " + rid + " has no disposition")
        if record.get("gate_runtime_obligation") is False and record.get("coverage_status") != "not_runtime_scoped":
            errors.append("SCOPE: non-runtime record has a runtime binding status " + rid)
        direct = set(record.get("related_executable_case_ids", []))
        if record.get("gate_runtime_obligation") and not direct:
            errors.append("LINK: runtime record lacks a direct assertion " + rid)
        if direct - set(record.get("case_ids", [])) or any(by_case.get(i, {}).get("assertion_ids") for i in direct):
            errors.append("LINK: invalid direct assertion for " + rid)
        if set(record.get("group_ids", [])) - group_ids:
            errors.append("LINK: " + rid + " names an absent group")
        if set(record.get("case_ids", [])) - case_ids:
            errors.append("LINK: " + rid + " names an absent test case")
        for test_id in record.get("case_ids", []):
            if test_id in by_case and rid not in by_case[test_id].get("record_ids", []):
                errors.append("LINK: test " + test_id + " omits source " + rid)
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
        for rid in case.get("record_ids", []):
            if cid not in by_record.get(rid, {}).get("case_ids", []):
                errors.append("LINK: source " + rid + " omits test " + cid)
        if case.get("assertion_ids") is not None and case.get("implementation", {}).get("status") == "implemented":
            leaves = list(case["assertion_ids"])
            if (not leaves or len(set(leaves)) != len(leaves)
                    or case["implementation"].get("test_ids") != leaves):
                errors.append("BINDING: invalid assertion inventory for " + cid)
            if case.get("polarity") == "negative":
                base = by_case.get(case.get("paired_case_id"), {})
                if base.get("polarity") != "positive" or not base.get("assertion_ids"):
                    errors.append("BINDING: missing valid baseline for " + cid)
            # Check each selected platform independently. A Unix-only check can
            # supplement a portable test, but cannot be its only Windows witness.
            for host in ("linux", "macos", "windows"):
                if not applies(case, host):
                    continue
                required = leaves + case.get("host_assertion_ids", {}).get(host, [])
                if case.get("polarity") == "negative":
                    required += base.get("assertion_ids", []) + base.get("host_assertion_ids", {}).get(host, [])
                for leaf in required:
                    if not applies(by_case.get(leaf, {}), host):
                        errors.append("HOST: " + cid + " requires unavailable " + leaf + " on " + host)
            for host, extra in case.get("host_assertion_ids", {}).items():
                if host not in ("windows","macos","linux") or not applies(case, host) or not extra:
                    errors.append("BINDING: invalid host prerequisite for " + cid)
                leaves.extend(extra)
            for leaf in leaves:
                value = by_case.get(leaf, {})
                if value.get("assertion_ids") or value.get("implementation", {}).get("status") != "implemented":
                    errors.append("BINDING: " + cid + " needs an implemented direct assertion for " + leaf)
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


def normalize_platform(platform):
    name = str(platform.get("os", "")).lower()
    arch = str(platform.get("arch", "")).lower()
    return {"darwin":"macos", "win32":"windows"}.get(name, name) + "/" + {
        "amd64":"x86_64", "aarch64":"arm64"}.get(arch, arch)


def applies(case, host):
    targets = case.get("platforms", [])
    return not targets or host in [{"darwin":"macos", "windows-interactive":"windows"}.get(p,p) for p in targets]


def acceptance_summary(cases, rows, host, runner_errors):
    required = {c["id"] for c in cases if c.get("required_for_current_delivery") is not False
                and c.get("execution_kind") != "documentary" and applies(c, host)}
    selected = [row for row in rows if row["case_id"] in required]
    counts = {s: sum(r["status"] == s for r in selected) for s in sorted(STATUSES)}
    status = ("fail" if counts["fail"] or runner_errors else
              "incomplete" if counts["blocked"] or counts["not_run"] else "pass")
    return counts, len(rows) - len(selected), status


def artifact_identity(candidate):
    inputs = {k: v for k,v in candidate.items() if k != "artifact_set_sha256"}
    return hashlib.sha256(json.dumps(inputs, sort_keys=True, separators=(",",":")).encode()).hexdigest()


def distribution_identity(proof):
    identity = dict(run=proof["parent"]["run"], attempt=proof["parent"]["attempt"],
                    archive_sha256=proof["validation"]["archive_sha256"], artifact_sha256=proof["artifact"]["sha256"],
                    binaries=proof["binaries"])
    if proof.get("profile") == "linux-loop":
        identity.update(profile="linux-loop", consumer_sha256=proof["native"]["sha256"],
                        child_run=proof["children"]["linux"]["run"],
                        child_sha256=proof["children"]["linux"]["artifact"]["sha256"])
    return identity


def installed_errors(candidate, by_id, host):
    """Bind native admission and refusal to one installer and application revision."""
    positive = by_id.get("RK-INSTALLED-P", {})
    negative = by_id.get("RK-INSTALLED-N", {})
    if positive.get("status") != "pass":
        if negative.get("status") == "pass" or "product" in candidate:
            return ["APPLICATION: missing valid installation baseline"]
        return []
    try:
        app = candidate["product"]
        with (Path(__file__).resolve().parents[1] / "Right-Suite-Delivery-Matrix.csv").open(encoding="utf-8-sig") as f:
            names = {row["repository"] for row in csv.DictReader(f) if row["repository"] != "Orthic-Labs/legion"}
        info = positive["observed"]
        identity, receipt = info["identity"], info["receipt"]
        action = {"windows":"installed-qa-installed", "macos":"installed-qa-mounted"}[host]
        hashes = [app["config_sha256"], identity["seal"], identity["sha256"], info["receipt_file_sha256"],
                  receipt["runner"], receipt["journeys"], receipt["manifest"]["sha256"]]
        if (positive.get("origin_report") != "consumers/results.json" or
                app["repository"] not in names or not app["config"] or app != info["application"]
                or any(not re.fullmatch("[0-9a-f]{40}", app[k]) for k in ("commit","tree"))
                or not all(re.fullmatch("[0-9a-f]{64}", h) for h in hashes)
                or not receipt["required"] or not receipt["checks"] or not receipt["run"]
                or not receipt["execution"]["runnerPids"] or not identity["installer"]
                or not identity["release"] or receipt["tree"] != app["tree"] or receipt["platform"] != host
                or info["installation"] != action or identity["commit"] != app["commit"]
                or info["binary"] != candidate["binary_sha256"] or info["engine"] != candidate["commit"]
                or info["rightkit"] != candidate["rightkit_commit"]):
            return ["APPLICATION: installed QA and the selected source, engine, platform or package differ"]
        if negative.get("status") == "pass":
            fault = negative["observed"]
            if (fault["application"] != app or fault["identity"] != identity or fault["restored"] is not True
                    or fault["decision"]["code"] != "QA_ADMISSION_REFUSED" or fault["decision"]["status"] != "refused"
                    or negative.get("origin_report") != "consumers/results.json"):
                return ["APPLICATION: missing receipt refusal does not match the admitted package"]
    except (KeyError, TypeError, ValueError, OSError) as exc:
        return ["APPLICATION: invalid product evidence " + str(exc)]
    return []


def identity_errors(report, root, by_id):
    """Check the actual build records and joined receipts, including the native pair."""
    errors = []
    candidate = report["candidate"]
    artifacts = candidate.get("artifacts", {})
    hashes = report.get("evidence_sha256", {})
    def sha(value):
        return isinstance(value, str) and bool(re.fullmatch(r"[0-9a-f]{64}", value))
    if (not isinstance(artifacts, dict) or artifacts.get("gate") != candidate.get("binary_sha256")
            or not all(sha(x) for x in artifacts.values())
            or not re.fullmatch(r"[0-9a-f]{40}", str(candidate.get("commit", "")))
            or candidate.get("artifact_set_sha256") != artifact_identity(candidate)):
        return ["IDENTITY: candidate or artifact set differs from the recorded identity"]
    if candidate.get("source_binding_verified") is True:
        if not artifacts.get("standard") or not artifacts.get("go_toolchain") or "candidate-build.json" not in hashes:
            errors.append("IDENTITY: missing independent build evidence")
        elif root:
            try:
                build = read_json(safe_relative(root, "candidate-build.json"))
                if (build["commit"] != candidate["commit"] or not re.fullmatch("[0-9a-f]{40}", build["tree"])
                        or any(build["files"][k]["sha256"] != artifacts[k] or
                               build["files"][k]["rebuilt_sha256"] != artifacts[k] for k in ("gate","standard"))):
                    errors.append("IDENTITY: independent rebuild differs")
            except (OSError, ValueError, KeyError, TypeError) as exc:
                errors.append("IDENTITY: unreadable rebuild " + str(exc))
    errors.extend(installed_errors(candidate, by_id, normalize_platform(report["platform"]).split("/")[0]))
    targets = [row for cid,row in by_id.items() if cid.startswith("TARGET-") and row.get("status") == "pass"]
    if targets and candidate.get("custom_target_binding") is not True:
        expected = candidate.get("target_binding_sha256")
        if not sha(expected) or hashes.get("target-binding.json") != expected:
            errors.append("IDENTITY: the selected target binding is missing or changed")
        if root:
            try:
                binding = read_json(safe_relative(root, "target-binding.json"))
                target = read_json(safe_relative(root, "target/results.json"))
                if (target["binding_sha256"] != expected or binding["status"] != "bound" or
                        any(row.get("origin_report") != "target/results.json" for row in targets)):
                    errors.append("IDENTITY: target results refer to a different binding")
                if any(row["case_id"].startswith("TARGET-PLAN-") for row in targets):
                    plan = read_json(safe_relative(root, "target/work/accepted-plan.json"))
                    if (plan["standard"] != {"identity": artifacts["standard"], "revision":candidate["commit"]}
                            or "target/work/accepted-plan.json" not in hashes):
                        errors.append("IDENTITY: plan did not use the selected checker and engine")
            except (OSError, ValueError, KeyError, TypeError) as exc:
                errors.append("IDENTITY: unreadable target evidence " + str(exc))
    hosted = [row for cid,row in by_id.items() if cid.startswith("HOSTED-")]
    verified = candidate.get("distribution_consumption_verified") is True
    if verified != bool(hosted and all(r.get("status") == "pass" for r in hosted)):
        errors.append("DISTRIBUTION: claim and hosted qualification observations differ")
    if not verified:
        if "distribution" in candidate:
            errors.append("DISTRIBUTION: unexpected unverified archive identity")
        return errors
    try:
        identity = candidate["distribution"]
        host = normalize_platform(report["platform"]).split("/")[0]
        pairs = identity["binaries"]
        loop = identity.get("profile") == "linux-loop"
        required = {"linux"} if loop else {"linux", "windows", "macos"}
        if loop and (host != "linux" or not sha(identity["consumer_sha256"]) or not sha(identity["child_sha256"])
                     or not re.fullmatch("[1-9][0-9]*", identity["child_run"])
                     or identity["run"] == identity["child_run"] or len(identity["archive_sha256"]) != 2):
            errors.append("DISTRIBUTION: expected a Linux parent and an independent Linux cache child")
        if (set(pairs) != required or any(len(v)!=2 or not all(map(sha,v)) for v in pairs.values())
                or pairs[host] != [artifacts["gate"], artifacts["standard"]]
                or not re.fullmatch("[0-9a-f]{40}", candidate["rightkit_commit"])
                or not sha(identity["artifact_sha256"]) or not identity["archive_sha256"]
                or not all(map(sha, identity["archive_sha256"]))
                or not all(re.fullmatch("[1-9][0-9]*", identity[k]) for k in ("run", "attempt"))
                or any(r.get("origin_report") != "hosted/results.json" or
                       "hosted/verification.json" not in r.get("evidence",[]) for r in hosted)):
            errors.append("DISTRIBUTION: invalid or unmatched native pair or archive identity")
        if root:
            verifier = read_json(safe_relative(root, "hosted/verification.json"))
            original = read_json(safe_relative(root, "hosted/results.json"))
            proof = verifier["proof"]
            if (verifier["status"] != "pass" or original["distribution"] != proof or
                    proof["parent"]["head"] != candidate["rightkit_commit"] or
                    distribution_identity(proof) != identity):
                errors.append("DISTRIBUTION: evidence differs from the original hosted receipt")
            selected = ("linux",) if loop else ("windows", "macos")
            if set(proof["children"]) != set(selected):
                errors.append("DISTRIBUTION: unexpected set of hosted dispatch children")
            extra = [proof["native"]] if loop else []
            if loop:
                parent, child = proof["parent"], proof["children"]["linux"]
                if (set(parent["jobs"]) != {"candidate-admission", "packaged-launcher (ubuntu-24.04)", "qualified"}
                        or set(child["jobs"]) != {"cache-a", "cache-b", "cache-c"} or child["dispatch_count"] != 1
                        or proof["validation"].get("profile") != "linux-loop"
                        or proof["validation"]["binaries"] != pairs["linux"]
                        or proof["validation"]["identical_payload"] is not True
                        or proof["validation"]["verified"] is not True):
                    errors.append("DISTRIBUTION: missing Linux package, dispatch, cache or repack observations")
            for item in [proof["artifact"], *extra, *(proof["children"][h]["artifact"] for h in selected)]:
                name = "hosted/" + item["name"] + ".zip"
                if hashes.get(name) != item["sha256"]:
                    errors.append("DISTRIBUTION: hosted artifact missing or changed " + name)
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
        errors.append("DISTRIBUTION: invalid or missing receipt " + str(exc))
    return errors


def result_errors(report, catalogue, expected_digest, evidence_root=None):
    errors = []
    if not isinstance(report,dict):
        return ["SCHEMA: report must be an object"]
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
    if not isinstance(candidate,dict) or not isinstance(platform,dict):
        return errors
    host = normalize_platform(platform).split("/")[0]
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
            if not applies(case, host):
                errors.append("PROOF: case cannot pass on this host: " + cid)
            if "windows-interactive" in case.get("platforms",[]) and row.get("interactive_host_witness") is not True:
                errors.append("PROOF: missing interactive desktop observation for " + cid)
            implementation = case.get("implementation", {}).get("status")
            if implementation != "implemented":
                errors.append("PROOF: unimplemented or partial case claims a pass: " + cid)
            if not row.get("observed") or not row.get("evidence"):
                errors.append("PROOF: no observation or evidence for " + cid)
            if (row.get("gate_mocked") is True or (report.get("scope") == "coordinated-acceptance"
                    and not report.get("synthetic_component_input_only") and row.get("gate_mocked") is not False)):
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
        if report.get("synthetic_component_input_only") is not True:
            interactive = any(r.get("interactive_host_witness") is True and r.get("status") == "pass" for r in rows)
            if interactive != (report.get("interactive") is True) or (interactive and host != "windows"):
                errors.append("PROOF: interactive desktop identity differs from terminal witnesses")
            errors.extend(identity_errors(report, evidence_root, by_id))
            if host not in {"windows","macos","linux"}:
                errors.append("IDENTITY: unsupported coordinator host " + host)
            if "counts" not in report or any(r.get("status") not in STATUSES for r in rows):
                errors.append("COUNTS: missing counts or unknown terminal state")
            else:
                summary = acceptance_summary(by_case.values(), rows, host, report.get("runner_errors"))
                if summary != (report.get("current_required_counts"), report.get("reference_only_count"), report.get("status")):
                    errors.append("COUNTS: required controls or terminal status differ from observations")
        for row in rows:
            cid = row["case_id"]
            case = by_case.get(cid, {})
            if row.get("status") == "pass" and case.get("assertion_ids"):
                leaves = list(case["assertion_ids"])
                if case["polarity"] == "negative":
                    baseline = by_case[case["paired_case_id"]]
                    leaves = list(dict.fromkeys(baseline.get("assertion_ids", []) + leaves))
                leaves.extend(case.get("host_assertion_ids",{}).get(host,[]))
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
                                    original.get("suite_digest") != expected_digest or
                                    normalize_platform(original["platform"]) != normalize_platform(platform) or
                                    original.get("synthetic_component_input_only") is True or
                                    ("standard_sha256" in source and source["standard_sha256"] != candidate["artifacts"].get("standard")) or
                                    (origin == "consumers/results.json" and source.get("product") != candidate.get("product")) or
                                    ("rightkit_commit" in source and source["rightkit_commit"] != candidate.get("rightkit_commit"))):
                                errors.append("IDENTITY: runner evidence mismatch in " + origin)
                            unique = {r["case_id"]:r for r in original["results"]}
                            if len(unique) != len(original["results"]):
                                errors.append("DUPLICATE: repeated original observation in " + origin)
                            origins[origin] = (original.get("run_id"), unique)
                        run_id, originals = origins[origin]
                        original = originals.get(cid, {})
                        files = [origin.split("/")[0] + "/" + f.replace(chr(92), "/") for f in original.get("evidence", [])]
                        if (row.get("origin_run_id") != run_id or original.get("status") != "pass"
                                or any(row.get(k) != original.get(k) for k in (
                                    "observed", "gate_mocked", "interactive_host_witness", "polarity", "scope",
                                    "baseline_passed", "expected_refusal", "observed_refusal"))
                                or set(files) != set(row.get("evidence", []))):
                            errors.append("EVIDENCE: original runner observation differs for " + cid)
                    except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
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
