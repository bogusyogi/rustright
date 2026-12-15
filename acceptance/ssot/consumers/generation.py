"""Exercise RightKit's checked-out public generator, including committed drift."""
from __future__ import annotations

import copy
import hashlib
import json
from pathlib import Path
import sys

# Commits are local to the disposable test repo. The real planner discovers
# tracked manifests, lockfiles and frontend inputs via git ls-files.
APP = {
    "src-tauri/Cargo.toml": (
        '[workspace]\n\n[package]\nname = "ssot-app"\nversion = "0.1.0"\nedition = "2021"\n'
    ),
    "src-tauri/Cargo.lock": 'version = 4\n\n[[package]]\nname = "ssot-app"\nversion = "0.1.0"\n',
    "src-tauri/src/lib.rs": "#[test]\nfn app_contract() { assert_eq!(2 + 2, 4); }\n",
    "src-tauri/tauri.conf.json": '{"build":{"frontendDist":"../dist"}}\n',
    "package.json": '{"name":"ssot-app","private":true,"devDependencies":{"vite":"8.0.0"}}\n',
    "pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
    "index.html": '<main id="app"></main>\n',
    "src/main.js": "document.getElementById('app').textContent = 'SSOT';\n",
}


def journey_generation(r):
    repo = r.out / "app"
    repo.mkdir()
    gate = repo / "gate.json"
    lock = repo / "src-tauri/Cargo.lock"

    def git(*args):
        p = r.run(["git", "-c", "core.autocrlf=false", "-c", "user.name=SSOT",
                   "-c", "user.email=ssot@example.invalid", "-c", "commit.gpgSign=false",
                   *args], cwd=repo)
        if p.returncode:
            raise RuntimeError(f"git {args[0]} failed: {p.stderr}")
        return p.stdout.strip()

    def commit(label):
        git("add", "-A")
        git("commit", "-m", label)
        git("rev-parse", "HEAD")

    def sync(check=False):
        cli = r.root / "packages/release/cli/right-release.mjs"
        args = ["node", str(cli), "sync", "--repo", str(repo), "--json"]
        if check:
            args.append("--check")
        p = r.run(args, cwd=repo)
        return p.returncode, json.loads(p.stdout)

    for name, content in APP.items():
        path = repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content.encode())
    git("init", "-q", "-b", "main")
    commit("Initial app and lock")
    code, first = sync()
    if code or not gate.is_file() or first["blockers"]:
        raise RuntimeError(f"RightKit sync failed to generate gate.json: {first}")
    commit("Commit generated gate and toolchain")
    original = gate.read_bytes()
    digest = hashlib.sha256(original).hexdigest()
    doc = json.loads(original)
    git("show", "HEAD:gate.json")
    ws, = doc["workspaces"]
    tests = [row["cmd"] for row in ws["tests"]]
    checks = {row["id"] for row in doc["checks"]}
    code, result = sync(check=True)
    baseline = (
        code == 0 and result["clean"] and not result["actions"] and not result["blockers"]
        and ws["dir"] == "src-tauri" and ws["kind"] == "cargo"
        and {"standard", "fmt-" + ws["id"], "lock-" + ws["id"]} <= checks
        and ws["b"] and ws["build"] and len(tests) == 2
        and all("cargo test " in cmd and "--no-fail-fast" in cmd for cmd in tests)
        and [row["outputs"] for row in ws["setup"]] == [["../node_modules"], ["../dist"]]
    )
    r.check("RK-GENERATE-P", bool(baseline),
            f"gate.json sha256={digest}, checks={sorted(checks)}, tests={tests}, check={result}")
    if not baseline:
        from consumer_support import Blocked
        raise Blocked("No clean application plan for mutation controls")
    code, again = sync()
    r.check("RK-GENERATE-STABLE-P", code == 0 and not again["written"]
            and not again["blockers"] and gate.read_bytes() == original,
            f"Second sync: {again}, gate.json sha256={hashlib.sha256(gate.read_bytes()).hexdigest()}")

    # The drift check must reject *only* gate.json and repairing the one
    # omitted item with sync must give exactly the original declaration.
    for kind in ("TEST", "OUTPUT"):
        changed = copy.deepcopy(doc)
        workspace = changed["workspaces"][0]
        if kind == "TEST":
            omitted = workspace["tests"].pop()
        else:
            omitted = workspace["setup"][1].pop("outputs")
        gate.write_bytes((json.dumps(changed, ensure_ascii=False, indent=2) + "\n").encode())
        commit("Remove a required " + kind.lower())
        git("show", "HEAD:gate.json")
        before = gate.read_bytes()
        code, drift = sync(check=True)
        refused = (code == 1 and not drift["clean"] and not drift["blockers"]
                   and [a["file"] for a in drift["actions"]] == ["gate.json"]
                   and gate.read_bytes() == before)
        rc, repair = sync()
        repaired = (rc == 0 and repair["written"] == ["gate.json"] and gate.read_bytes() == original)
        r.check("RK-GENERATE-MISSING-" + kind + "-N", refused and repaired,
                f"Removed {omitted!r}, comparison={drift}, repair={repair}, exact={repaired}")
        gate.write_bytes(original)
        commit("Restore gate declaration")

    lock.unlink()
    commit("Remove committed Cargo.lock")
    code, missing = sync(check=True)
    refused = (code == 1 and not missing["clean"] and not lock.exists()
               and any(b["rule"] == "R1-lock-missing" and "src-tauri/Cargo.lock" in b["message"]
                       for b in missing["blockers"]) and gate.read_bytes() == original)
    r.check("RK-GENERATE-MISSING-LOCK-N", refused, f"Missing lock check: {missing}")
    lock.write_bytes(APP["src-tauri/Cargo.lock"].encode())
    commit("Restore exact Cargo.lock")
    code, final = sync(check=True)
    r.check("RK-GENERATE-REPAIR-P", code == 0 and final["clean"] and not final["blockers"]
            and not final["actions"] and gate.read_bytes() == original and not git("status", "--porcelain"),
            f"Restored lock check: {final}, gate.json sha256={hashlib.sha256(gate.read_bytes()).hexdigest()}")


