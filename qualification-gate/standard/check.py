#!/usr/bin/env python3
"""Check an app against the app standard (STANDARD.md), without compiling.

  python3 check.py [repository]      (default: the current folder)

Run it as a check in the app's step list, so Class A refuses a commit that
breaks the standard before anything compiles:

  {"id": "standard", "cmd": "python3 tools/gate-standard/check.py",
   "reads": ["gate.json", ".cargo", "Cargo.toml", "<each workspace>"]}

It reads the committed files only (git ls-files), prints one line for each
rule broken, and exits 1 if any is. Exit 0: nothing found. Python 3, no
packages. Rules it cannot judge from the files (P2's toolchain on the
machine, T1, R2) are left to review. Where a machine pins this check as its
floor, the list only names it ({"id": "standard", "standard": true}) and the
gate runs the pinned copy: an app then holds no copy that can fall behind.
"""
import json
import pathlib
import re
import subprocess
import sys

COMPILES = re.compile(r"\bcargo\s+(build|test|clippy|check|doc|rustc)\b")
PROFILE = re.compile(r"^\[profile\.([^\]]+)\]\s*$")
# Settings that only say what Cargo's release profile already is: they change nothing.
DEFAULTS = {"panic = \"unwind\"", "opt-level = 3", "lto = false", "codegen-units = 16", "debug = false", "debug = 0",
            "incremental = false", "overflow-checks = false", "debug-assertions = false"}
WRAPPER = re.compile(r"(?i)sccache|RUSTC_WRAPPER|rustc-wrapper|RUSTC_WORKSPACE_WRAPPER")
CI_INPUTS = ("expected_sha", "expected_tree", "request_id")
WATCHES_GIT = re.compile(r"""rerun-if-changed=[^"\n]*\.git\b|\bgit\b["',\s]+["']?(rev-parse|describe|log)|GATE_COMMIT""")


def tracked(repo):
    out = subprocess.run(["git", "-C", str(repo), "ls-files", "-z"], stdout=subprocess.PIPE, check=True).stdout
    return {p for p in out.decode("utf-8", "replace").split("\0") if p}


def profiles(text):
    """{name: the table's lines} for every [profile.*] table of a Cargo.toml."""
    found, name = {}, None
    for line in text.splitlines():
        if line.strip().startswith("["):
            m = PROFILE.match(line.strip())
            name = m.group(1) if m else None
            if name:
                found[name] = []
        elif name and line.strip() and not line.strip().startswith("#"):
            found[name].append(" ".join(line.split()))
    return {k: sorted(v) for k, v in found.items()}


def triggers(text):
    """What starts a workflow, and the inputs it takes when asked: the keys under its top-level `on:`."""
    on, inputs, inside = set(), set(), None
    for line in text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        depth = len(line) - len(line.lstrip())
        key = line.strip().rstrip(":").strip("'\"")
        if depth == 0:
            inside = "on" if line.split(":")[0].strip("'\" ") in ("on", "true") else None
            if inside and line.split(":", 1)[1].strip():  # on: push   or   on: [push, pull_request]
                on.update(re.findall(r"[a-z_]+", line.split(":", 1)[1]))
        elif inside and line.rstrip().endswith(":") and depth == 2:
            on.add(key)
        elif inside and line.rstrip().endswith(":") and depth == 6:
            inputs.add(key)
    return on, inputs


