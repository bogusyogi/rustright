#!/usr/bin/env python3
"""Take the sample workspaces through the gate: cold, the same again, then eight edits.

The sample (generate.py, graph.json) has three workspaces that share crates:
main (27 crates), tools (7, on two of main's by path) and hub, a real Tauri 2
app laid out as RightKit's e2e-app is (3 crates, one on main's l2_a by path,
and Tauri from the registry): its frontend is at the workspace's root, built
by the workspace's setup step with node, and its src-tauri build script runs
tauri-build, which embeds that frontend, and a native build tool. It has a proc macro,
a build script that watches a folder, another that reads a file, examples (one
built a second time with a feature, as RightKit's are: rustright#5), several
binaries, and CodeRight's Tauri shape (a cdylib whose dev-dependency changes a
feature set between the test build and the release build, coderight 928dc407).

The main workspace's last test step builds the examples again without the
feature: everything is built, so it compiles nothing, but Cargo copies each
example into place again over the one built with the feature (rustright#5).

The first run is cold: checks, lints, docs, test builds, release builds, tests,
for both workspaces. The second asks for exactly the same and must run nothing.

Then eight commits follow, each made from the one before. Each must make cargo
rebuild exactly the crates it affects, in each workspace, and no other. The
affected crates are the edited one and every crate that uses it, by any kind of
dependency, taken from graph.json:

  a leaf edit               l2_c's source
  an edit both share        l2_b's source (main and tools)
  a watched folder          codegen/data/motto.txt (rerun-if-changed=data)
  a build-script input      envcfg/flavour.txt
  a feature                 app_cli's default feature
  a crate tests use         l1_e's source (l2_c uses it in its tests only)
  the frontend              hub/index.html (the setup step runs again)
  a native build input      hub/src-tauri/native.txt (cmake, in the build script)

The hub's setup step runs on the cold run and on the frontend edit only: on
every other commit it is answered from what it made, wherever it made it.

A crate rebuilt that the edit does not affect fails the run, and so does an
affected crate that a step which sees every crate did not rebuild. The tests
compile nothing. After each edit the same request is asked again and must run
nothing.

What Cargo reports is checked against the disk: the crates whose files in the
target's deps folder were written are exactly the affected ones, every program
of an unaffected crate keeps the same bytes, the packaged program prints what
the commit says, and asking again writes nothing.

The commits are made with git plumbing: no working tree is touched and no
branch moves. They are loose objects in the repository and nothing refers to them.

Usage: qualify.py <gate binary> <repository> <commit>
The owner's step list is steps.json beside this file. Exit 0 means every run
behaved; anything else prints why.
"""
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import time


def run_gate(gate, repo, commit, env):
    """One request for the commit, to the package and the tests."""
    started = time.time()
    done = subprocess.run([gate, "ci", repo, "--to", "package", "--commit", commit, "--json"],
                          env=env, capture_output=True, text=True)
    seconds = time.time() - started
    try:
        reply = json.loads(done.stdout[done.stdout.index("{"):])
    except ValueError:
        reply = {}
    return done, reply, seconds


def step_rows(home):
    rows = []
    for result in sorted(pathlib.Path(home, "jobs").glob("*/result.json")):
        data = json.loads(result.read_text())
        for step in data.get("steps", []):
            rows.append((data.get("job"), data.get("status"), step.get("name"), step.get("status"), step.get("reason")))
    return rows


SAMPLE = "qualification-gate/sample-app/"
GRAPH = json.loads((pathlib.Path(__file__).resolve().parent / "graph.json").read_text())


def reach(names, edges):
    """names and everything reachable from them along edges."""
    seen, todo = set(), list(names)
    while todo:
        name = todo.pop()
        if name not in seen:
            seen.add(name)
            todo.extend(edges.get(name, ()))
    return seen


USES = {name: crate["uses"] for name, crate in GRAPH.items()}
USED_BY, TESTS_OF = {}, {}
for _name, _crate in GRAPH.items():
    for _dep in _crate["uses"]:
        USED_BY.setdefault(_dep, []).append(_name)
    for _dep in _crate["tests_use"]:
        TESTS_OF.setdefault(_dep, []).append(_name)