BINDING = Path(__file__).with_name("required-suites.binding.json")
REQUIRED = (
    "test:rust:desktop-app-template/qa-e2e:rightapp-qa-e2e",
    "test:rust:e2e-app:rke2e-engine",
)
SEAMS = {
    "SEAM-01-source": "Real clean RightKit candidate source is selected",
    "SEAM-02-generate": "Actual generator emits its real step list",
    "SEAM-03-complete-plan": "Both required Rust qualification suites are retained in generated plan",
    "SEAM-04-valid-verifier": "Actual consumer accepts complete generated plan",
    "SEAM-05-missing-desktop": "Actual consumer refuses omitted desktop-app-template QA suite",
    "SEAM-06-missing-rke2e": "Actual consumer refuses omitted e2e-app engine suite",
    "SEAM-07-same-count-substitution": "Same-count stage ID substitution is refused by actual consumer",
}
MUTATIONS = {
    "SEAM-05-missing-desktop": REQUIRED[0],
    "SEAM-06-missing-rke2e": REQUIRED[1],
    "SEAM-07-same-count-substitution": REQUIRED[0],
}


def _refusal(suite):
    return "right-release steps: missing required qualification stage " + suite


def case_definitions():
    rows = []
    for cid, title in SEAMS.items():
        row = dict(
            id=cid, group_id="B02", family_id="T8", title=title,
            polarity="negative" if cid in MUTATIONS else "positive",
            setup="Clean committed RightKit checkout with its production release CLI, Cargo and smol-toml.",
            action=title,
            expected="Compare the generated qualification plan to the actual checkout, including both required installed-QA identities.",
            oracle="Command exits, SHA-256 of the complete accepted plan and named omission diagnostics for single-fault mutations.",
            execution_kind="real-consumer", required_for_current_delivery=True,
            implementation=dict(status="implemented", file="consumers/generation.py", function="journey_seam",
                                test_ids=[cid], binding="consumers/required-suites.binding.json"),
            platforms=["windows", "macos"], qualified_platforms=[],
            qualification_limit="Planning and validation only. Installed QA, package production and publication require separate evidence.",
        )
        if cid in MUTATIONS:
            row.update(requires_valid_baseline=True, paired_positive="SEAM-04-valid-verifier",
                       expected_refusal=_refusal(MUTATIONS[cid]))
        rows.append(row)
    return rows


