"""Pinned RightKit workflow, evidence verifier and two-home Rustup controls."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
from tempfile import TemporaryDirectory

from consumer_support import Blocked


HERE = Path(__file__).resolve().parent


def _sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _invoke(r, operation, repo):
    result = r.run(["node", HERE / "workflow.mjs", operation, r.root, repo], cwd=repo,
                   env={"GH_REPO": "", "GH_PROMPT_DISABLED": "1"})
    if result.returncode:
        raise RuntimeError(f"RightKit {operation} failed: {result.stderr}")
    return json.loads(result.stdout)


def _complete(doc, commit):
    """Check the caller's contract independently of the rendered-byte comparison."""
    trigger = doc["on"]
    inputs = trigger["workflow_dispatch"]["inputs"]
    steps = doc["jobs"]["check"]["steps"]
    checkout = next(i for i, step in enumerate(steps)
                    if step.get("with", {}).get("repository") == "bogusyogi/rustright")
    guard = steps[1]
    source, go, build = steps[checkout:checkout + 3]
    return (
        list(trigger) == ["workflow_dispatch"]
        and set(inputs) == {"request_id", "expected_sha", "expected_tree"}
        and all(spec["required"] == "true" for spec in inputs.values())
        and doc["permissions"] == {"contents": "read"}
        and "${{ inputs.request_id }}" in doc["run-name"]
        and steps[0]["with"]["ref"] == "${{ inputs.expected_sha }}"
        and guard["env"]["RIGHT_GIT_EXPECTED_TREE"] == "${{ inputs.expected_tree }}"
        and "git rev-parse 'HEAD^{tree}'" in guard["run"] and "exit 1" in guard["run"]
        and source["with"]["ref"] == commit and source["with"]["persist-credentials"] == "false"
        and re.fullmatch(r"actions/setup-go@[0-9a-f]{40}", go["uses"]) is not None
        and all(part in build["run"] for part in (
            "go build -trimpath", "-X main.commit=" + commit, "./standard",
            "floor.json", "RK_GATE=", "GATE_HOME="))
        and all("if" not in s for s in (source, go, build))
        and any("rightkit-gate --to preflight --commit HEAD" in s.get("run", "")
                for s in steps[checkout + 3:])
    )


def journey_workflow(r):
    repo = r.out / "fixture"
    directory = repo / ".github" / "workflows"
    directory.mkdir(parents=True)
    if r.run(["git", "init", "-q"], cwd=repo).returncode:
        raise RuntimeError("Could not isolate the workflow fixture")
    manifest = dict(schemaVersion=1, compile="github-actions-only", lanes=["ci"],
                    matrix=dict(os=["macos-latest", "windows-2025"], node=["26"]),
                    packageManager="pnpm@12.29.0", templateVersion="1.0.0")
    (repo / ".rightgit.json").write_text(json.dumps(manifest), encoding="utf-8")
    version = json.loads((r.root / "packages/release/package.json").read_text(encoding="utf-8"))["version"]
    package = {"name": "gate-node", "devDependencies": {"@rightkit/release": version}}
    (repo / "package.json").write_text(json.dumps(package), encoding="utf-8")
    file = directory / "ci.yml"
    generated = _invoke(r, "generate", repo)
    content = generated["content"]

    def compare(source, expected):
        file.write_bytes(source.encode("utf-8"))
        reply = _invoke(r, "compare", repo)
        exact = (reply["ok"] and not reply["errors"]
                 and reply["findings"] == [{"filename": "ci.yml", "status": expected}])
        return exact, reply["document"]

    matched, doc = compare(content, "match")
    valid = (matched and generated["pin"]["commit"] == generated["door"] == r.commit
             and _complete(doc, r.commit))
    r.check("RK-WORKFLOW-P", valid, f"ci.yml comparison matched={matched}, pin={generated['pin']['commit']}, "
            f"expected={r.commit}, sha256={_sha(file)}")
    if valid:
        second = _invoke(r, "generate", repo)
        r.check("RK-WORKFLOW-STABLE-P", generated == second,
                f"Independent render byte equality={content == second['content']}")
    else:
        r.block("RK-WORKFLOW-STABLE-P", "The generated caller did not pass its baseline")
    controls = [
        ("TRIGGER", "\non:\n", "\non:\n  push: {}\n"),
        ("PIN", "ref: " + r.commit, "ref: " + hashlib.sha1(b"foreign engine").hexdigest()),
        ("PERMISSION", "\npermissions:\n  contents: read", "\npermissions:\n  contents: write"),
    ]
    for key, before, after in controls:
        cid = f"RK-WORKFLOW-{key}-N"
        if not valid:
            r.block(cid, "The generated caller did not pass its baseline")
            continue
        if content.count(before) != 1:
            r.check(cid, False, f"Expected exactly one {key} mutation point")
            continue
        changed = content.replace(before, after, 1)
        mismatch, mutated = compare(changed, "mismatch")
        mutation_hash = _sha(file)
        repaired, original = compare(content, "match")
        r.check(cid, mismatch and not _complete(mutated, r.commit) and repaired and original == doc,
                f"{key} drift mismatch={mismatch}, restored match={repaired}, mutated sha256={mutation_hash}")