# Each workspace's crates: its members and every crate they or their tests use.
CRATES = {ws: reach([n for n, c in GRAPH.items() if c["ws"] == ws] +
                    [d for n, c in GRAPH.items() if c["ws"] == ws for d in c["tests_use"]], USES)
          for ws in ("main", "tools", "hub")}


# Crates whose build script watches the repository's HEAD: every new commit
# rebuilds them, and what uses them, whatever it changed.
ON_EVERY_COMMIT = [name for name, crate in GRAPH.items() if crate.get("watches_commit")]


# What each workspace reads, from the step list: a commit that changes none of
# it starts no job there, so nothing in it rebuilds, the crates that watch HEAD included.
READS = {ws["id"]: ws["reads"] for ws in json.loads((pathlib.Path(__file__).resolve().parent / "steps.json").read_text())["workspaces"]}


def affected(crate, path):
    """The crate an edit touches, every crate that uses it, and every crate whose
    tests use one of those (its tests rebuild, not what uses it), in each workspace.
    A new commit also rebuilds the crates that watch HEAD, and what uses them, in
    each workspace whose reads the edit (path) changes."""
    out = {}
    for ws, crates in CRATES.items():
        runs = any(path == r or path.startswith(r + "/") for r in READS[ws])
        hit = reach([crate] + (ON_EVERY_COMMIT if runs else []), USED_BY)
        hit |= {t for name in hit for t in TESTS_OF.get(name, ())}
        out[ws] = hit & crates
    return out


def own(crate, value):
    return b"const OWN: u64 = %d;\n" % value


# The edits, in order: (what it is, file, text to find, text to put, the crate it touches).
EDITS = [
    ("leaf edit", SAMPLE + "crates/l2_c/src/lib.rs", own("l2_c", 7), own("l2_c", 70), "l2_c"),
    ("edit both workspaces share", SAMPLE + "crates/l2_b/src/lib.rs", own("l2_b", 6), own("l2_b", 60), "l2_b"),
    ("watched-folder edit", SAMPLE + "crates/codegen/data/motto.txt",
     b"build only what changed\n", b"build only what changed, nothing else\n", "codegen"),
    ("build-script input edit", SAMPLE + "crates/envcfg/flavour.txt", b"plain\n", b"spiced\n", "envcfg"),
    ("feature change", SAMPLE + "crates/app_cli/Cargo.toml", b"default = []\n", b'default = ["loud"]\n', "app_cli"),
    ("edit a crate another uses in its tests", SAMPLE + "crates/l1_e/src/lib.rs", own("l1_e", 8), own("l1_e", 80), "l1_e"),
    ("frontend edit", SAMPLE + "hub/index.html", b">one</p>", b">one, two</p>", "hub_app"),
    ("native build input edit", SAMPLE + "hub/src-tauri/native.txt", b"plain\n", b"native\n", "hub_app"),
]
# The edits on which the hub's setup step must run again: those that change what it reads.
SETUP_RUNS = {"frontend edit"}
# Each program the sample builds, by the name it has in the release folder
# ("examples/<name>" for an example), and the crate it belongs to.
_HERE = pathlib.Path(__file__).resolve().parent
BINARIES = {p.parent.parent.name: p.parent.parent.name for p in _HERE.glob("*/*/src/main.rs")}
BINARIES.update({p.stem: p.parent.parent.parent.name for p in _HERE.glob("*/*/src/bin/*.rs")})
BINARIES.update({"examples/" + p.stem: p.parent.parent.name for p in _HERE.glob("*/*/examples/*.rs")})
BINARIES["hub_app"] = "hub_app"  # a Tauri crate's folder is src-tauri, not its name
# A file the compiler wrote in deps: lib<crate>-<hash>.rlib, <crate>-<hash>[.exe], ...
DEPS_FILE = re.compile(r"^(?:lib)?([a-z0-9_]+?)-[0-9a-f]{16}(?:\..*)?$")
# cargo's verbose line for each package it looks at in a step
CARGO_LINE = re.compile(r"^\s+(Fresh|Compiling|Checking|Documenting) (\S+) v\S+")


def git(repo, *args, data=None, env=None):
    done = subprocess.run(["git", "-C", repo] + list(args), input=data, capture_output=True, env=env)
    if done.returncode != 0:
        fail("git %s: %s" % (" ".join(args), done.stderr.decode(errors="replace")))
    return done.stdout