def _steps(r, action, plan=None):
    binding = json.loads(BINDING.read_text(encoding="utf-8"))
    if binding.get("status") != "bound" or binding.get("stage_ids_path") != ["stages"]:
        raise ValueError("Expected the reviewed RightKit qualification-plan binding")
    values = dict(host=sys.platform, repo=str(r.root), plan=str(plan))
    argv = [part.format(**values) for part in binding[action]]
    return r.run(argv, cwd=r.root, timeout=getattr(r, "timeout", 180))


def _generate(r):
    p = _steps(r, "generate")
    if p.returncode:
        return None, f"RightKit steps exited {p.returncode}: {p.stderr.strip()}"
    try:
        doc = json.loads(p.stdout)
    except ValueError as exc:
        return None, f"RightKit steps produced invalid JSON: {exc}"
    if (not isinstance(doc, dict) or doc.get("schema") != "rightkit.qualification-plan/1"
            or doc.get("source", {}).get("commit") != r.pin or doc.get("platform") != sys.platform
            or not isinstance(doc.get("stages"), list)):
        return None, "Expected a real qualification plan for this commit and host"
    gate = doc.get("gate", {})
    checks = {row["id"] for row in gate.get("checks", [])}
    trusted = [row["id"] for row in doc.get("trustedPreflight", []) if row.get("cwd") == "trusted-root"]
    if (not {"app-rules", "rustfmt", "cargo-metadata", "node-check", "secret-scan"} <= checks
            or "generated-docs" not in trusted or not gate.get("workspaces")):
        return None, "Generated plan lacks mandatory preflight or workspace obligations"
    plan = r.out / "plan.json"
    plan.write_bytes(p.stdout.encode())
    r.logs.append(plan.relative_to(r.out.parent).as_posix())
    return doc, f"RightKit generated {len(checks)} checks, {len(gate['workspaces'])} workspaces, trusted checks {trusted}"


def _stage_errors(r, plan):
    errors = []
    for suite, app, wanted in (
        (REQUIRED[0], "desktop-app-template", ["J-001", "J-release"]),
        (REQUIRED[1], "e2e-app", ["J-001", "J-002", "J-003"]),
    ):
        matches = [s for s in plan["stages"] if s.get("id") == suite]
        if len(matches) != 1:
            errors.append(f"{suite} occurs {len(matches)} times")
            continue
        stage = matches[0]
        _, _, folder, crate = suite.split(":")
        manifest = app + "/journeys.toml"
        config = app + "/right-release.config.json"
        if (stage.get("kind") != "installed-qa" or stage.get("crate") != crate
                or stage.get("manifest") != manifest or stage.get("config") != config
                or stage.get("manifestSha256") != hashlib.sha256((r.root / manifest).read_bytes()).hexdigest()):
            errors.append(f"Wrong application binding for {suite}")
        for platform in ("win", "mac"):
            target = stage.get("targets", {}).get(platform, {})
            expected = ["right-release", "qa", "--stage", "installed", "--platform", platform, "--config", config]
            if (target.get("argv") != expected or target.get("journeys") != wanted
                    or target.get("requires") != ["--release", "--qualification-plan"]):
                errors.append(f"Incomplete {platform} installed-QA binding for {suite}")
        rows = [w for w in plan["gate"]["workspaces"] if w["dir"] == folder]

        def cargo(phase):
            return [cmd for w in rows for cmd in w[phase]
                    if "cargo test " in cmd and f" -p {crate} " in cmd]

        builds = cargo("b")
        if len(builds) != 1 or "--no-run" not in builds[0].split() or cargo("tests"):
            errors.append(f"{suite} must compile once without running installed QA in a Cargo test slot")
    return errors