def journey_verifier(r):
    # The production verifier's isolated inputs are synthetic. Never import
    # these native reports into the qualification evidence.
    result = r.run(["node", "--test-reporter=tap", "scripts/ci/gate-qualification.test.mjs"])
    passed = re.findall(r"^\s*ok \d+ - (.+)$", result.stdout, flags=re.MULTILINE)
    counts = {k: int(n) for k, n in re.findall(r"^# (\w+) (\d+)$", result.stdout, flags=re.MULTILINE)}
    complete = (result.returncode == 0 and len(passed) == counts.get("tests") == counts.get("pass")
                and all(counts.get(key) == 0 for key in ("fail", "cancelled", "skipped", "todo")))
    baseline = "matched distribution proof accepts a complete pair and refuses stale, partial, skipped and substituted evidence"
    r.check("RK-VERIFIER-P", complete and baseline in passed,
            f"Isolated RightKit verifier controls: {counts}, complete-pair assertion passed={baseline in passed}")
    required = {
        "altered archive", "altered downloadable engine", "stale source", "different attempt",
        "producer-only proof", "skipped required phase with recomputed digest",
        "missing route assertion with recomputed digest", "wrong native archive with recomputed digest",
        "toolchain uses another candidate", "toolchain observer was substituted",
    }
    missing = sorted(required.difference(passed))
    r.check("RK-VERIFIER-IDENTITY-N", complete and baseline in passed and not missing,
            f"Exact-identity negative verifier controls={len(required)}, missing={missing}, exit={result.returncode}")


def _read(file):
    return json.loads(file.read_text(encoding="utf-8"))


def _toolchain_results(r, proof, probe, floor, proc):
    """Reconcile independent observer events with the packaged launcher's reports."""
    for file in sorted(proof.iterdir()):
        if file.is_file():
            r.logs.append(file.relative_to(r.out.parent).as_posix())
    pre = _read(proof / "preflight-state.json")
    reply = json.loads(_read(proof / "preflight.json")["stdout"])
    attempts = [json.loads(line) for line in pre["ledger"].splitlines()]
    starts = [row for row in attempts if row["kind"] == "rustup-start"]
    disabled = bool(starts) and all(row["auto_install_set"] and row["auto_install"] == "0" for row in starts)
    missing = re.search("not installed|not available|no installed toolchain", pre["log"], re.I)
    r.check("RK-TOOLCHAIN-PREFLIGHT-N",
            disabled and bool(missing) and pre["installed"] == [] and pre["check"]["status"] == "fail"
            and reply["door"]["exit_code"] == 1 and not reply.get("jobs") and not reply.get("go_qa"),
            f"Missing-pin check={pre['check']['status']}, probes={len(starts)}, all disabled={disabled}, installed={pre['installed']}")
    if proc.returncode:
        raise RuntimeError("RightKit toolchainJourney failed: " + proc.stderr[-1500:])

    report = _read(proof / "report.json")
    refusal = _read(proof / "first.stdout.json")
    state = _read(proof / "interrupted-state.json")
    ledger = proof / "rustup.jsonl"
    rows = [json.loads(line) for line in ledger.read_text(encoding="utf-8").splitlines()]
    installers = [row for row in rows if row.get("auto_install_set") is False]
    first, second = [row for row in installers if row["kind"] == "rustup-start"]
    failed, recovered = [row for row in installers if row["kind"] == "rustup-exit"]
    progress = report["interruption"]["after_progress"]
    actual = any(row["kind"] == "rustup-progress" and row["pid"] == first["pid"]
                 and row["message"] == progress for row in installers)
    marker = report["installed_marker"]
    r.check("RK-TOOLCHAIN-INTERRUPT-N",
            actual and failed["pid"] == first["pid"] and failed["code"] != 0
            and refusal["commit"] == report["commit"] and refusal["door"]["exit_code"] != 0
            and "toolchain the commit pins could not be installed" in refusal.get("error", "")
            and not refusal.get("jobs") and not refusal.get("go_qa")
            and all(state["interrupted"][k] == failed[k] and state["successor"][k] == second[k]
                    for k in ("kind", "pid", "child_pid", "time_ms", "cwd"))
            and failed["time_ms"] <= second["time_ms"] <= state["observed_ms"] < recovered["time_ms"]
            and state["marker"] == marker["file"] and state["exists"] is False,
            f"Progress={progress}, exit={failed['code']}, success marker before recovery={state['exists']}")
    success = _read(proof / "successor.stdout.json")
    installed = Path(marker["file"])
    check = next(c for c in success["class_a"]["checks"] if c["id"] == "pinned-rustc-version")
    compiler = Path(check["log"]).read_text(encoding="utf-8")
    r.record({"installed": _read(installed), "sha256": _sha(installed), "rustc": compiler})
    r.check("RK-TOOLCHAIN-P",
            report["engine"] == r.commit and report["pin"] == "1.100.1"
            and report["recovery"] == report["cross_home_reuse"] == "pass"
            and report["max_active_installers"] == report["completed_installations"] == 1
            and report["installer_attempts"] == 2 and len(set(report["homes"])) == 2
            and recovered["pid"] == second["pid"] and recovered["code"] == 0
            and success["door"]["engine_sha256"] == _sha(r.gate)
            and check["status"] == "pass" and re.search(r"^rustc 1\.100\.1\b", compiler, re.MULTILINE)
            and report["probe_sha256"] == _sha(probe) and report["floor_sha256"] == _sha(floor)
            and marker["sha256"] == _sha(installed) and report["ledger_sha256"] == _sha(ledger),
            f"Pin {report['pin']}, two homes, attempts={report['installer_attempts']}, "
            f"successful installations={report['completed_installations']}, reuse={report['cross_home_reuse']}")