def commit_with(repo, parent, what, path, find, put):
    """The commit `parent` with one file changed, made without a working tree."""
    before = git(repo, "show", "%s:%s" % (parent, path))
    if before.count(find) != 1:
        fail("%s: the text to change is not in %s exactly once" % (what, path))
    with tempfile.TemporaryDirectory(prefix="gate-sample-index-") as tmp:
        env = dict(os.environ, GIT_INDEX_FILE=os.path.join(tmp, "index"),
                   GIT_AUTHOR_NAME="sample", GIT_AUTHOR_EMAIL="sample@example.invalid",
                   GIT_COMMITTER_NAME="sample", GIT_COMMITTER_EMAIL="sample@example.invalid")
        git(repo, "read-tree", parent, env=env)
        blob = git(repo, "hash-object", "-w", "--stdin", data=before.replace(find, put)).decode().strip()
        git(repo, "update-index", "--cacheinfo", "100644,%s,%s" % (blob, path), env=env)
        tree = git(repo, "write-tree", env=env).decode().strip()
        return git(repo, "commit-tree", tree, "-p", parent, "-m", "sample: " + what, env=env).decode().strip()


def rebuilt(step, crates):
    """The crates cargo rebuilt in a step, and those it left alone, from the step's log."""
    built, fresh = set(), set()
    for line in pathlib.Path(step["log"]).read_text(errors="replace").splitlines():
        found = CARGO_LINE.match(line)
        if found and found.group(2) in crates:
            (fresh if found.group(1) == "Fresh" else built).add(found.group(2))
    return built, fresh - built


def new_jobs(home, known):
    """The jobs a run added to the home."""
    results = [p for p in sorted(pathlib.Path(home, "jobs").glob("*/result.json")) if p.parent.name not in known]
    known.update(p.parent.name for p in results)
    return [json.loads(p.read_text()) for p in results]


def sees_every_crate(step):
    """A Class B step that builds every target of every crate (the lint, the test
    build): it must rebuild all that an edit affects. A later step may find
    some of it already built by these, so it is held only to what is affected."""
    cmd = step.get("cmd", "")
    return step["name"].startswith("b:") and ("--all-targets" in cmd or "--no-run" in cmd)


def check_edit(what, expected, crates, job, done, home):
    """Every step ran, none rebuilt a crate the edit does not affect, each step that
    builds every target rebuilt all that it does, and the tests compiled nothing."""
    ws = job.get("workspace")
    setup = [s.get("status") for s in job["steps"] if s.get("name", "").startswith("setup:")]
    if ws == "hub" and setup != ["pass" if what in SETUP_RUNS else "cached"]:
        fail("%s: the %s setup step was %r, not %s" % (what, ws, setup, "run" if what in SETUP_RUNS else "answered from what it made"), done, home)
    for step in job["steps"]:
        if step.get("name", "").startswith("setup:"):
            continue
        if step.get("status") != "pass" or not step.get("log"):
            fail("%s: %s step %s did not run and pass: %r" % (what, ws, step.get("name"), step.get("status")), done, home)
        built, fresh = rebuilt(step, crates)
        seen = (step.get("cache") or {})
        print("  %-5s %-8s rebuilt %-40s %5.1f s" % (ws, step["name"], ", ".join(sorted(built)) or "nothing", step.get("seconds", 0)))
        if built - expected:
            fail("%s: %s step %s rebuilt more than the edit affects: %s" % (what, ws, step["name"], sorted(built - expected)), done, home)
        if seen.get("unexpected"):
            fail("%s: %s step %s had rebuilds the gate could not account for: %r" % (what, ws, step["name"], seen["unexpected"]), done, home)
        if step["name"].startswith("test:") and built:
            fail("%s: the %s tests compiled %s; they run what was built" % (what, ws, sorted(built)), done, home)
        if sees_every_crate(step):
            if built != expected:
                fail("%s: %s step %s rebuilt %s, not exactly the affected %s" % (
                    what, ws, step["name"], sorted(built), sorted(expected)), done, home)
            if built | fresh != crates:
                fail("%s: %s step %s did not account for every crate: missing %s" % (
                    what, ws, step["name"], sorted(crates - built - fresh)), done, home)