def check(repo):
    repo = pathlib.Path(repo).resolve()
    files = tracked(repo)
    broken = []
    say = lambda rule, text: broken.append("%s %s" % (rule, text))
    if "gate.json" not in files:
        return ["S0 no gate.json in the commit"]
    steps = json.loads((repo / "gate.json").read_text())

    # S1, S2: reads everywhere, never the whole repository; setup steps declare what they make.
    for check_ in steps.get("checks", []):
        if check_.get("standard") is True:  # the machine's floor: the gate gives it the whole commit
            continue
        if not check_.get("reads") or any(r.strip("./") == "" for r in check_.get("reads", [])):
            say("S1", "check %s: 'reads' must name what it reads, and not the whole repository" % check_.get("id"))
    for space in steps.get("workspaces", []):
        ws = space.get("id")
        if not space.get("reads") or any(r.strip("./") == "" for r in space.get("reads", [])):
            say("S1", "workspace %s: 'reads' must name what it reads, and not the whole repository" % ws)
        for step in space.get("setup", []):
            step = step if isinstance(step, dict) else {"cmd": step}
            if not step.get("reads") or any(r.strip("./") == "" for r in step.get("reads", [])):
                say("S2", "workspace %s: setup step %r declares no 'reads' of its own" % (ws, step.get("cmd")))
            if not step.get("outputs"):
                say("S2", "workspace %s: setup step %r declares no 'outputs'" % (ws, step.get("cmd")))
        # S4: every compile is --release --locked.
        for kind in ("b", "build", "package", "tests"):
            for step in space.get(kind, []):
                cmd = step if isinstance(step, str) else step.get("cmd", "")
                if COMPILES.search(cmd) and ("--release" not in cmd or "--locked" not in cmd):
                    say("S4", "workspace %s: %r must be --release --locked" % (ws, cmd))

    # The workspaces' Cargo.toml and Cargo.lock: in the workspace's folder or one below (S3).
    manifests, locks = {}, {}
    for space in steps.get("workspaces", []):
        base = (space.get("dir") or ".").strip("/")
        for rel in sorted(files):
            inner = rel[len(base) + 1:] if base not in ("", ".") else rel
            if (base in ("", ".") or rel.startswith(base + "/")) and inner.count("/") <= 1:
                if inner.endswith("Cargo.toml") and "[workspace]" in (repo / rel).read_text(errors="replace"):
                    manifests[rel] = (repo / rel).read_text(errors="replace")
                if inner.endswith("Cargo.lock"):
                    locks[space.get("id")] = rel
        if space.get("id") not in locks:
            say("R1", "workspace %s: no Cargo.lock committed in its folder" % space.get("id"))

    # P1, P5: one release profile everywhere, and no other profile.
    for rel, text in sorted(manifests.items()):
        for name, table in sorted(profiles(text).items()):
            if name != "release" and not name.startswith("release.package"):
                say("P5", "%s: [profile.%s] is not allowed: release only (D7)" % (rel, name))
            elif [line for line in table if line not in DEFAULTS]:
                say("P1", "%s: [profile.%s] sets %s; the standard is Cargo's default release profile" % (rel, name, ", ".join(l for l in table if l not in DEFAULTS)))

    # P3: no registry vendored inside the repository.
    for rel in files:
        if rel.endswith((".cargo/config.toml", ".cargo/config")):
            for m in re.finditer(r'directory\s*=\s*"([^"]+)"', (repo / rel).read_text(errors="replace")):
                where = (repo / pathlib.Path(rel).parent.parent / m.group(1)).resolve()
                if repo in where.parents or where == repo:
                    say("P3", "%s: dependencies are vendored inside the repository (%s)" % (rel, m.group(1)))

    # P2: the toolchain is pinned.
    if not any(rel.endswith("rust-toolchain.toml") or rel.endswith("rust-toolchain") for rel in files):
        say("P2", "no rust-toolchain.toml committed")

    # S6: nothing is compiled twice. `cargo check` beside clippy or a build type-checks every crate again and
    # shares nothing with either; the same command in two stages runs twice.
    for space in steps.get("workspaces", []):
        seen = {}
        cmds = [(kind, step if isinstance(step, str) else step.get("cmd", "")) for kind in ("b", "build", "package", "tests") for step in space.get(kind, [])]
        if any(re.search(r"\bcargo\s+check\b", c) for _, c in cmds) and any(re.search(r"\bcargo\s+(clippy|build)\b", c) for _, c in cmds):
            say("S6", "workspace %s: `cargo check` runs beside clippy or a build, which check the same crates again" % space.get("id"))
        for kind, cmd in cmds:
            if COMPILES.search(cmd) and " ".join(cmd.split()) in seen and seen[" ".join(cmd.split())] != kind:
                say("S6", "workspace %s: %r runs in %s and again in %s" % (space.get("id"), cmd, seen[" ".join(cmd.split())], kind))
            seen.setdefault(" ".join(cmd.split()), kind)

    # W1: the gate owns the compiler wrapper. No sccache or other wrapper in the step list, Cargo's config or a workflow.
    if WRAPPER.search(json.dumps(steps)):
        say("W1", "gate.json names a compiler wrapper or sccache: the gate's own stand-in is the only wrapper")
    for rel in sorted(files):
        if rel.endswith((".cargo/config.toml", ".cargo/config")) or (rel.startswith(".github/workflows/") and rel.endswith((".yml", ".yaml"))):
            if WRAPPER.search((repo / rel).read_text(errors="replace")):
                say("W1", "%s names a compiler wrapper or sccache" % rel)

    # C1: the workflow the third command starts is started by nothing else, and takes what the gate sends.
    ci = steps.get("ci")
    if isinstance(ci, dict):
        rel = ".github/workflows/%s" % ci.get("workflow")
        if rel not in files:
            say("C1", "gate.json names the workflow %s, and %s is not committed" % (ci.get("workflow"), rel))
        else:
            on, inputs = triggers((repo / rel).read_text(errors="replace"))
            if on != {"workflow_dispatch"}:
                say("C1", "%s is started by %s: the gate's `--to ci` is the only thing that starts CI" % (rel, ", ".join(sorted(on - {"workflow_dispatch"})) or "nothing"))
            if not set(CI_INPUTS) <= inputs:
                say("C1", "%s does not take the inputs the gate sends: %s" % (rel, ", ".join(i for i in CI_INPUTS if i not in inputs)))

    # B1: no build script watches the commit or reads it.
    for rel in sorted(files):
        if rel.endswith("build.rs") and WATCHES_GIT.search((repo / rel).read_text(errors="replace")):
            say("B1", "%s watches or reads the commit" % rel)
    return broken


def main():
    broken = check(sys.argv[1] if len(sys.argv) > 1 else ".")
    for line in broken:
        print(line)
    print("app standard: %s" % ("%d rule(s) broken" % len(broken) if broken else "met"))
    return 1 if broken else 0


if __name__ == "__main__":
    sys.exit(main())
