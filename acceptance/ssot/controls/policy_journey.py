#!/usr/bin/env python3
"""One stateful black-box journey through the actual gate-standard executable.

Each phase starts from a known-good committed repository, changes ONE rule,
requires that exact rule (and no unrelated rule) to reject it, then repairs it.
No Cargo compilation or external network operation is needed. This is the
policy CLI boundary, not proof of native compiler or consolidated-entry behavior.
"""
import argparse
import copy
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools"))
from packlib import digest, suite_digest

RULES = {
    "P1": ("C03", "All Cargo roots use the agreed compatible release profile"),
    "P2": ("D03", "The committed Rust toolchain pin and required components agree"),
    "P3": ("C03", "Do not hide a second registry in an in-repository vendor directory"),
    "P4": ("C03", "Name required features rather than enabling every feature"),
    "P5": ("C03", "Do not introduce an incompatible development profile"),
    "P6": ("D03", "Cargo configuration cannot hide incompatible compiler flags"),
    "R1": ("B07", "Lock proof resolves dependencies in locked offline mode"),
    "R3": ("H01", "Consumers use the admitted output location"),
    "W1": ("B06", "No competing compiler wrapper may bypass the gate"),
    "B1": ("D02", "Build scripts do not make unrelated Git commits invalidate Rust"),
    "B2": ("C04", "Build scripts do not write undeclared source or fetch inputs"),
    "C1": ("I01", "The owned CI route accepts exact source/request bindings only"),
    "C2": ("B06", "Automatic workflows cannot launch an alternative compiler route"),
    "S1": ("C04", "Transitive path dependency inputs are declared"),
    "S2": ("C06", "Setup declares the products it owns"),
    "S3": ("C04", "Embedded frontend assets have an actual producer"),
    "S4": ("D03", "A compile cannot silently switch profile"),
    "S5": ("G02", "A Rust producer declares its required test stage"),
    "S6": ("D03", "Compile-time environment is an explicit input"),
    "S7": ("G03", "Equivalent lint/check work is not duplicated"),
}
FLAGS = "--workspace --locked --offline --release"
PROFILE = '\n[profile.release]\nstrip = "symbols"\n'
WORKFLOW = """name: CI
on:
  workflow_dispatch:
    inputs:
      expected_sha:
        required: true
      expected_tree:
        required: true
      request_id:
        required: true
jobs:
  qualify:
    runs-on: ubuntu-latest
    steps:
      - run: echo source-bound fixture
"""


def now():
    return datetime.now(timezone.utc).isoformat()


def write(repo, path, text):
    p = repo / path
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text, encoding="utf-8")