def journey_real_steps(r):
    doc, observed = _generate(r)
    r.check("RK-ROOT-STEPS-P", doc is not None, observed)
    if doc is None:
        r.block("RK-ROOT-SUITES-P", "Missing actual RightKit step list")
        return
    errors = _stage_errors(r, doc)
    r.check("RK-ROOT-SUITES-P", not errors, errors or f"Separate compile-only and installed stages for {REQUIRED}")


def journey_seam(r):
    from consumer_support import Blocked

    if not r.root or not (r.root / ".git").exists():
        raise Blocked("Supply the clean RightKit Git checkout")
    head = r.run(["git", "rev-parse", "HEAD", "HEAD^{tree}"], cwd=r.root)
    status = r.run(["git", "status", "--porcelain", "--untracked-files=all"], cwd=r.root)
    ids = head.stdout.splitlines()
    clean = (len(ids) == 2 and len(r.pin) == 40 and ids[0] == r.pin
             and head.returncode == status.returncode == 0 and not status.stdout)
    r.check("SEAM-01-source", clean, f"Expected {r.pin}, found {ids}, changes={status.stdout!r}")
    if not clean:
        raise Blocked("RightKit requires an exact clean source commit")
    doc, observed = _generate(r)
    generated = doc is not None and doc["source"]["tree"] == ids[1]
    r.check("SEAM-02-generate", generated, observed)
    if not generated:
        raise Blocked("No valid source-bound RightKit plan to verify")
    errors = _stage_errors(r, doc)
    r.check("SEAM-03-complete-plan", not errors, errors or f"Required installed QA stages: {REQUIRED}")
    if errors:
        raise Blocked("A complete qualification plan is required before a verifier control")

    path = r.out / "plan.json"
    before = path.read_bytes()
    h = hashlib.sha256(before).hexdigest()
    result = _steps(r, "verify", path)
    actual = json.loads(result.stdout) if result.returncode == 0 else {}
    expected = dict(verified=True, sha256=h, source=doc["source"], platform=doc["platform"],
                    stages=[s["id"] for s in doc["stages"]])
    valid = result.returncode == 0 and actual == expected and path.read_bytes() == before
    r.check("SEAM-04-valid-verifier", valid, f"Expected {expected}, got {actual}, stderr={result.stderr}")
    if not valid:
        raise Blocked("Valid plan must reach and pass the actual verifier before negative tests")

    for cid, suite in MUTATIONS.items():
        mutated = copy.deepcopy(doc)
        stages = mutated["stages"]
        index = next(i for i, stage in enumerate(stages) if stage["id"] == suite)
        if cid == "SEAM-07-same-count-substitution":
            stages[index]["id"] = "test:rust:unrelated:substituted"
        else:
            stages.pop(index)
        path = r.out / (cid + ".json")
        data = (json.dumps(mutated, ensure_ascii=False, indent=2) + "\n").encode()
        path.write_bytes(data)
        r.logs.append(path.relative_to(r.out.parent).as_posix())
        p = _steps(r, "verify", path)
        reason = p.stderr.strip()
        caught = p.returncode == 2 and reason == _refusal(suite) and path.read_bytes() == data
        r.check(cid, caught, f"Stage count {len(doc['stages'])} -> {len(stages)}, "
                f"sha256={hashlib.sha256(data).hexdigest()}, exit={p.returncode}, diagnostic={reason}")
        r.rows[cid].update(baseline_passed=True, expected_refusal=_refusal(suite), observed_refusal=reason)