def on_disk(target):
    """Every file in a target's release folder, its deps and its examples: size,
    time and SHA-256, read from the disk, not from anything Cargo or the gate reports."""
    seen, release = {}, pathlib.Path(target, "release")
    for folder in (release, release / "deps", release / "examples"):
        for f in (folder.iterdir() if folder.is_dir() else ()):
            if f.is_file():
                st = f.stat()
                seen[f.relative_to(release).as_posix()] = (st.st_size, st.st_mtime_ns, hashlib.sha256(f.read_bytes()).hexdigest())
    return seen


def check_disk(what, ws, expected, before, after, done, home):
    """What the compiler really wrote: the crates with new or rewritten files in
    deps must be exactly the affected ones, and every program of a crate the
    edit does not affect must be the same bytes as before."""
    changed = {rel for rel, seen in after.items() if before.get(rel) != seen}
    wrote = {m.group(1) for rel in changed if rel.startswith("deps/") for m in [DEPS_FILE.match(rel[5:])] if m} & CRATES[ws]
    if wrote != expected:
        fail("%s: %s: the compiler wrote files for %s, not exactly the affected %s (more: %s, missing: %s)" % (
            what, ws, sorted(wrote), sorted(expected), sorted(wrote - expected), sorted(expected - wrote)), done, home)
    same, new = [], []
    for rel in sorted(after):
        name = rel[:-4] if rel.endswith(".exe") else rel
        if BINARIES.get(name) is None or rel not in (name, name + ".exe"):
            continue
        if BINARIES[name] not in expected and rel in changed:
            fail("%s: %s: %s changed, but the edit does not affect %s" % (what, ws, rel, BINARIES[name]), done, home)
        (new if rel in changed else same).append(name if rel not in changed else "%s %s" % (name, after[rel][2][:12]))
    print("  %-5s on disk: compiler output for %d crates; programs rewritten: %s; the same bytes: %d" % (
        ws, len(wrote), ", ".join(new) or "none", len(same)))


def package(home, jobs):
    """The tools package a run made: what its binary prints, from the package's
    weight.txt, after checking that the packaged binary still prints it."""
    for job in jobs:
        for step in job.get("steps", []):
            if job.get("workspace") == "tools" and step.get("name") == "package:1":
                folder = pathlib.Path(home, "artifacts", step["key"], "package")
                said = (folder / "weight.txt").read_text().strip()
                binary = [p for p in folder.iterdir() if p.name in ("tools_f", "tools_f.exe")]
                if len(binary) != 1:
                    fail("the tools package holds no tools binary: %r" % sorted(p.name for p in folder.iterdir()))
                runs = subprocess.run([str(binary[0])], capture_output=True, text=True).stdout.strip()
                if runs != said:
                    fail("the packaged tools binary prints %r, but the package says %r" % (runs, said))
                print("  package: %s (%s, sha256 %s)" % (said, binary[0].name,
                                                        hashlib.sha256(binary[0].read_bytes()).hexdigest()[:16]))
                return said
    fail("no tools package was made: %r" % [(j.get("workspace"), [s.get("name") for s in j.get("steps", [])]) for j in jobs])


def fail(message, done=None, home=None):
    print("FAILED: " + message)
    if done is not None:
        print("exit code", done.returncode)
        print(done.stdout[-4000:])
        print(done.stderr[-4000:])
    if home:
        # What the gate still holds in this home: a second request is refused while any of it is there.
        for folder in ("queue", "state/running", "state/testing"):
            print("left in %s: %r" % (folder, sorted(p.name for p in pathlib.Path(home, folder).glob("*"))))
        for log in sorted(pathlib.Path(home, "jobs").glob("*/*.log")):
            print("---", log)
            print(log.read_text(errors="replace")[-3000:])
    sys.exit(1)


