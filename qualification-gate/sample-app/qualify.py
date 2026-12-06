#!/usr/bin/env python3
"""Take the sample workspace through the gate: cold, the same again, then three edits.

The first run is cold: checks, lints, docs, test build, release build, tests.
The second run asks for exactly the same thing and must compile nothing.

Then three commits follow, each made from the one before, and each must make
cargo rebuild exactly the crates it affects, in every step, and no other:

  a leaf edit            sample-core's source          sample-core, sample-app
  a build-script input   sample-built's greeting.txt   sample-built, sample-app
  a feature              sample-app's default feature  sample-app

A crate rebuilt that the edit does not affect fails the run. So does an affected
crate that was not rebuilt, and the sample's own tests fail on a stale one: they
read greeting.txt when they run, and they know which feature they were built with.
After each edit the same request is asked again and must run nothing.

The commits are made with git plumbing: no working tree is touched and no
branch moves. They are loose objects in the repository and nothing refers to them.

Usage: qualify.py <gate binary> <repository> <commit>
The owner's step list is steps.json beside this file. Exit 0 means every run
behaved; anything else prints why.
"""
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import time


def run_gate(gate, repo, commit, env):
    """One request for the commit, to the release build and the tests."""
    started = time.time()
    done = subprocess.run([gate, "ci", repo, "--to", "build", "--commit", commit, "--json"],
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
CRATES = {"sample-core", "sample-macros", "sample-built", "sample-app"}
# The edits, in order. Each is (what it is, file, text to find, text to put, crates it affects).
EDITS = [
    ("leaf edit", SAMPLE + "crates/sample-core/src/lib.rs",
     b"    left + right\n", b"    right + left\n", {"sample-core", "sample-app"}),
    ("build-script input edit", SAMPLE + "crates/sample-built/greeting.txt",
     b"hello from the build script\n", b"hello again from the build script\n", {"sample-built", "sample-app"}),
    ("feature change", SAMPLE + "crates/sample-app/Cargo.toml",
     b"default = []\n", b'default = ["loud"]\n', {"sample-app"}),
]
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


def rebuilt(step):
    """The sample's crates cargo rebuilt in a step, and those it left alone, from the step's log."""
    built, fresh = set(), set()
    for line in pathlib.Path(step["log"]).read_text(errors="replace").splitlines():
        found = CARGO_LINE.match(line)
        if found and found.group(2) in CRATES:
            (fresh if found.group(1) == "Fresh" else built).add(found.group(2))
    return built, fresh - built


def new_job(home, known):
    """The one job a run added to the home."""
    results = [p for p in sorted(pathlib.Path(home, "jobs").glob("*/result.json")) if p.parent.name not in known]
    if len(results) != 1:
        return None
    known.add(results[0].parent.name)
    return json.loads(results[0].read_text())


def check_edit(what, affected, job, done, home):
    """Every step ran, none rebuilt a crate the edit does not affect, and between
    them the lint, the docs and the test build each rebuilt all that it does."""
    for step in job["steps"]:
        if step.get("status") != "pass" or not step.get("log"):
            fail("%s: step %s did not run and pass: %r" % (what, step.get("name"), step.get("status")), done, home)
        built, fresh = rebuilt(step)
        seen = (step.get("cache") or {})
        print("  %-8s rebuilt %-28s left alone %-42s %5.1f s" % (
            step["name"], ", ".join(sorted(built)) or "nothing", ", ".join(sorted(fresh)) or "nothing", step.get("seconds", 0)))
        if built - affected:
            fail("%s: step %s rebuilt more than the edit affects: %s" % (what, step["name"], sorted(built - affected)), done, home)
        if seen.get("unexpected"):
            fail("%s: step %s had rebuilds the gate could not account for: %r" % (what, step["name"], seen["unexpected"]), done, home)
        if step["name"].startswith("b:") and built != affected:
            fail("%s: step %s rebuilt %s, not exactly the affected %s" % (
                what, step["name"], sorted(built), sorted(affected)), done, home)
        if step["name"].startswith("test:") and built:
            fail("%s: the tests compiled %s; they run what was built" % (what, sorted(built)), done, home)
        if built | fresh != CRATES:
            fail("%s: step %s did not account for every crate: %s" % (what, step["name"], sorted(built | fresh)), done, home)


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
        for what, path, find, put, affected in EDITS:
            commit = commit_with(repo, commit, what, path, find, put)
            done, reply, seconds = run_gate(gate, repo, commit, env)
            job = new_job(home, known)
            if done.returncode != 0 or job is None or job.get("status") != "pass":
                fail("%s: the run did not pass as one job: %r" % (what, job and job.get("status")), done, home)
            print("%s (%s): pass in %.1f s; affected: %s" % (what, path[len(SAMPLE):], seconds, ", ".join(sorted(affected))))
            check_edit(what, affected, job, done, home)
            again, reply, seconds = run_gate(gate, repo, commit, env)
            if again.returncode != 0 or reply.get("status") != "pass" or reply.get("jobs") or new_job(home, known):
                fail("%s: the same request again did not answer pass with nothing to run: %r" % (what, reply.get("status")), again, home)
            print("  the same again: pass in %.1f s, nothing queued" % seconds)


if __name__ == "__main__":
    main()