def journey_toolchain(r):
    if not r.native:
        raise Blocked("Use --native for a real Rustup download into an initially empty temporary home")
    for name in ("go", "rustup", "rustc"):
        if not shutil.which(name):
            raise Blocked(f"Missing required native tool {name}")
    from packaged import pack_release
    package, archive, digest, _ = pack_release(r)
    suffix = ".exe" if os.name == "nt" else ""
    with TemporaryDirectory(prefix="rk-c05-") as temp:
        work = Path(temp).resolve()
        probe = work / ("probe" + suffix)
        build = r.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", probe, "./cmd/probe"],
                      cwd=HERE.parents[2] / "testkit", timeout=300)
        if build.returncode:
            raise RuntimeError("Cannot build the Rustup observer: " + build.stderr)
        for name in ("home", "cargo", "gate-bin", "gate-home"):
            (work / name).mkdir()
        gate = work / "gate-bin" / ("gate" + suffix)
        shutil.copy2(r.gate, gate)
        floor = work / "gate-home" / "floor.json"
        floor.write_text(json.dumps({"cmd": [str(r.standard)], "sha256": [_sha(r.standard)]}), encoding="utf-8")
        env = dict(GITHUB_ACTIONS="true", RUNNER_TEMP=str(work), GATE_HOME=str(floor.parent),
                   RK_GATE=str(gate), CARGO_HOME=str(work / "cargo"), HOME=str(work / "home"),
                   USERPROFILE=str(work / "home"), XDG_CACHE_HOME=str(work / "home" / ".cache"),
                   LOCALAPPDATA=str(work / "home" / "Local"))
        r.record({"archive_sha256": digest, "gate_sha256": _sha(gate), "probe_sha256": _sha(probe),
                  "standard_sha256": _sha(r.standard)})
        proof = r.out / "proof"
        try:
            proc = r.run(["node", HERE / "toolchain.mjs", r.root, package, r.commit, probe],
                         cwd=work, env=env, timeout=600)
        finally:
            raw = work / "gate-proof" / "toolchain"
            if raw.is_dir():
                shutil.copytree(raw, proof)
        if not (proof / "preflight-state.json").is_file():
            raise RuntimeError("Missing preflight witness: " + proc.stderr[-1500:])
        if _sha(archive) != digest:
            raise RuntimeError("Packed release changed during the native toolchain journey")
        _toolchain_results(r, proof, probe, floor, proc)