def main():
    gate, repo, commit = (os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2]), sys.argv[3])
    here = pathlib.Path(__file__).resolve().parent
    with tempfile.TemporaryDirectory(prefix="gate-sample-") as home:
        owner = pathlib.Path(home, "owner")
        owner.mkdir(parents=True)
        (owner / (pathlib.Path(repo).name + ".json")).write_text((here / "steps.json").read_text())
        env = dict(os.environ, GATE_HOME=home, RUSTDOCFLAGS="-D warnings")
        installed = subprocess.run([gate, "standin", "install"], env=env, capture_output=True, text=True)
        if installed.returncode != 0:
            fail("gate standin install: " + installed.stdout + installed.stderr)

        cold, reply, cold_s = run_gate(gate, repo, commit, env)
        rows = step_rows(home)
        if cold.returncode != 0:
            fail("the cold run did not pass", cold, home)
        if not rows or any(row[1] != "pass" for row in rows):
            fail("the cold run left no passing job: %r" % rows, cold, home)
        print("cold run: pass in %.1f s" % cold_s)
        for row in rows:
            print("  %s  %s  %s%s" % (row[0], row[2], row[3], "  (" + row[4] + ")" if row[4] else ""))
        jobs_after_cold = len(list(pathlib.Path(home, "jobs").glob("*/result.json")))
        packaged = package(home, new_jobs(home, set()))

        warm, reply, warm_s = run_gate(gate, repo, commit, env)
        if warm.returncode != 0 or reply.get("status") != "pass":
            fail("the identical second run did not answer pass: %r" % reply.get("status"), warm, home)
        if reply.get("jobs"):
            fail("the identical second run queued work: %r" % reply.get("jobs"), warm, home)
        jobs_after_warm = len(list(pathlib.Path(home, "jobs").glob("*/result.json")))
        if jobs_after_warm != jobs_after_cold:
            fail("the identical second run started %d new job(s)" % (jobs_after_warm - jobs_after_cold), warm, home)
        print("identical second run: pass in %.1f s, nothing queued, nothing compiled" % warm_s)

        known = {p.parent.name for p in pathlib.Path(home, "jobs").glob("*/result.json")}
        targets = {job["workspace"]: job["target"] for job in new_jobs(home, set())}
        disk = {ws: on_disk(target) for ws, target in targets.items()}
        for what, path, find, put, crate in EDITS:
            commit = commit_with(repo, commit, what, path, find, put)
            done, reply, seconds = run_gate(gate, repo, commit, env)
            jobs = new_jobs(home, known)
            if done.returncode != 0 or not jobs or any(job.get("status") != "pass" for job in jobs):
                fail("%s: the run did not pass: %r" % (what, [(j.get("workspace"), j.get("status")) for j in jobs]), done, home)
            expected = affected(crate, path)
            print("%s (%s): pass in %.1f s; affected: %s" % (what, path[len(SAMPLE):], seconds, "; ".join(
                "%s: %s" % (ws, ", ".join(sorted(names)) or "nothing") for ws, names in sorted(expected.items()))))
            ran = {job["workspace"] for job in jobs}
            for ws, names in expected.items():
                if names and ws not in ran:
                    fail("%s: workspace %s uses %s but ran nothing" % (what, ws, sorted(names)), done, home)
            for job in jobs:
                check_edit(what, expected[job["workspace"]], CRATES[job["workspace"]], job, done, home)
            for ws, target in sorted(targets.items()):
                before, disk[ws] = disk[ws], on_disk(target)
                check_disk(what, ws, expected[ws], before, disk[ws], done, home)
            # The package is made again for each commit, from that commit's build:
            # what it prints changes exactly when the edit reaches the tools binary.
            before, packaged = packaged, package(home, jobs) if "tools" in ran else packaged
            if (packaged != before) != ("tools_f" in reach([crate], USED_BY)):
                fail("%s: the package went from %r to %r" % (what, before, packaged), done, home)
            again, reply, seconds = run_gate(gate, repo, commit, env)
            if again.returncode != 0 or reply.get("status") != "pass" or reply.get("jobs") or new_jobs(home, known):
                fail("%s: the same request again did not answer pass with nothing to run: %r" % (what, reply.get("status")), again, home)
            for ws, target in sorted(targets.items()):
                if on_disk(target) != disk[ws]:
                    fail("%s: the same request again wrote to the %s target" % (what, ws), again, home)
            print("  the same again: pass in %.1f s, nothing queued, nothing written" % seconds)


if __name__ == "__main__":
    main()
