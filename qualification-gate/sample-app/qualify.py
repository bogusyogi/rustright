#!/usr/bin/env python3
"""Take the sample workspace through the gate, twice.

The first run is cold: checks, lints, docs, test build, release build, tests.
The second run asks for exactly the same thing and must compile nothing.

Usage: qualify.py <gate binary> <repository> <commit>
The owner's step list is steps.json beside this file. Exit 0 means both runs
behaved; anything else prints why.
"""
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import time


def run_gate(gate, repo, commit, env):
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


if __name__ == "__main__":
    main()