def base_fixture(repo):
    write(repo, "rust-toolchain.toml", '[toolchain]\nchannel = "1.100.1"\ncomponents = ["rustfmt", "clippy"]\n')
    write(repo, "app/Cargo.toml", '[workspace]\nresolver = "2"\nmembers = ["crates/core"]\n' + PROFILE)
    write(repo, "app/crates/core/Cargo.toml", '[package]\nname = "app_core"\nversion = "0.1.0"\nedition = "2021"\n')
    write(repo, "app/crates/core/src/lib.rs", 'pub fn one() -> u32 {\n    1\n}\n')
    write(repo, "tools/Cargo.toml", '[workspace]\nresolver = "2"\nmembers = ["tool"]\n' + PROFILE)
    write(repo, "tools/tool/Cargo.toml", '[package]\nname = "tools_cli"\nversion = "0.1.0"\nedition = "2021"\n')
    write(repo, "tools/tool/src/main.rs", 'fn main() {\n    println!("tool");\n}\n')
    write(repo, "desk/src-tauri/Cargo.toml", '[workspace]\n\n[package]\nname = "desk_product"\nversion = "0.1.0"\nedition = "2021"\n' + PROFILE)
    write(repo, "desk/src-tauri/src/main.rs", 'fn main() {\n    println!("desk");\n}\n')
    for workspace, name in (("app", "app_core"), ("tools", "tools_cli"), ("desk/src-tauri", "desk_product")):
        write(repo, workspace + "/Cargo.lock", 'version = 4\n\n[[package]]\nname = "' + name + '"\nversion = "0.1.0"\n')
    write(repo, "desk/web/index.html", '<!doctype html><title>Acceptance fixture</title>\n')
    write(repo, "desk/bundle.js", 'require("node:fs").mkdirSync("dist", {recursive:true});\n')
    checks = [{"id": "standard", "standard": True}]
    spaces = []
    for name, extra in (("app", ""), ("tools", ""), ("desk", " --manifest-path src-tauri/Cargo.toml")):
        checks.extend([
            {"id": name + "-format", "cmd": "cargo fmt --all" + extra + " -- --check", "dir": name, "reads": [name]},
            {"id": name + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1" + extra, "dir": name, "reads": [name]},
        ])
        flags = FLAGS + extra
        ws = {"id": name, "dir": name, "reads": [name],
              "b": ["cargo clippy " + flags + " --all-targets -- -D warnings", "cargo test " + flags + " --no-run"],
              "build": ["cargo build " + flags], "tests": ["cargo test " + flags + " --no-fail-fast --bins --tests"]}
        if name == "desk":
            ws["setup"] = [{"cmd": "node bundle.js", "reads": ["desk/web", "desk/bundle.js"], "outputs": ["dist"]}]
        spaces.append(ws)
    config = {"checks": checks, "workspaces": spaces, "ci": {"workflow": "ci.yml", "ref": "main"}}
    write(repo, ".github/workflows/ci.yml", WORKFLOW)
    write(repo, "gate.json", json.dumps(config, indent=2) + "\n")
    return config


def mutate(repo, config, rule):
    config = copy.deepcopy(config)
    app, tools, desk = config["workspaces"]
    def add(path, text):
        p = repo / path
        write(repo, path, p.read_text() + text)
    if rule == "P1": add("tools/Cargo.toml", 'lto = "thin"\n')
    elif rule == "P2": write(repo, "rust-toolchain.toml", '[toolchain]\nchannel = "stable"\ncomponents = ["rustfmt", "clippy"]\n')
    elif rule == "P3": write(repo, ".cargo/config.toml", '[source.vendored]\ndirectory = "vendor"\n')
    elif rule == "P4": app["build"][0] += " --all-features"
    elif rule == "P5": add("app/Cargo.toml", '\n[profile.dev]\nopt-level = 1\n')
    elif rule == "P6": write(repo, ".cargo/config.toml", '[build]\nrustflags = ["-C", "target-cpu=native"]\n')
    elif rule == "R1": config["checks"][2]["cmd"] += " --no-deps"
    elif rule == "R3": write(repo, "scripts/release.sh", 'cp ' + Path('target', 'release', 'app').as_posix() + ' dist/\n')
    elif rule == "W1": config["env"] = ["RUSTC_WRAPPER"]
    elif rule == "B1": write(repo, "app/crates/core/build.rs", 'fn main() { println!("cargo:rerun-if-changed=../../../.git/HEAD"); }\n')
    elif rule == "B2": write(repo, "app/crates/core/build.rs", 'fn main() { std::fs::write("src/gen.rs", "").unwrap(); }\n')
    elif rule == "C1": write(repo, ".github/workflows/ci.yml", WORKFLOW.replace("on:\n", "on:\n  push:\n    branches: [main]\n", 1))
    elif rule == "C2": write(repo, ".github/workflows/other.yml", 'on:\n  push:\njobs:\n  direct:\n    steps:\n      - run: cargo clippy --release\n')
    elif rule == "S1":
        write(repo, "shared/util/Cargo.toml", '[package]\nname = "util"\nversion = "0.1.0"\n')
        write(repo, "shared/util/src/lib.rs", 'pub fn value() {}\n')
        add("app/crates/core/Cargo.toml", '\n[dependencies]\nutil = { path = "../../../shared/util" }\n')
    elif rule == "S2": del desk["setup"][0]["outputs"]
    elif rule == "S3": write(repo, "desk/src-tauri/tauri.conf.json", '{"build":{"frontendDist":"../absent"}}\n')
    elif rule == "S4": tools["build"][0] = tools["build"][0].replace(" --release", "")
    elif rule == "S5": del tools["tests"]
    elif rule == "S6": write(repo, "app/crates/core/src/lib.rs", 'pub const VALUE: &str = env!("UNDECLARED_BUILD_INPUT");\n')
    elif rule == "S7": app["b"].insert(0, "cargo check " + FLAGS)
    else: raise ValueError(rule)
    write(repo, "gate.json", json.dumps(config, indent=2) + "\n")


def case_definitions():
    cases = []
    for rule, (group, title) in RULES.items():
        for polarity, suffix in (("positive", "P"), ("negative", "N")):
            cases.append({"id": "POL-" + rule + "-" + suffix, "group_id": group, "family_id": "T7",
                          "polarity": polarity, "title": title + (" — valid recipe" if suffix == "P" else " — one-rule regression"),
                          "setup": "Reuse the same tracked three-workspace repository; restore the committed known-good baseline before the paired check.",
                          "action": "Run the actual pinned gate-standard executable after " + ("restoring the valid recipe" if suffix == "P" else "injecting exactly rule " + rule),
                          "expected": "Exit 0 and no named rules" if suffix == "P" else "Exit 1 and exactly the rule " + rule + "; repair returns to exit 0",
                          "oracle": "Independently parse the public program's exit status and complete set of named rules; unrelated rejection fails this case.",
                          "expected_refusal": None if suffix == "P" else rule,
                          "platforms": ["linux", "windows", "darwin"], "execution_kind": "policy-cli",
                          "implementation": {"status": "implemented", "file": "controls/policy_journey.py", "function": "run_journey", "test_ids": ["policy/" + rule + "/" + polarity]},
                          "evidence_status": "not_run", "qualification_limit": "Focused public policy CLI coverage; not the entire behavior group, real compilation, or the merged launcher."})
    return cases


def run_journey(args):
    root = Path(args.out).resolve()
    root.mkdir(parents=True, exist_ok=False)
    repo = root / "fixture"
    repo.mkdir()
    logs = root / "logs"
    logs.mkdir()
    standard = Path(args.standard).resolve()
    start_digest = digest(standard)
    gate_digest = digest(args.gate) if args.gate else start_digest
    env = dict(os.environ)
    env.update({"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": str(root / "gitconfig"),
                "GIT_AUTHOR_NAME": "Gate acceptance", "GIT_COMMITTER_NAME": "Gate acceptance",
                "GIT_AUTHOR_EMAIL": "test@invalid.example", "GIT_COMMITTER_EMAIL": "test@invalid.example"})
    (root / "gitconfig").write_text('[commit]\n\tgpgsign = false\n[core]\n\tautocrlf = false\n')
    def git(*argv):
        r = subprocess.run(["git", *argv], cwd=repo, env=env, capture_output=True, text=True, timeout=20)
        if r.returncode: raise RuntimeError(r.stderr)
        return r.stdout.strip()
    git("init", "-q")
    config = base_fixture(repo)
    git("add", "-A")
    git("commit", "-q", "-m", "Independent valid policy fixture")
    baseline = git("rev-parse", "HEAD")
    rows = []
    started = now()
    timer = time.monotonic()
    def invoke(label):
        r = subprocess.run([str(standard), str(repo)], cwd=repo, env=env, capture_output=True, text=True, timeout=20)
        evidence = "logs/" + label + ".json"
        observed = {"argv": [str(standard), str(repo)], "exit_code": r.returncode, "stdout": r.stdout, "stderr": r.stderr,
                    "standard_sha256": start_digest, "fixture_commit": git("rev-parse", "HEAD"),
                    "tracked_diff": git("diff", "--cached", "--", ".")}
        (root / evidence).write_text(json.dumps(observed, indent=2) + "\n")
        rules = set(re.findall(r"^([A-Z][0-9]+)\s", r.stdout, flags=re.M))
        return r, rules, evidence
    selected = args.rules.split(",") if args.rules else list(RULES)
    for rule in selected:
        if rule not in RULES: raise ValueError("unknown rule " + rule)
        git("reset", "--hard", baseline)
        git("clean", "-fd")  # Only this newly-created owned fixture.
        group, title = RULES[rule]
        positive, positive_rules, p_log = invoke(rule + "-positive")
        positive_ok = positive.returncode == 0 and not positive_rules and "app standard: met" in positive.stdout
        rows.append({"case_id": "POL-" + rule + "-P", "group_id": group, "polarity": "positive", "status": "pass" if positive_ok else "fail",
                     "reason": title, "observed": f"exit={positive.returncode}; rules={sorted(positive_rules)}", "evidence": [p_log], "scope": "policy-cli", "real_process": True, "gate_mocked": False})
        if not positive_ok:
            rows.append({"case_id": "POL-" + rule + "-N", "group_id": group, "polarity": "negative", "status": "blocked",
                         "reason": "The valid control failed, so the negative cannot establish sensitivity", "observed": positive.stdout + positive.stderr,
                         "evidence": [p_log], "scope": "policy-cli", "real_process": True, "gate_mocked": False})
            continue
        mutate(repo, config, rule)
        git("add", "-A")
        negative, negative_rules, n_log = invoke(rule + "-negative")
        git("reset", "--hard", baseline)
        git("clean", "-fd")
        repaired, repaired_rules, repair_log = invoke(rule + "-repair")
        good = negative.returncode == 1 and negative_rules == {rule} and repaired.returncode == 0 and not repaired_rules
        rows.append({"case_id": "POL-" + rule + "-N", "group_id": group, "polarity": "negative", "status": "pass" if good else "fail",
                     "reason": "Reject exactly " + rule + ", then repair in the same repository", "observed": f"bad exit={negative.returncode}; rules={sorted(negative_rules)}; repaired exit={repaired.returncode}",
                     "evidence": [p_log, n_log, repair_log], "scope": "policy-cli", "real_process": True, "gate_mocked": False})
        print(rule, rows[-2]["status"], rows[-1]["status"], flush=True)
    if digest(standard) != start_digest:
        raise RuntimeError("Standard executable changed during the journey; no success report is issued")
    report = {"schema": "rustright.acceptance-results/1", "run_id": "policy-" + started.replace(":", "") + "-" + start_digest[:8],
              "candidate": {"commit": args.candidate_commit, "binary_sha256": gate_digest, "standard_sha256": start_digest,
                            "source_binding": "Measured binary digests; source identity recorded by the caller"},
              "platform": {"os": platform.system().lower(), "arch": platform.machine()}, "suite_digest": suite_digest(Path(__file__).resolve().parents[1]),
              "scope": "policy-cli; no native compilation, hosted CI, or complete-group claim", "started_at": started, "finished_at": now(),
              "duration_seconds": round(time.monotonic()-timer, 3), "results": rows,
              "counts": {s: sum(r["status"] == s for r in rows) for s in ("pass", "fail", "blocked", "not_run")},
              "status": "pass" if all(r["status"] == "pass" for r in rows) else "fail", "full_qualification": False}
    (root / "results.json").write_text(json.dumps(report, indent=2) + "\n")
    return 0 if report["status"] == "pass" else 1


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--standard")
    p.add_argument("--gate", help="Main gate executable whose distribution this standard belongs to")
    p.add_argument("--candidate-commit", default="unbound")
    p.add_argument("--out")
    p.add_argument("--rules", help="Diagnostic subset. Full qualification always requires the complete manifest.")
    p.add_argument("--list-cases", action="store_true")
    args = p.parse_args()
    if args.list_cases:
        print(json.dumps(case_definitions(), indent=2))
        return 0
    if not args.standard or not args.out:
        p.error("--standard and --out are required")
    return run_journey(args)


if __name__ == "__main__":
    raise SystemExit(main())
