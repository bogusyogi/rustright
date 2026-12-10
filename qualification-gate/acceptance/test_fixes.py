"""Acceptance tests for what the Go gate changed from simple-gate 0.4.0.

One test per fix. Each fails on 0.4.0's behaviour and passes on this gate.
They drive the real program, as test_gate.py does.

Run:  python3 -m unittest discover -s acceptance -v
"""

import hashlib
import json
import os
import pathlib
import shutil
import signal
import subprocess
import sys
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_gate as t  # noqa: E402

PY = t.PY
util = t.util

LINT_PY = """import json, os, sys, time
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "lint", "files": sys.argv[1:], "at": time.time()}) + "\\n")
sys.exit(1 if open("policy/mode").read().strip() == "strict" else 0)
"""

ENV_PY = """import json, os, sys
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "env", "where": sys.argv[1], "env": {
        name: os.environ.get(name) for name in (
            "RUSTFLAGS", "RUSTC_WRAPPER", "MAKEFLAGS", "CARGO_TARGET_DIR",
            "GIT_DIR", "GATE_TEST_KEEP", "PATH", "CARGO_PROFILE_RELEASE_OPT_LEVEL")}}) + "\\n")
"""

FIXER_PY = """import sys
open(sys.argv[1], "w").write("rewritten by a check\\n")
"""


class Fixes(t.Base):

    # -- the per-file check, both ways it was wrong ---------------------------
    def per_file_repo(self):
        self.write("tools/lint.py", LINT_PY)
        self.write("tools/step.py", t.STEP_PY)
        self.write("policy/mode", "ok\n")
        self.write("src/a.txt", "one\n")
        self.write("src/b.txt", "two\n")
        self.write("gate.json", json.dumps({
            "checks": [{"id": "lint", "cmd": "%s tools/lint.py" % PY,
                        "reads": ["src", "policy", "tools"], "files": ["*.txt"]}],
            "workspaces": [{"id": "ws", "dir": "src", "reads": ["src", "tools"],
                            "b": ["%s ../tools/step.py ws-b a.txt" % PY]}]}))
        return self.commit_all("first")

    def test_a_changed_policy_file_is_not_answered_with_a_stale_pass(self):
        # 0.4.0 answered the second run "cached pass": the per-file record
        # left out every file the check reads other than the matched ones.
        self.per_file_repo()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (0, "pass"))
        self.write("policy/mode", "strict\n")
        self.commit_all("the policy now fails every file; no source changed")
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        self.assertEqual(reply["class_a"]["checks"][0]["files"], "2 of 2")
        self.assertEqual(reply["class_a"]["counts"]["cached"], 0)
        self.write("policy/mode", "ok\n")
        self.commit_all("back to the first policy")
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 0)

    def test_a_queued_job_is_not_refused_because_another_commit_was_checked(self):
        # 0.4.0 kept only the latest commit's files in the per-file record,
        # so the job queued for the first commit was refused at the broker's
        # door with class-a-not-passed.
        self.per_file_repo()
        self.start_services(broker=False)
        code, first = self.run_json("b")
        self.assertEqual(first["status"], "queued")
        self.write("src/a.txt", "one, edited\n")
        self.commit_all("a second commit, checked while the first job waits")
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.start_services(gate=False)
        code, results = self.wait(first)
        self.assertEqual(results[0]["status"], "pass", results[0])
        self.assertEqual(code, 0)

    # -- the build environment ------------------------------------------------
    def test_steps_do_not_inherit_compiler_settings_unless_declared(self):
        self.write("tools/env.py", ENV_PY)
        cfg = {"checks": [{"id": "env-a", "cmd": "%s tools/env.py check" % PY}],
               "workspaces": [{"id": "ws", "dir": ".",
                               "b": ["%s tools/env.py build" % PY]}]}
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        self.env.update(RUSTFLAGS="--cfg from_the_shell", MAKEFLAGS="-j99",
                        RUSTC_WRAPPER="/nowhere/some-wrapper", GIT_DIR="/nowhere/.git",
                        CARGO_TARGET_DIR="/nowhere/target", GATE_TEST_KEEP="kept",
                        CARGO_PROFILE_RELEASE_OPT_LEVEL="0")
        self.start_services()
        self.full_pass("b")
        seen = {l["where"]: l["env"] for l in self.ledger_lines("env")}
        for where in ("check", "build"):
            self.assertIsNone(seen[where]["RUSTFLAGS"], where)
            self.assertIsNone(seen[where]["MAKEFLAGS"], where)
            self.assertIsNone(seen[where]["RUSTC_WRAPPER"], where)
            self.assertIsNone(seen[where]["GIT_DIR"], where)
            # 9 December 2026: a variable the step list does not name was
            # passed on, and was in no key. Now only the system's few are.
            self.assertIsNone(seen[where]["GATE_TEST_KEEP"], where)
            self.assertIsNone(seen[where]["CARGO_PROFILE_RELEASE_OPT_LEVEL"], where)
            self.assertTrue(seen[where]["PATH"], where)
        self.assertIsNone(seen["check"]["CARGO_TARGET_DIR"])
        self.assertTrue(seen["build"]["CARGO_TARGET_DIR"].startswith(util.home()))
        # the owner declares RUSTFLAGS: it is passed on, and it is in the keys
        cfg["env"] = ["RUSTFLAGS", "CARGO_PROFILE_RELEASE_OPT_LEVEL"]
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("declare RUSTFLAGS")
        open(self.ledger, "w").close()
        self.full_pass("b")
        seen = {l["where"]: l["env"] for l in self.ledger_lines("env")}
        self.assertEqual(seen["build"]["RUSTFLAGS"], "--cfg from_the_shell")
        # a declared profile setting changed is a miss, not a reused binary
        self.stop_services()
        self.env["CARGO_PROFILE_RELEASE_OPT_LEVEL"] = "1"
        self.start_services()
        open(self.ledger, "w").close()
        self.full_pass("b")
        self.assertEqual({l["where"]: l["env"] for l in self.ledger_lines("env")}["build"]["CARGO_PROFILE_RELEASE_OPT_LEVEL"], "1")
        self.assertIsNone(seen["build"]["MAKEFLAGS"])
        # what a step gets from the system is in the keys too: a new value
        # runs the step again
        self.stop_services()
        self.env["TZ"] = "UTC+3"
        self.start_services()
        open(self.ledger, "w").close()
        self.full_pass("b")
        self.assertIn("build", {l["where"] for l in self.ledger_lines("env")},
                      "a system variable the step gets changed, and its pass was reused")
        # ACCEPTANCE C.1, the other half: a variable that cannot reach a step
        # (undeclared, not the system's) changed does not change any key
        self.stop_services()
        self.env.update(GATE_TEST_KEEP="changed", MAKEFLAGS="-j7")
        self.start_services()
        open(self.ledger, "w").close()
        self.assertEqual(self.run_json("b")[1]["status"], "pass")
        self.assertEqual(self.ledger_lines("env"), [], "a variable no step gets changed, and a pass was not reused")

    def test_a_fingerprint_is_taken_in_the_toolchain_the_step_runs(self):
        # 9 December 2026: fingerprints ran in the service's own folder, so a
        # commit that pinned another toolchain kept the old one's passes.
        self.make_toy()
        cfg = t.toy_config()
        # as rustup does: the nearest rust-toolchain.toml at or above the folder
        cfg["fingerprints"] = ["%s -c \"import pathlib; here = pathlib.Path.cwd(); print([(d / 'rust-toolchain.toml').read_text() "
                               "for d in [here, *here.parents] if (d / 'rust-toolchain.toml').exists()][:1])\"" % PY]
        self.write("gate.json", json.dumps(cfg))
        self.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.80\"\n")
        self.commit_all("pin a toolchain")
        self.start_services()
        self.full_pass("b")
        self.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.81\"\n")
        self.commit_all("another toolchain")
        open(self.ledger, "w").close()
        self.full_pass("b")
        self.assertTrue(self.ledger_lines("step"), "a new toolchain reused the old one's passes")
        code, reply = self.run_json("b")  # the identical request reuses everything
        self.assertEqual(reply["status"], "pass", reply)

    def test_a_tool_changed_between_two_requests_is_seen_by_the_second(self):
        # 9 December 2026: a fingerprint was kept
        # for a minute, so a toolchain changed within it reused the old passes.
        self.make_toy()
        version = os.path.join(self.tmp, "tool-version.txt")
        with open(version, "w") as f:
            f.write("1.80\n")
        cfg = t.toy_config()
        cfg["fingerprints"] = ["%s -c \"print(open(r'%s').read())\"" % (PY, version)]
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("fingerprint a tool")
        self.start_services()
        self.full_pass("b")
        code, reply = self.run_json("b")  # the service now holds the fingerprint
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)
        with open(version, "w") as f:
            f.write("1.81\n")
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued", ("a tool changed seconds ago reused the old tool's passes", reply))

    def test_a_tool_changed_while_the_checks_ran_stores_no_pass(self):
        # 10 December 2026: fingerprints were taken once, before the checks, so
        # a tool swapped while they ran had its pass stored under the old one's key.
        self.make_toy()
        version = os.path.join(self.tmp, "tool-version.txt")
        with open(version, "w") as f:
            f.write("1.80\n")
        cfg = t.toy_config()
        cfg["fingerprints"] = ["%s -c \"print(open(r'%s').read())\"" % (PY, version)]
        swap = "%s -c \"open(r'%s', 'w').write('1.81')\"" % (PY, version)
        cfg["checks"].append({"id": "swap", "cmd": swap, "reads": ["tools"]})
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("a check that swaps the tool")
        self.start_services(broker=False)
        for _ in range(2):  # nothing was stored the first time, so it all runs again
            code, reply = self.run_json("check")
            self.assertNotEqual(reply["status"], "pass", reply)
            self.assertIn("changed while they ran; no pass was stored", json.dumps(reply))
            with open(version, "w") as f:
                f.write("1.80\n")
        cfg["checks"] = [c for c in cfg["checks"] if c["id"] != "swap"]
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("the same tool throughout")
        code, reply = self.run_json("check")
        self.assertEqual((reply["status"], reply["class_a"]["counts"]["cached"]), ("pass", 0), reply)
        code, reply = self.run_json("check")
        self.assertEqual((reply["status"], reply["class_a"]["counts"]["ran"]), ("pass", 0), reply)

    def test_a_broker_started_with_other_values_is_not_answered_from_the_services(self):
        # 9 December 2026: the service keyed with
        # its own environment, while steps run with the broker's.
        self.make_toy()
        cfg = t.toy_config()
        cfg["env"] = cfg.get("env", []) + ["GATE_TEST_FLAVOUR"]
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("a declared variable")
        self.env["GATE_TEST_FLAVOUR"] = "a"
        self.start_services()
        self.full_pass("b")
        code, reply = self.run_json("b")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)
        self.procs.pop("broker").terminate()
        time.sleep(1)
        os.remove(util.p("state", "broker.alive")) if os.path.exists(util.p("state", "broker.alive")) else None
        self.env["GATE_TEST_FLAVOUR"] = "b"
        self.start_services(gate=False)
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued", "steps that will see b were answered from a pass made with a")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        code, reply = self.run_json("b")  # the identical request reuses everything
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)

    def test_two_repositories_with_the_same_tree_share_no_result(self):
        # 9 December 2026: keys held no repository, so a second repository
        # with the same files was answered with the first one's passes.
        self.make_toy()
        self.start_services()
        self.full_pass("b")
        other = os.path.join(self.tmp, "other")
        t.sh(self.tmp, "git", "clone", "-q", self.repo, other)
        open(self.ledger, "w").close()
        code, out = self.gate("run", other, "--to", "b", "--json")
        reply = json.loads(out)
        self.assertEqual(reply["status"], "queued", reply)
        self.assertGreater(reply["class_a"]["counts"]["ran"], 0, "the other repository's checks were reused")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertTrue(self.ledger_lines("step"), "the other repository's steps were reused")

    # -- a check that edits what it checks ------------------------------------
    def test_trim_removes_only_what_is_old_and_never_while_a_job_waits(self):
        # RR-8, DECISIONS.md G5.
        self.make_toy()
        self.start_services()
        reply = self.full_pass("build")
        job = reply["jobs"][0]["job"]
        rkey = t.commit.repo_key(self.repo)
        target = util.p("builds", rkey, "target", "ws1")
        code, out = self.gate("trim")
        self.assertEqual(code, 0, out)
        self.assertTrue(os.path.isdir(util.p("jobs", job)) and os.path.isdir(target))
        old = time.time() - 30 * 86400
        for root in ("jobs", "builds", "cache", "verdicts", "artifacts"):
            for folder, dirs, files in os.walk(util.p(root)):
                for name in dirs + files:
                    os.utime(os.path.join(folder, name), (old, old))
        self.stop_services()             # so no broker takes the job that waits below
        busy = util.p("queue", "someone.json")
        with open(busy, "w") as fh:
            fh.write("{}")
        code, out = self.gate("trim")
        self.assertEqual(code, 1, out)
        self.assertIn("a job is queued", out)
        self.assertTrue(os.path.isdir(util.p("jobs", job)))
        os.remove(busy)
        code, out = self.gate("trim", "--days", "14")
        self.assertEqual(code, 0, out)
        self.assertFalse(os.path.exists(util.p("jobs", job)))
        self.assertFalse(os.path.exists(target))
        self.assertFalse(os.path.exists(util.p("builds", rkey, "ws", "ws1")))
        self.assertEqual([f for _, _, f in os.walk(util.p("verdicts")) if f], [])
        # what was removed is made again when asked for
        self.start_services()
        self.full_pass("build")
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one\n")

    def test_trim_keeps_what_was_reused_lately_however_old_it_was_written(self):
        # A pass answered from the store is a use: trim judges by last use,
        # so a build in daily use is never removed for having been written long ago.
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        # Everything the gate keeps is made a month old, except what is in the
        # targets and copies themselves, whose times are part of what reuse checks.
        old = time.time() - 30 * 86400
        for root in ("jobs", "cache", "verdicts", "artifacts"):
            for folder, dirs, files in os.walk(util.p(root)):
                for name in dirs + files:
                    os.utime(os.path.join(folder, name), (old, old))
        rkey = t.commit.repo_key(self.repo)
        for ws in ("ws1", "ws2"):
            for path in (util.p("builds", rkey, "target", ws, ".gate-last-built.json"), util.p("builds", rkey, "ws", ws)):
                os.utime(path, (old, old))
        code, again = self.run_json("build")
        self.assertEqual((again["status"], again.get("jobs")), ("pass", []), again)
        self.stop_services()
        code, out = self.gate("trim")
        self.assertEqual(code, 0, out)
        self.start_services()
        code, again = self.run_json("build")
        self.assertEqual((again["status"], again.get("jobs")), ("pass", []), again)

    def test_a_check_that_edits_a_tracked_file_fails_and_no_check_is_run_twice(self):
        # G2: each check runs once in a request. When files were edited, every
        # check of that run fails and stores no pass; none is run again to
        # find which check did it.
        self.make_toy()
        cfg = t.toy_config()
        runs = os.path.join(self.tmp, "runs.txt")
        cfg["checks"].append({"id": "fixer", "reads": ["ws1", "tools"],
                              "cmd": "%s tools/fixer.py ws1/src.txt" % PY})
        cfg["checks"].append({"id": "counted", "reads": ["docs"],
                              "cmd": "%s -c \"open(r'%s', 'a').write('ran\\n')\"" % (PY, runs)})
        self.write("tools/fixer.py", FIXER_PY)
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("add a check that rewrites a tracked file")
        self.start_services()
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        self.assertEqual(self.read(runs), "ran\n")                        # once, not again to name the editor
        by_id = {c["id"]: c for c in reply["class_a"]["checks"]}
        for check in ("fixer", "counted", "ws1-clean", "ws2-clean", "docs"):
            self.assertEqual((by_id[check]["status"], by_id[check]["edited"]), ("fail", ["ws1/src.txt"]), check)
        self.assertIn("must leave tracked files", by_id["fixer"]["tail"])
        self.assertEqual(reply["jobs"], [])
        self.assertEqual(self.labels(), [])
        # the copy was put back, and the developer's repository never touched
        copy = util.p("builds", t.commit.repo_key(self.repo), "check-src")
        self.assertEqual(self.read(copy, "ws1", "src.txt"), "one\n")
        self.assertEqual(self.read(self.repo, "ws1", "src.txt"), "one\n")
        self.assertEqual(t.commit.dirty(self.repo), [])
        # no pass was stored for any of them, so all run and fail again
        code, reply = self.run_json("check")
        self.assertEqual((reply["status"], reply["class_a"]["counts"]["cached"]), ("class-a-failed", 0))
        self.assertEqual(self.read(runs), "ran\nran\n")
        code, out = self.gate("run", self.repo)
        self.assertIn("changed tracked files", out)

    def test_a_single_check_that_edits_a_tracked_file_fails(self):
        self.write("tools/fixer.py", FIXER_PY)
        self.write("a.txt", "as committed\n")
        self.write("gate.json", json.dumps({"checks": [
            {"id": "fixer", "cmd": "%s tools/fixer.py a.txt" % PY}]}))
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        self.assertEqual(reply["class_a"]["checks"][0]["edited"], ["a.txt"])

    # -- whose step list ------------------------------------------------------
    def test_a_step_list_in_the_commit_is_not_accepted_by_default(self):
        # 0.4.0 accepted the commit's gate.json unless told otherwise, so a
        # commit could change what it was checked against.
        self.make_toy()
        del self.env["GATE_OWNER_ONLY"]
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (2, "no-config"))
        self.assertIn("owner step lists only", reply["error"])
        self.assertEqual(self.ledger_lines(), [])
        util.write_json(util.p("owner", "repo.json"), t.toy_config())
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (0, "pass"))
        self.assertTrue(reply["steps_from"].startswith("owner: "))

    # -- the compiler stand-in -------------------------------------------------
    def test_the_stand_in_refuses_whatever_is_not_a_question(self):
        # 0.4.0's stand-in refused only a command line naming a crate, so a
        # bare compile of one file went through. Now anything that is not a
        # question about the compiler needs a lease.
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        wrapper = util.p("bin", "gate-rustc" + t.EXE)
        env = dict(self.env)
        env.pop("GATE_LEASE", None)
        compiler = [sys.executable, "-c", "print('compiled')"]

        def run(args, **extra):
            return subprocess.run([wrapper] + args, env=dict(env, **extra),
                                  capture_output=True, text=True)

        refused = run(compiler + ["main.rs"])
        self.assertEqual(refused.returncode, 1)
        self.assertIn("only allowed inside the gate", refused.stderr)
        self.assertNotIn("compiled", refused.stdout)
        self.assertEqual(len(util.lines("logs", "refused.log")), 1)
        question = run([sys.executable, "--version"])
        self.assertEqual(question.returncode, 0, question.stderr)
        forged = run(compiler + ["main.rs"], GATE_LEASE="ab" * 16)
        self.assertEqual(forged.returncode, 1)
        lease = "cd" * 16
        with open(util.p("leases", lease), "w") as fh:
            fh.write("a job\n")
        # a lease file written by hand is not a lease (RR-3, 6 December 2026)
        handmade = run(compiler + ["main.rs"], GATE_LEASE=lease)
        self.assertEqual(handmade.returncode, 1)
        self.assertNotIn("compiled", handmade.stdout)
        # a lease bound to a step whose process tree the asker is in
        util.write_json(util.p("leases", lease), {"job": "j", "stage": "build", "ops": ["compile"], "root": os.getpid()})
        allowed = run(compiler + ["main.rs"], GATE_LEASE=lease)
        self.assertEqual((allowed.returncode, allowed.stdout.strip()), (0, "compiled"))


class LoopCauses(t.Base):
    """One test per way the old gate and broker stopped runs that the SSOT
    records and that test_gate.py does not already cover."""

    def test_lock_files_left_on_disk_stop_nothing(self):
        # SSOT 5.5: 11 runs stopped on a run lock. Here a lock is held by the
        # operating system for a live process, so a file left behind by a
        # dead one means nothing and nobody ever clears one by hand.
        self.make_toy()
        for name in ("gate.lock", "broker.lock", "runner.lock"):
            with open(util.p("state", name), "w") as fh:
                fh.write("left by a process that died\n")
        with open(util.p("leases", "ab" * 16), "w") as fh:
            fh.write("a lease left by a dead runner\n")
        self.start_services()
        self.full_pass("b")

    def test_an_interrupted_job_is_simply_run_again(self):
        # master v6 5.4: a killed run lost its result and the next run then
        # stopped. Here the same request is asked again and passes.
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "3"
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1")
        state = self.wait_for(lambda: self.running().get("step_pid") and self.running())
        os.kill(state["runner_pid"], 9)
        job = reply["jobs"][0]["job"]
        result = self.wait_for(lambda: util.read_json(util.p("jobs", job, "result.json")))
        self.assertEqual((result["status"], result["outcome"]),
                         ("interrupted", "infrastructure"))
        self.env["GATE_TEST_SLEEP"] = "0.1"
        code, again = self.run_json("b", "--workspace", "ws1")
        self.assertEqual(again["status"], "queued")
        self.assertNotEqual(again["jobs"][0]["job"], job)
        code, results = self.wait(again)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))

    def test_every_result_says_which_kind_it_is(self):
        # Legion's failure rules treat "did not start", "the code failed" and
        # "the machine failed" differently. The gate says which, so nothing
        # downstream guesses from an exit code.
        sha = self.make_toy()
        self.start_services(broker=False)
        code, reply = self.run_json("b")
        first, second = [j["job"] for j in reply["jobs"]]
        code, out = self.gate("cancel", second)
        self.assertEqual(code, 0)
        cancelled = util.read_json(util.p("jobs", second, "result.json"))
        self.assertEqual((cancelled["status"], cancelled["outcome"], cancelled["steps"]),
                         ("cancelled", "cancelled", []))
        code, out = self.gate("wait", second, "--timeout", "5")
        self.assertEqual(code, 1)          # never reported as a pass
        self.assertIn("cancelled", out)
        util.write_json(util.p("queue", "0000-forged.json"),
                        {"repo": self.repo, "commit": sha, "workspace": "ws1", "to": "b"})
        self.start_services(gate=False)
        self.gate("wait", first, "0000-forged", "--timeout", "60")
        outcome = lambda job: util.read_json(util.p("jobs", job, "result.json"))["outcome"]
        self.assertEqual(outcome(first), "pass")
        self.assertEqual(outcome("0000-forged"), "refused")
        self.write("ws1/src.txt", "FAILB\n")
        self.commit_all()
        code, reply = self.run_json("b", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual((results[0]["status"], results[0]["outcome"]),
                         ("fail", "code-failure"))
        code, out = self.gate("status", "no-such-job")
        self.assertIn("unknown", out)


TEST_PY = """import json, os, sys, time
label = sys.argv[1]
start = time.time()
time.sleep(float(sys.argv[2]))
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "test", "label": label, "start": start, "end": time.time(),
                         "lease": os.environ.get("GATE_LEASE"), "lane": os.environ.get("GATE_LANE")}) + "\\n")
sys.exit(1 if open("src.txt").read().startswith("FAILTEST") else 0)
"""


class TestsOutsideTheBroker(t.Base):
    """Adrian, 5 Dec: tests build through the broker and run outside it. The
    broker manages resources; holding it up for tests is unacceptable.
    Contract lines AA08 and AA09."""

    def config(self, name, seconds):
        return {"checks": [{"id": "ok", "cmd": "%s tools/check.py ok ws/src.txt" % PY}],
                "workspaces": [
                    {"id": "ws", "dir": "ws", "reads": ["ws", "tools"],
                     "b": ["%s ../tools/step.py %s-b src.txt" % (PY, name)],
                     "build": ["%s ../tools/step.py %s-build src.txt" % (PY, name)],
                     "tests": ["%s ../tools/test.py %s-test %s" % (PY, name, seconds)]},
                    {"id": "other", "dir": "ws", "reads": ["ws", "tools"],
                     "b": ["%s ../tools/step.py %s-other-b src.txt" % (PY, name)]}],
                "env": list(t.TEST_ENV)}

    def make(self, repo, name, seconds):
        os.makedirs(repo, exist_ok=True)
        if not os.path.isdir(os.path.join(repo, ".git")):
            t.sh(repo, "git", "init", "-q")
            t.sh(repo, "git", "config", "user.email", "t@example.com")
            t.sh(repo, "git", "config", "user.name", "test")
        for rel, text in (("tools/check.py", t.CHECK_PY), ("tools/step.py", t.STEP_PY),
                          ("tools/test.py", TEST_PY), ("ws/src.txt", name + "\n"),
                          ("gate.json", json.dumps(self.config(name, seconds)))):
            path = os.path.join(repo, rel)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w") as fh:
                fh.write(text)
        t.sh(repo, "git", "add", "-A")
        t.sh(repo, "git", "commit", "-q", "-m", "first")

    def ask(self, repo, *extra, to="b"):
        code, out = self.gate("run", repo, "--to", to, "--json", *extra)
        return json.loads(out)

    def test_another_repository_builds_while_the_tests_run(self):
        other = os.path.join(self.tmp, "repo2")
        # The tests run for eight seconds: long enough for three requests and
        # two jobs on a slow Windows runner, where three seconds was once not.
        self.make(self.repo, "one", "8")
        self.make(other, "two", "0.1")
        self.start_services()
        first = self.ask(self.repo, "--workspace", "ws")
        self.wait_for(lambda: self.ledger_lines("step"))        # one-b has run
        second = self.ask(other, "--workspace", "ws")           # another repository
        third = self.ask(self.repo, "--workspace", "other")     # another workspace of this one
        fourth = self.ask(self.repo, "--workspace", "ws", to="build")   # the same workspace
        jobs = [r["jobs"][0]["job"] for r in (first, second, third, fourth)]
        state = self.wait_for(lambda: util.read_json(util.p("state", "testing", jobs[0] + ".json")))
        code, out = self.gate("status", jobs[0])
        self.assertIn("testing", out)
        # the first has not answered yet: asking for the same thing is refused
        again = self.ask(self.repo, "--workspace", "ws")
        self.assertEqual((again["status"], again["busy"][0]["job"], again["busy"][0]["state"]),
                         ("busy", jobs[0], "testing"))
        code, out = self.gate("wait", *jobs, "--timeout", "60")
        self.assertEqual(code, 0, out)
        steps = {l["label"]: l for l in self.ledger_lines("step")}
        test = [l for l in self.ledger_lines("test") if l["label"] == "one-test"][0]
        # other work finished while these tests were still running: the
        # tests held up neither another repository nor another workspace
        self.assertLess(steps["two-b"]["end"], test["end"])
        self.assertLess(steps["one-other-b"]["end"], test["end"])
        # the same workspace's next job waited: its copy and target were in use
        self.assertGreaterEqual(steps["one-build"]["start"], test["end"])
        # tests run with no lease, so they cannot compile
        self.assertEqual((test["lease"], test["lane"]), (None, "test"))
        result = util.read_json(util.p("jobs", jobs[0], "result.json"))
        self.assertEqual([(s["name"], s["status"]) for s in result["steps"]],
                         [("b:1", "pass"), ("test:1", "pass")])
        # a test pass is stored: the same commit again has nothing to run
        again = self.ask(self.repo, "--workspace", "ws")
        self.assertEqual((again["status"], again["jobs"], again["cached"]), ("pass", [], ["ws"]))

    def test_a_failing_test_fails_the_job_and_is_not_stored(self):
        self.make(self.repo, "FAILTEST", "0.1")
        self.start_services()
        reply = self.ask(self.repo, "--workspace", "ws")
        code, results = self.wait(reply)
        self.assertEqual(code, 1)
        self.assertEqual((results[0]["status"], results[0]["outcome"]), ("fail", "code-failure"))
        self.assertEqual(results[0]["steps"][-1]["name"], "test:1")
        again = self.ask(self.repo, "--workspace", "ws")
        self.assertEqual(again["jobs"][0]["steps"], ["test:1"])     # b is cached; the test is not

    def test_a_runner_killed_during_tests_is_reported_and_the_queue_moves(self):
        self.make(self.repo, "one", "30")
        self.start_services()
        first = self.ask(self.repo, "--workspace", "ws")
        job = first["jobs"][0]["job"]
        marker = self.wait_for(lambda: (util.read_json(util.p("state", "testing", job + ".json")) or {}).get("step_pid")
                               and util.read_json(util.p("state", "testing", job + ".json")))
        second = self.ask(self.repo, "--workspace", "other")
        runner = int(self.read(util.p("logs", "broker.log")).count("start "))  # the broker is alive
        self.assertGreaterEqual(runner, 1)
        runner_pid = int(marker["runner_pid"])
        self.assertTrue(t.pid_alive(runner_pid))
        os.kill(runner_pid, signal.SIGTERM if os.name == "nt" else signal.SIGKILL)
        result = self.wait_for(lambda: util.read_json(util.p("jobs", job, "result.json")))
        self.assertEqual((result["status"], result["outcome"]), ("interrupted", "infrastructure"))
        self.assertFalse(t.pid_alive(marker["step_pid"]))
        code, out = self.gate("wait", second["jobs"][0]["job"], "--timeout", "60")
        self.assertEqual(code, 0, out)


class OverWhenTheRunnerHasLetGo(t.Base):
    """6 December, found by the sample workspace on Windows. `gate ci` answered
    as soon as a job's result file was there. The runner writes that file
    first and lets go last, so for a moment after the answer it still held
    its lock and its marker was still in the home; the same request asked
    again at once was refused with "unfinished jobs in this home".

    These tests do not wait for that moment to happen. They hold one of the
    job's locks themselves, as a runner that has not let go would, and the
    gate must not answer until it is released."""

    config, make = TestsOutsideTheBroker.config, TestsOutsideTheBroker.make   # the same toy repository

    def setUp(self):
        super().setUp()
        self.make(self.repo, "one", "1.5")       # its tests take a second and a half
        self.env["GATE_TEST_SLEEP"] = "0"

    def hold(self, path):
        """Take an OS lock the way the gate's own processes do."""
        deadline = time.time() + 20
        while True:
            fh = None
            try:
                fh = open(path, "a+")        # on Windows an open handle is the lock
                if os.name != "nt":
                    import fcntl
                    fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                return fh
            except OSError:
                if fh:
                    fh.close()
                if time.time() > deadline:
                    self.fail("could not take " + path)
                time.sleep(0.02)

    def in_tests(self):
        """The one job, once its tests are running. Only the folder is listed:
        opening the marker on Windows would itself keep the runner from removing it."""
        folder = util.p("state", "testing")
        # only whole markers: a file the gate is writing is there for an instant under another name
        names = self.wait_for(lambda: os.path.isdir(folder) and [n for n in os.listdir(folder) if n.endswith(".json")])
        return names[0][:-len(".json")]

    def nothing_left(self, job):
        self.assertEqual(os.listdir(util.p("state", "testing")), [])
        self.assertEqual(os.listdir(util.p("state", "running")), [])
        self.assertEqual(os.listdir(util.p("queue")), [])
        for name in ("run.lock", "tests.lock"):
            self.assertFalse(util.lock_held(util.p("jobs", job, name)), name)

    def test_gate_ci_answers_only_when_its_runner_has_let_go(self):
        request = [self.binary, "ci", self.repo, "--to", "b", "--workspace", "ws", "--json"]
        first = subprocess.Popen(request, env=self.env, cwd=self.repo, text=True,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            job = self.in_tests()
            held = self.hold(util.p("jobs", job, "run.lock"))   # the runner gave it back for the tests
            result = util.p("jobs", job, "result.json")
            self.wait_for(lambda: os.path.exists(result), 60)
            time.sleep(1.5)                                     # many times the gate's own look every 0.1 s
            self.assertIsNone(first.poll(), "gate ci answered while a lock of its job was still held")
            held.close()
            out, err = first.communicate(timeout=60)
        finally:
            if first.poll() is None:
                first.kill()
        self.assertEqual(first.returncode, 0, out + err)
        self.assertEqual(util.read_json(result)["status"], "pass")
        self.nothing_left(job)
        # What the sample workspace does: the same request again, at once.
        again = subprocess.run(request, env=self.env, cwd=self.repo, capture_output=True, text=True)
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        reply = json.loads(again.stdout)
        self.assertEqual((reply["status"], reply["jobs"], reply["cached"]), ("pass", [], ["ws"]))
        self.assertEqual(len(self.ledger_lines("test")), 1)     # the tests ran once

    def test_gate_wait_answers_only_when_the_runner_has_let_go(self):
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws")
        self.assertEqual(reply["status"], "queued", reply)
        job = self.in_tests()
        self.assertEqual(job, reply["jobs"][0]["job"])
        held = self.hold(util.p("jobs", job, "run.lock"))
        self.wait_for(lambda: os.path.exists(util.p("jobs", job, "result.json")), 60)
        code, out = self.gate("wait", job, "--timeout", "2")
        self.assertEqual(code, 4, out)                          # the result is there; the job is not over
        self.assertIn("still waiting on: " + job, out)
        held.close()
        code, out = self.gate("wait", job, "--timeout", "30")
        self.assertEqual(code, 0, out)
        self.nothing_left(job)
        code, again = self.run_json("b", "--workspace", "ws")   # asked again at once: not "busy"
        self.assertEqual((again["status"], again["jobs"], again["cached"]), ("pass", [], ["ws"]))


class AStateFileThatCouldNotBeRemoved(t.Base):
    """6 December. A runner hands the broker back before its tests: it removes
    its file in state/running and releases its run lock. Windows refuses to
    remove a file another process has open, and the removal was not tried
    again. The file stayed, the broker found it with no run lock held, and
    wrote "interrupted" for a job whose tests were still running."""

    config, make = TestsOutsideTheBroker.config, TestsOutsideTheBroker.make
    in_tests, nothing_left = OverWhenTheRunnerHasLetGo.in_tests, OverWhenTheRunnerHasLetGo.nothing_left

    def setUp(self):
        super().setUp()
        self.make(self.repo, "one", "4")         # tests long enough for the broker to look many times
        self.env["GATE_TEST_SLEEP"] = "1"
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws")
        self.job = reply["jobs"][0]["job"]
        self.state = util.p("state", "running", self.job + ".json")
        self.result = util.p("jobs", self.job, "result.json")

    def passes_and_was_never_interrupted(self):
        code, out = self.gate("wait", self.job, "--timeout", "60")
        self.assertEqual(code, 0, out)
        self.assertEqual(util.read_json(self.result)["status"], "pass")
        self.assertEqual([line for line in util.lines("logs", "broker.log") if "interrupted" in line], [])
        self.nothing_left(self.job)

    def test_a_state_file_left_behind_by_a_live_runner_is_not_a_dead_runner(self):
        """Every system: the file is put back, as if its removal had failed."""
        self.wait_for(lambda: self.running(self.job).get("step_pid"))   # as the runner last wrote it
        text = self.read(self.state)
        self.assertEqual(self.in_tests(), self.job)
        with open(self.state, "w") as fh:
            fh.write(text)
        time.sleep(1.5)                          # the broker looks every 0.3 s
        self.assertFalse(os.path.exists(self.result), util.read_json(self.result))
        self.assertFalse(os.path.exists(self.state), "the broker left the stale file in place")
        self.passes_and_was_never_interrupted()

    def test_a_state_file_someone_has_open_is_not_a_dead_runner(self):
        """Windows is where this bites: the file is held open, as by a reader,
        across the moment the runner removes it."""
        def opened():
            try:
                return open(self.state)
            except OSError:
                return None
        self.wait_for(lambda: self.running(self.job).get("step_pid"))   # the runner has written all it will
        reader = self.wait_for(opened)
        try:
            self.assertEqual(self.in_tests(), self.job)
            time.sleep(1.5)
            self.assertFalse(os.path.exists(self.result), util.read_json(self.result))
        finally:
            reader.close()
        self.passes_and_was_never_interrupted()


class AfterAKilledRun(t.Base):
    """6 December. `gate ci` refused a home in which an earlier `gate ci` had
    been killed ("unfinished jobs in this home"), and went on refusing: nothing
    was running there and nothing ever cleaned it. What a killed run left, with
    no lock held on it, is now closed out and the request runs."""

    def test_gate_ci_closes_out_what_a_killed_run_left_and_then_runs(self):
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "60"
        request = [self.binary, "ci", self.repo, "--to", "b", "--workspace", "ws1", "--json"]
        first = subprocess.Popen(request, env=self.env, cwd=self.repo,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            state = self.wait_for(lambda: self.running().get("step_pid") and self.running(), 60)
        finally:
            first.kill()
            first.wait()
        os.kill(state["runner_pid"], signal.SIGTERM if os.name == "nt" else signal.SIGKILL)
        killed = state["id"]
        self.wait_for(lambda: not util.lock_held(util.p("jobs", killed, "run.lock"))
                      and not util.lock_held(util.p("jobs", killed, "tests.lock")))
        self.assertTrue(os.path.exists(util.p("state", "running", killed + ".json")))
        # and a job the killed run had queued and never started
        queued = "00000000000000000001-aaaaaa"
        util.write_json(util.p("queue", queued + ".json"), dict(state, id=queued, workspace="ws2"))
        self.env["GATE_TEST_SLEEP"] = "0"
        again = subprocess.run(request, env=self.env, cwd=self.repo, capture_output=True, text=True)
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        reply = json.loads(again.stdout)
        self.assertEqual(reply["status"], "queued", reply)
        job = reply["jobs"][0]["job"]
        self.assertEqual(util.read_json(util.p("jobs", job, "result.json"))["status"], "pass")
        left = util.read_json(util.p("jobs", killed, "result.json"))
        self.assertEqual((left["status"], left["outcome"]), ("interrupted", "infrastructure"))
        self.assertFalse(t.pid_alive(state["step_pid"]))
        never = util.read_json(util.p("jobs", queued, "result.json"))
        self.assertEqual((never["status"], never["outcome"]), ("cancelled", "cancelled"))
        self.assertIn("left in the queue by a gate ci that ended first", never["reason"])
        self.assertEqual(self.labels(), ["ws1-b"])               # only the request that was asked for ran
        for folder in (("queue",), ("state", "running"), ("state", "testing")):
            self.assertEqual(os.listdir(util.p(*folder)), [], folder)

    def test_gate_ci_still_refuses_a_home_in_which_a_runner_is_alive(self):
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "6"
        request = [self.binary, "ci", self.repo, "--to", "b", "--workspace", "ws1", "--json"]
        first = subprocess.Popen(request, env=self.env, cwd=self.repo,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        state = self.wait_for(lambda: self.running().get("step_pid") and self.running(), 60)
        first.kill()                                             # the run is killed; its runner is not
        first.wait()
        again = subprocess.run(request, env=self.env, cwd=self.repo, capture_output=True, text=True)
        self.assertEqual(again.returncode, 3, again.stdout + again.stderr)
        self.assertIn("unfinished jobs in this home", again.stderr)
        result = self.wait_for(lambda: util.read_json(util.p("jobs", state["id"], "result.json")), 60)
        self.assertEqual(result["status"], "pass")               # the runner was left to finish its job


class CancelByName(t.Base):
    """Adrian, 5 Dec: a second run of the same thing is rejected, "so agent
    can decide to cancel and rerun". So a job that has started can be
    cancelled, by name, and by nothing else."""

    SLOW = '%s -c "import time; time.sleep(60 if open(\'src.txt\').read().startswith(\'slow\') else 0)"' % PY

    def test_a_running_job_is_cancelled_by_name_and_the_next_one_runs(self):
        self.write("ws/src.txt", "slow\n")
        # ACCEPTANCE H.2: the step starts a child of its own, which must end too
        child_pid = os.path.join(self.tmp, "child.pid")
        slow = ("%s -c \"import subprocess, sys, time; slow = open('src.txt').read().startswith('slow'); "
                "c = slow and subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(60)']); "
                "slow and open(r'%s', 'w').write(str(c.pid)); time.sleep(60 if slow else 0)\"" % (PY, child_pid))
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "ws", "dir": "ws", "reads": ["ws"], "b": [slow]}]}))
        self.commit_all("slow")
        self.start_services()
        code, first = self.run_json("b")
        job = first["jobs"][0]["job"]
        running = self.wait_for(lambda: self.running().get("step_pid") and self.running())
        child = int(self.wait_for(lambda: os.path.exists(child_pid) and pathlib.Path(child_pid).read_text()))
        code, again = self.run_json("b")
        self.assertEqual((again["status"], again["busy"][0]["job"], again["busy"][0]["state"]),
                         ("busy", job, "running"))
        code, out = self.gate("run", self.repo, "--to", "b")
        self.assertIn("cancel it and ask again", out)
        started = time.time()
        code, out = self.gate("cancel", job)
        self.assertEqual(code, 0, out)
        self.assertIn("cancelled running job", out)
        self.assertLess(time.time() - started, 20)
        result = util.read_json(util.p("jobs", job, "result.json"))
        self.assertEqual((result["status"], result["outcome"]), ("cancelled", "cancelled"))
        self.assertFalse(t.pid_alive(running["step_pid"]))
        self.assertFalse(t.pid_alive(child), "the cancelled step's child is still running")
        code, out = self.gate("wait", job, "--timeout", "5")
        self.assertEqual(code, 1)                      # never read as a pass
        code, out = self.gate("cancel", job)
        self.assertEqual(code, 1)                      # nothing left to cancel
        # nothing was stored for the cancelled run; a new commit goes straight in
        self.write("ws/src.txt", "fast\n")
        self.commit_all("fast")
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        code, reply = self.run_json("b", "--commit", result["commit"])
        self.assertEqual(reply["status"], "queued")    # the cancelled commit has no stored pass
        self.gate("cancel", reply["jobs"][0]["job"])


class Integrity(t.Base):
    """Two defects an independent review found in this gate on 5 December,
    each reproduced there with a negative test. Both are fixed; these are
    those tests."""

    def test_a_stored_output_that_was_changed_is_rebuilt_not_served(self):
        self.make_toy()
        self.start_services()
        code, reply = self.run_json("package", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual(code, 0)
        folder = [s for s in results[0]["steps"] if s["name"] == "package:1"][0]["artifacts"]
        stored = os.path.join(folder, "ws1-pack.out")
        good = open(stored, "rb").read()
        planned = lambda reply: [step for job in reply["jobs"] for step in job["steps"]]
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))      # intact: served, nothing runs
        with open(stored, "ab") as fh:
            fh.write(b"tampered")
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertIn("package:1", planned(reply))                            # changed: not served
        code, results = self.wait(reply)
        self.assertEqual(code, 0)
        again = [s for s in results[0]["steps"] if s["name"] == "package:1"][0]
        self.assertIn("no longer what was stored", again["why"])
        self.assertEqual(open(stored, "rb").read(), good)
        self.assertEqual(len([l for l in self.ledger_lines("step") if l["label"] == "ws1-pack"]), 2)
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))

    def test_a_build_step_that_changes_the_commits_files_fails(self):
        self.write("ws/src.txt", "as committed\n")
        edit = '%s -c "open(\'src.txt\', \'a\').write(\'changed by the build\')"' % PY
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "ws", "dir": "ws", "reads": ["ws"], "b": [edit]}]}))
        self.commit_all("a step that edits a tracked file")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        step = results[0]["steps"][-1]
        self.assertEqual((code, results[0]["status"], step["status"], step["reason"]),
                         (1, "fail", "fail", "edited-the-commit"))
        self.assertEqual(step["edited"], ["ws/src.txt"])
        copies = []
        for root, dirs, files in os.walk(util.p("builds")):
            copies += [os.path.join(root, f) for f in files if f == "src.txt"]
        self.assertTrue(copies)
        for path in copies:                                  # put back as committed
            self.assertEqual(open(path).read(), "as committed\n")
        self.assertEqual(open(os.path.join(self.repo, "ws", "src.txt")).read(), "as committed\n")
        code, reply = self.run_json("b")                     # no pass was stored
        self.assertEqual(reply["status"], "queued")
        self.gate("cancel", reply["jobs"][0]["job"])

    def test_a_step_that_moves_head_to_another_commit_with_the_same_files_fails(self):
        # Reproduced by the independent review: the files matched the commit,
        # so the gate reported success, though the copy's HEAD was elsewhere.
        self.write("ws/src.txt", "as committed\n")
        move = ("git -c user.email=t@example.com -c user.name=test "
                "commit -q --allow-empty -m other-commit-same-files")
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "ws", "dir": "ws", "reads": ["ws"], "b": [move]}]}))
        sha = self.commit_all("a step that moves HEAD")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        step = results[0]["steps"][-1]
        self.assertEqual((code, results[0]["status"], step["status"], step["reason"]),
                         (1, "fail", "fail", "edited-the-commit"))
        self.assertIn("HEAD was moved off the commit", step["tail"])
        self.assertEqual(t.sh(self.repo, "git", "rev-parse", "HEAD").strip(), sha)   # the developer's is untouched
        code, reply = self.run_json("b")                     # no pass was stored; the copy was put back
        self.assertEqual(reply["status"], "queued")
        code, results = self.wait(reply)
        self.assertEqual(results[0]["steps"][-1]["reason"], "edited-the-commit")     # and it is caught again



class SignedReceipts(t.Base):
    """Handoff item 2: a result is authenticated only when it is signed by
    the enrolled key of this machine and checked against pins the verifier
    holds. An unsigned result.json is a local observation."""

    NONCE = "ab" * 32

    def enrol(self):
        code, out = self.gate("enrol")
        self.assertEqual(code, 0, out)
        return json.loads(out)

    def verify(self, pins, job, nonce=None, **changed):
        path = util.p("jobs", job, "result.json")
        receipt = util.read_json(path)
        args = {"receipt": path, "public-key": pins["publicKey"], "key-id": pins["keyId"], "host": pins["host"],
                "broker-digest": pins["brokerDigest"], "nonce": nonce or self.NONCE,
                "request-digest": receipt["provenance"]["payload"]["requestDigest"], "job-id": job}
        args.update(changed)
        flat = [x for name, value in args.items() for x in ("--" + name, value)]
        code, out = self.gate("verify-receipt", *flat)
        return code, json.loads(out)

    def test_a_receipt_names_the_class_a_verdict_its_job_was_admitted_on(self):
        sha = self.make_toy()
        pins = self.enrol()
        self.start_services(broker=False)
        verdict = util.p("verdicts", t.commit.repo_key(self.repo), sha + ".json")
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", "ab" * 32)
        with open(verdict, "rb") as fh:
            admitted = hashlib.sha256(fh.read()).hexdigest()
        job = reply["jobs"][0]["job"]
        time.sleep(0.01)
        self.run_json("build", "--workspace", "ws2", "--nonce", "ba" * 32)   # writes the commit's verdict again
        self.start_services(gate=False)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        signed = results[0]["provenance"]["payload"]["gate"]
        self.assertEqual(signed["classASha256"], admitted, "the receipt names a verdict written after its job was admitted")
        code, answer = self.verify(pins, job, nonce="ab" * 32)
        self.assertEqual((code, answer["ok"]), (0, True), answer)

    def test_a_receipt_names_the_job_that_passed_each_step_it_reused(self):
        # SSOT D10: the gate checks no signature itself. A reused step is
        # named with the job whose receipt passed it, so admission can follow
        # the chain to a signed run of that step.
        self.make_toy()
        pins = self.enrol()
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1", "--nonce", "ab" * 32)
        first = reply["jobs"][0]["job"]
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", "ba" * 32)
        second = reply["jobs"][0]["job"]
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        steps = {s["name"]: s for s in results[0]["provenance"]["payload"]["result"]["steps"]}
        self.assertEqual((steps["b:1"]["status"], steps["b:1"].get("passedIn")), ("cached", first))
        self.assertEqual([s.get("passedIn") for s in steps.values() if s["status"] != "cached"], [None] * (len(steps) - 1))
        code, answer = self.verify(pins, second, nonce="ba" * 32)
        self.assertEqual((code, answer["ok"]), (0, True), answer)

    def test_a_reused_step_names_the_gate_that_passed_it_after_the_gate_changed(self):
        # ACCEPTANCE J: a pass stays reusable when the gate changes (test 4d),
        # and the receipt names, for each reused step, the gate that ran it.
        # Another build of the gate makes the first pass; the gate under test reuses it.
        self.make_toy()
        self.enrol()
        digest = lambda path: hashlib.sha256(pathlib.Path(path).read_bytes()).hexdigest()
        first, other, self.binary = digest(t.GATE_ALT), digest(self.binary), t.GATE_ALT
        self.assertNotEqual(first, other)
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1", "--nonce", "ab" * 32)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.stop_services()
        self.binary = t.GATE
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", "ba" * 32)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        payload = results[0]["provenance"]["payload"]
        steps = {s["name"]: s for s in payload["result"]["steps"]}
        self.assertEqual((steps["b:1"]["status"], steps["b:1"]["passedBy"]), ("cached", first))
        self.assertEqual(payload["broker"]["brokerDigest"], other)
        stored = [util.read_json(os.path.join(d, f)) for d, _, fs in os.walk(util.p("cache")) for f in fs if f.endswith(".json")]
        self.assertEqual({r.get("gate") for r in stored if r.get("status") == "pass"}, {first, other})

    def test_a_receipt_still_verifies_after_another_request_and_a_trim(self):
        # DECISIONS.md G4, on the cross-check with RightKit's
        # shadow consumer: the Class A verdict a receipt names is written once,
        # at a path keyed by its digest, and gate trim keeps it while the
        # receipt is kept.
        sha = self.make_toy()
        pins = self.enrol()
        self.start_services()

        def evidence(job):
            signed = util.read_json(util.p("jobs", job, "result.json"))["provenance"]["payload"]["gate"]
            with open(signed["classA"], "rb") as fh:
                raw = fh.read()
            return signed, raw

        def checks_out(job, nonce):
            code, answer = self.verify(pins, job, nonce=nonce)
            self.assertEqual((code, answer["ok"]), (0, True), answer)
            signed, raw = evidence(job)
            self.assertEqual(hashlib.sha256(raw).hexdigest(), signed["classASha256"])
            self.assertEqual(json.loads(raw)["commit"], sha)
            return signed

        first = "cd" * 32
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", first)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        job1 = reply["jobs"][0]["job"]
        signed = checks_out(job1, first)
        rkey = t.commit.repo_key(self.repo)
        self.assertEqual(os.path.normcase(signed["classA"]),
                         os.path.normcase(util.p("verdicts", rkey, sha, signed["classASha256"] + ".json")))
        # a second request on the same commit writes the commit's verdict again
        second = "ef" * 32
        code, reply = self.run_json("build", "--workspace", "ws2", "--nonce", second)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        job2 = reply["jobs"][0]["job"]
        self.assertNotEqual(evidence(job2)[0]["classASha256"], signed["classASha256"])
        checks_out(job1, first)
        # every verdict is old; the second job's receipt is not kept, the first's is
        old = time.time() - 30 * 86400
        for folder, dirs, files in os.walk(util.p("verdicts")):
            for name in files:
                os.utime(os.path.join(folder, name), (old, old))
        for folder, dirs, files in os.walk(util.p("jobs", job2)):
            for name in dirs + files:
                os.utime(os.path.join(folder, name), (old, old))
        os.utime(util.p("jobs", job2), (old, old))
        code, out = self.gate("trim")
        self.assertEqual(code, 0, out)
        self.assertFalse(os.path.exists(util.p("jobs", job2)))
        self.assertFalse(os.path.exists(util.p("verdicts", rkey, sha + ".json")))
        checks_out(job1, first)

    def lock(self, folder, locked):
        # What the install does: the gate's account cannot write the key folder.
        if os.name == "nt":
            user = os.environ["USERNAME"]
            action = ["/deny", user + ":(OI)(CI)(W,D,DC)"] if locked else ["/remove:d", user]
            subprocess.run(["icacls", folder] + action, check=True, capture_output=True)
        else:
            os.chmod(folder, 0o555 if locked else 0o755)

    def test_a_key_folder_set_at_install_is_used_only_when_the_gate_cannot_write_it(self):
        # DECISIONS.md G6: the key path is set at install time,
        # outside the gate's home, writable only by an administrator.
        if os.name != "nt" and os.geteuid() == 0:
            self.skipTest("an administrator can write any folder; the gate's account must not be one")
        folder = os.path.join(self.tmp, "admin-only")
        os.makedirs(folder)
        self.binary = t._build("gate-keydir", "-ldflags", "-X main.keyDir=" + folder)
        self.make_toy()
        pins = self.enrol()                                   # the administrator enrols into the folder
        self.assertTrue(os.path.isfile(os.path.join(folder, "key.json")))
        self.assertFalse(os.path.exists(util.p("attestation", "key.json")))
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", self.NONCE)
        code, results = self.wait(reply)
        # refused, and the refusal cannot be signed either: nothing ran, nothing is signed
        self.assertEqual((results[0]["status"], results[0]["steps"]), ("fail", []), results)
        self.assertIn("can be written by this account", results[0]["reason"])
        self.assertNotIn("provenance", util.read_json(util.p("jobs", reply["jobs"][0]["job"], "result.json")))
        self.lock(folder, True)
        try:
            self.write("ws1/src.txt", "two\n")
            self.commit_all("after the folder was locked")
            code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", self.NONCE)
            code, results = self.wait(reply)
            self.assertEqual((code, results[0]["status"]), (0, "pass"), results)
            code, answer = self.verify(pins, reply["jobs"][0]["job"])
            self.assertEqual((code, answer["ok"]), (0, True), answer)
            # the key is gone: the machine counts as enrolled, so every job is refused
            self.lock(folder, False)
            os.remove(os.path.join(folder, "key.json"))
            self.lock(folder, True)
            self.write("ws1/src.txt", "three\n")
            self.commit_all("after the key was lost")
            code, reply = self.run_json("build", "--workspace", "ws1")
            code, results = self.wait(reply)
            self.assertEqual((results[0]["status"], results[0]["steps"]), ("fail", []), results)
            self.assertIn("key", results[0]["reason"])
        finally:
            self.lock(folder, False)     # before tearDown removes the folder

    def test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies(self):
        sha = self.make_toy()
        pins = self.enrol()
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", self.NONCE)
        self.assertEqual(reply["status"], "queued", reply)
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        job = reply["jobs"][0]["job"]
        code, answer = self.verify(pins, job)
        self.assertEqual((code, answer["ok"]), (0, True), answer)
        signed = answer["payload"]
        self.assertEqual((signed["gate"]["commit"], signed["workspace"], signed["nonce"], signed["result"]["status"]),
                         (sha, "ws1", self.NONCE, "SUCCEEDED"))   # the contract's own word
        self.assertEqual((signed["result"]["outcome"], results[0]["id"]), ("pass", job))
        self.assertEqual(len(signed["gate"]["tree"]), 40)
        # the copy the steps ran in was left as the commit, and the Class A verdict it was admitted on
        self.assertTrue(signed["gate"]["snapshotUnchanged"])
        with open(signed["gate"]["classA"], "rb") as fh:
            self.assertEqual(hashlib.sha256(fh.read()).hexdigest(), signed["gate"]["classASha256"])
        self.assertTrue(signed["policy"]["digest"] and signed["policy"]["toolchain"])
        # the claim holds no path and no command
        claim = json.dumps(results[0]["publication"]["payload"])
        self.assertNotIn(self.tmp, claim)
        # a replay: the same receipt offered for another nonce
        code, answer = self.verify(pins, job, nonce="cd" * 32)
        self.assertEqual((code, answer["code"]), (1, "nonce"))
        # another machine's pin, and another build of the gate
        self.assertEqual(self.verify(pins, job, host="elsewhere")[1]["code"], "host")
        self.assertEqual(self.verify(pins, job, **{"broker-digest": "00" * 32})[1]["code"], "runtime")
        # a result edited after it was signed
        path = util.p("jobs", job, "result.json")
        edited = util.read_json(path)
        edited["provenance"]["payload"]["gate"]["commit"] = "0" * 40
        util.write_json(path, edited)
        self.assertEqual(self.verify(pins, job)[1]["code"], "signature")

    def test_a_step_that_edits_the_commit_is_signed_as_having_changed_it(self):
        self.write("ws/src.txt", "as committed\n")
        edit = '%s -c "open(\'src.txt\', \'a\').write(\'changed by the build\')"' % t.PY
        self.write("gate.json", json.dumps({"checks": [{"id": "ok", "cmd": "%s -c pass" % t.PY}],
                                            "workspaces": [{"id": "ws", "dir": "ws", "reads": ["ws"], "b": [edit]}]}))
        self.commit_all("a step that edits a tracked file")
        pins = self.enrol()
        self.start_services()
        code, reply = self.run_json("b", "--nonce", self.NONCE)
        code, results = self.wait(reply)
        signed = results[0]["provenance"]["payload"]
        self.assertEqual((signed["result"]["status"], signed["result"]["outcome"], signed["gate"]["snapshotUnchanged"]),
                         ("FAILED", "code-failure", False))
        self.assertEqual(self.verify(pins, reply["jobs"][0]["job"])[0], 0)       # signed, and says so

    def test_the_same_request_again_still_gets_its_own_receipt(self):
        self.make_toy()
        pins = self.enrol()
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", self.NONCE)
        self.wait(reply)
        before = self.labels()
        other = "ef" * 32
        code, again = self.run_json("build", "--workspace", "ws1", "--nonce", other)
        self.assertEqual(again["status"], "queued", again)      # not "pass" with nothing to show for it
        code, results = self.wait(again)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        self.assertEqual(self.labels(), before)                 # and nothing ran a second time
        job = again["jobs"][0]["job"]
        self.assertEqual(self.verify(pins, job, nonce=other)[1]["ok"], True)
        self.assertEqual(self.verify(pins, job)[1]["code"], "nonce")

    def test_without_enrolment_a_result_is_unsigned_and_a_receipt_cannot_be_had(self):
        self.make_toy()
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        self.assertNotIn("provenance", results[0])
        code, reply = self.run_json("build", "--workspace", "ws2", "--nonce", self.NONCE)
        code, results = self.wait(reply)
        self.assertEqual(results[0]["status"], "refused")
        self.assertIn("no-receipt-key", results[0]["reason"])
        self.assertNotIn("provenance", results[0])

    def test_an_enrolled_machine_that_lost_its_key_refuses_every_job(self):
        self.make_toy()
        self.enrol()
        os.remove(util.p("attestation", "key.json"))
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1")   # no nonce: it is still not run unsigned
        code, results = self.wait(reply)
        self.assertNotEqual(code, 0)
        self.assertNotEqual(results[0]["status"], "pass")
        self.assertIn("key", results[0]["reason"])
        self.assertEqual(self.labels(), [])
        code, out = self.gate("enrol")
        self.assertNotEqual(code, 0, out)                             # and enrolling again makes no new key
        self.assertFalse(os.path.exists(util.p("attestation", "key.json")))



class OneAnswer(t.Base):
    """RR-4 and RR-6: the caller gets one final answer, is told what is wrong
    with a refused list, and is never told to ask twice."""

    def ci(self, *extra):
        proc = subprocess.run([self.binary, "ci", self.repo] + list(extra), env=self.env, cwd=self.repo,
                              capture_output=True, text=True)
        return proc.returncode, proc.stdout, proc.stderr

    def test_gate_ci_json_is_one_answer_given_when_every_job_has_ended(self):
        self.make_toy()
        code, out, err = self.ci("--to", "build", "--workspace", "ws1", "--json")
        answer = json.loads(out)                      # one document, nothing before or after it
        self.assertEqual((code, answer["final"]), (0, "pass"), out + err)
        self.assertEqual([r["status"] for r in answer["results"]], ["pass"])
        self.assertEqual(answer["results"][0]["job"], answer["jobs"][0]["job"])
        # a step that fails: the final answer says so, and the exit code agrees
        self.write("ws1/src.txt", "FAILB\n")
        self.commit_all("fails")
        code, out, err = self.ci("--to", "build", "--workspace", "ws1", "--json")
        answer = json.loads(out)
        self.assertEqual((code, answer["final"], answer["results"][0]["status"]), (1, "fail", "fail"), out + err)

    def test_plain_gate_ci_says_what_is_wrong_with_a_refused_list(self):
        self.make_toy()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0]["b"] = ["cargo clippy --workspace"]      # not the release profile
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("another profile")
        code, out, err = self.ci("--to", "b")
        self.assertEqual(code, 2, out + err)
        self.assertIn("the step list has problems", out)
        self.assertIn("release", out.split("the step list has problems", 1)[1])
        code, out, err = self.ci("--to", "b", "--json")
        answer = json.loads(out)
        self.assertEqual((code, answer["final"], bool(answer["problems"])), (2, "refused", True))

    def test_a_request_that_outlasts_its_asker_is_observed_not_asked_again(self):
        self.make_toy()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["checks"].append({"id": "slow", "cmd": '%s -c "import time; time.sleep(4)"' % t.PY})
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("a slow check")
        self.start_services()
        code, out = self.gate("run", self.repo, "--to", "check", "--timeout", "1")
        self.assertEqual(code, 4, out)
        self.assertNotIn("again for the result", out)
        request = out.split("this request is ", 1)[1].split(",", 1)[0].strip()
        code, out = self.gate("status", request, "--json")
        self.assertEqual(json.loads(out)["status"], "checking", out)
        # asking again meanwhile waits for the first answer and starts nothing a second time
        code, again = self.run_json("check")
        self.assertEqual((again["status"], again["class_a"]["counts"]["ran"]), ("pass", 0), again)
        answer = self.wait_for(lambda: (lambda r: r if r.get("status") == "pass" else None)(
            json.loads(self.gate("status", request, "--json")[1])))
        self.assertEqual(answer["class_a"]["status"], "pass")



class WhatSetupLeftIsChecked(t.Base):
    """RR-5: a matching key is not proof that the files are there. What a
    setup step declared it leaves is looked at before anything is reused,
    also when the whole request would be reused."""

    setups = t.SetupSteps.setups

    def make(self):
        t.SetupSteps.make(self)
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["setup"][0]["outputs"] = ["deps-installed.txt"]
        cfg["workspaces"][0]["setup"][0]["outputs"] = ["ws-installed.txt"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        return self.commit_all("setup steps say what they leave")

    def passed_once(self):
        self.make()
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        code, again = self.run_json("b")
        self.assertEqual((again["status"], again["jobs"]), ("pass", []))     # all of it reused
        self.assertEqual(self.setups(), ["deps", "ws"])
        return os.path.join(util.p("builds", t.commit.repo_key(self.repo)))

    def test_a_removed_setup_output_stops_the_whole_request_being_reused(self):
        builds = self.passed_once()
        os.remove(os.path.join(builds, "ws", "ws1", "src", "ws1", "ws-installed.txt"))
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued", reply)                   # not "pass" on the strength of a key
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"))
        self.assertEqual(self.setups(), ["deps", "ws", "ws"])                # the setup step ran again
        self.assertEqual([s["status"] for s in results[0]["steps"] if s["name"].startswith("setup")], ["pass"])

    def test_a_per_file_check_runs_on_every_file_again_when_its_setup_runs_again(self):
        self.make()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["checks"].append({"id": "each", "reads": ["ws1"], "files": ["*.txt"], "cmd": "%s tools/check.py each" % t.PY})
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a per-file check")
        self.start_services(broker=False)
        self.assertEqual(self.run_json("check")[1]["status"], "pass")
        os.remove(os.path.join(util.p("builds", t.commit.repo_key(self.repo)), "check-src", "deps-installed.txt"))
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass", reply)
        self.assertEqual(self.setups(), ["deps", "deps"])
        self.assertEqual([l["name"] for l in self.ledger_lines("check")].count("each"), 2,
                         "the per-file check passed without running on what the new setup left")

    def test_a_setup_output_with_other_content_is_not_what_was_left(self):
        builds = self.passed_once()
        path = os.path.join(builds, "ws", "ws1", "src", "ws1", "ws-installed.txt")
        stamp = os.stat(path)
        with open(path, "w") as fh:
            fh.write("v2\n")                                                # the same size
        os.utime(path, ns=(stamp.st_atime_ns, stamp.st_mtime_ns))            # and the same time
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued", reply)
        code, results = self.wait(reply)
        self.assertEqual(self.setups(), ["deps", "ws", "ws"])

    def test_a_removed_output_of_the_checks_setup_runs_the_checks_again(self):
        builds = self.passed_once()
        os.remove(os.path.join(builds, "check-src", "deps-installed.txt"))
        code, reply = self.run_json("check")
        self.assertEqual(reply["class_a"]["status"], "pass", reply)
        self.assertEqual(reply["class_a"]["counts"]["cached"], 0, reply["class_a"])
        self.assertEqual(self.setups(), ["deps", "ws", "deps"])



ASK_PY = """import json, subprocess, sys, time
# asks the gate, from inside a step, whether this step may do an operation
gate, op, out = sys.argv[1], sys.argv[2], sys.argv[3]
time.sleep(float(sys.argv[4]) if len(sys.argv) > 4 else 0)
answer = subprocess.run([gate, "authorize", "--operation", op], capture_output=True, text=True)
with open(out, "a") as fh:
    fh.write(json.dumps({"op": op, "code": answer.returncode, "answer": json.loads(answer.stdout)}) + "\\n")
"""

# The sealed signing program: it asks for itself, then starts the
# repository's own code, as a packager starts a bundler, and that asks too.
SIGNER_PY = ASK_PY + """subprocess.run([sys.executable, "../tools/ask.py", gate, op, out])
"""


class CallerBoundAuthority(t.Base):
    """RR-3: the gate allows an operation only to a process inside the
    process tree of the step it started, for that step's job, stage and
    operation, while the step runs. Only the sealed signing program signs."""

    def make(self, sealed_digest=None, python_digest=None):
        self.write("tools/check.py", t.CHECK_PY)
        self.write("tools/ask.py", ASK_PY)
        self.write("ws1/src.txt", "one\n")
        self.answers = os.path.join(self.tmp, "answers.jsonl")
        self.signer = os.path.join(self.tmp, "sealed", "sign.py")     # outside the repository
        os.makedirs(os.path.dirname(self.signer), exist_ok=True)
        with open(self.signer, "w") as fh:
            fh.write(SIGNER_PY)
        digest = sealed_digest or hashlib.sha256(open(self.signer, "rb").read()).hexdigest()
        ask = '%s ../tools/ask.py "%s" %%s "%s"' % (t.PY, self.binary, self.answers)
        cfg = {"checks": [{"id": "ok", "cmd": "%s tools/check.py ok ws1/src.txt" % t.PY}],
               "workspaces": [{"id": "ws1", "dir": "ws1", "reads": ["ws1", "tools"],
                               "b": [ask % "compile"],
                               "build": [ask % "sign"],
                               "package": [{"cmd": '%s "%s" "%s" sign "%s"' % (t.PY, self.signer, self.binary, self.answers),
                                            "signs": [{"program": sys.executable, "sha256": python_digest or self.sha(sys.executable)},
                                                      {"program": self.signer, "sha256": digest}]}]}]}
        self.write("gate.json", json.dumps(cfg, indent=1))
        return self.commit_all("asks")

    @staticmethod
    def sha(path):
        with open(path, "rb") as fh:
            return hashlib.sha256(fh.read()).hexdigest()

    def answered(self):
        with open(self.answers) as fh:
            return [json.loads(line) for line in fh]

    def test_each_step_may_do_its_own_operation_and_no_other(self):
        sha = self.make()
        self.start_services()
        code, reply = self.run_json("package", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"), results)
        compile_, sign_in_build, sign_in_package, sign_by_its_child = self.answered()
        self.assertEqual(compile_["code"], 0, compile_)
        self.assertEqual((compile_["answer"]["stage"], compile_["answer"]["workspace"], compile_["answer"]["commit"],
                          compile_["answer"]["job"]), ("b", "ws1", sha, reply["jobs"][0]["job"]))
        # code run by a build step, as a build script would be, is refused signing
        self.assertEqual(sign_in_build["code"], 1, sign_in_build)
        self.assertIn("not allowed to sign", sign_in_build["answer"]["reason"])
        # the sealed signing program, run by the step that names it, may sign
        self.assertEqual((sign_in_package["code"], sign_in_package["answer"]["stage"]), (0, "package"), sign_in_package)
        # and the repository's code it starts, inside the same authorised step, may not
        self.assertEqual(sign_by_its_child["code"], 1, sign_by_its_child)
        self.assertIn("only the sealed signing program", sign_by_its_child["answer"]["reason"])

    def test_a_signing_step_is_plain_words_naming_the_sealed_program(self):
        self.make()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        package = cfg["workspaces"][0]["package"][0]
        signer = package["cmd"]
        self.start_services(broker=False)
        for cmd in (signer + " && " + t.PY + " ../tools/ask.py x sign y",       # a shell would run a second program
                    t.PY + " ../tools/ask.py " + signer[len(t.PY):]):           # not the sealed program that is run
            package["cmd"] = cmd
            self.write("gate.json", json.dumps(cfg, indent=1))
            self.commit_all("a signing step that is not plain")
            code, reply = self.run_json("package", "--workspace", "ws1")
            self.assertEqual(reply["status"], "bad-config", (cmd, reply))
            self.assertIn("run without a shell", " ".join(reply["problems"]))

    def test_a_lease_copied_out_of_a_running_step_is_refused(self):
        self.make()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0]["b"] = ['%s -c "import time; time.sleep(4)"' % t.PY]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a step that runs a while")
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1")
        lease = self.wait_for(lambda: [n for n in os.listdir(util.p("leases")) if "." not in n]
                              if os.path.isdir(util.p("leases")) else None)[0]
        self.wait_for(lambda: (util.read_json(util.p("leases", lease)) or {}).get("root"))
        env = dict(self.env, GATE_LEASE=lease)
        for op in ("compile", "sign"):
            proc = subprocess.run([self.binary, "authorize", "--operation", op], env=env, capture_output=True, text=True)
            self.assertEqual(proc.returncode, 1, proc.stdout)
            self.assertIn("process tree", json.loads(proc.stdout)["reason"])
        # the stand-in refuses a compile with the same stolen lease
        standin = os.path.join(self.tmp, "gate-rustc" + (".exe" if os.name == "nt" else ""))
        shutil.copy(self.binary, standin)                                     # the gate, under the stand-in's name
        proc = subprocess.run([standin, sys.executable, "--crate-name", "x", "x.rs"], env=env, capture_output=True, text=True)
        self.assertNotEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("only allowed inside the gate", proc.stderr)
        code, results = self.wait(reply)
        self.assertEqual(results[0]["status"], "pass")
        proc = subprocess.run([self.binary, "authorize", "--operation", "compile"], env=env, capture_output=True, text=True)
        self.assertIn("no live lease", json.loads(proc.stdout)["reason"])     # and once the step has ended

    def test_a_signing_program_that_is_not_the_sealed_one_does_not_run(self):
        self.make(sealed_digest="0" * 64)
        self.start_services()
        code, reply = self.run_json("package", "--workspace", "ws1")
        code, results = self.wait(reply)
        package = [s for s in results[0]["steps"] if s["name"] == "package:1"][0]
        self.assertEqual((results[0]["status"], package["status"], package["reason"]),
                         ("fail", "fail", "not-the-sealed-signer"))
        self.assertEqual([a["op"] for a in self.answered()], ["compile", "sign"])   # the signer never ran

    def test_an_interpreter_that_is_not_pinned_is_refused(self):
        # A script's interpreter is the process the gate starts and lets sign,
        # so 'signs' must pin it too, not leave it to whatever is first on PATH.
        self.make()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0]["package"][0]["signs"] = cfg["workspaces"][0]["package"][0]["signs"][1]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("the sealed script pinned, its interpreter not")
        self.start_services(broker=False)
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual(reply["status"], "bad-config", reply)
        self.assertIn("the programs 'signs' pins as its first words", " ".join(reply["problems"]))

    def test_an_interpreter_that_is_not_the_pinned_one_does_not_run(self):
        self.make(python_digest="0" * 64)
        self.start_services()
        code, reply = self.run_json("package", "--workspace", "ws1")
        code, results = self.wait(reply)
        package = [s for s in results[0]["steps"] if s["name"] == "package:1"][0]
        self.assertEqual((results[0]["status"], package["status"], package["reason"]),
                         ("fail", "fail", "not-the-sealed-signer"))
        self.assertIn(sys.executable, package["tail"])
        self.assertEqual([a["op"] for a in self.answered()], ["compile", "sign"])   # the signer never ran

    def test_signs_is_only_for_a_package_step_with_an_absolute_program(self):
        self.make()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0]["build"] = [dict(cfg["workspaces"][0]["package"][0])]
        cfg["workspaces"][0]["package"][0]["signs"][1]["program"] = "sealed/sign.py"
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("signs in the wrong places")
        self.start_services()
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual(reply["status"], "bad-config", reply)
        refused = {p.split(":")[0] for p in reply["problems"] if "'signs'" in p}
        self.assertEqual(refused, {"workspaces[0].build[0]", "workspaces[0].package[0]"}, reply["problems"])


# RightKit's consumers, run on a real receipt: its own signature layer
# (receipt-signature.mjs, kept by the R2.2 file map), then the facts its
# consumers compare. Given the receipt, the pins, what was asked, and the
# commit's tree.
CONSUMER_MJS = """
import { readFileSync } from "node:fs";
import { createHash } from "node:crypto";
import { pathToFileURL } from "node:url";
const [lib, receiptFile, pinsJson, askedJson] = process.argv.slice(2);
const { verifyProvenanceSignature, verifyPublicationClaim, canonicalJson } = await import(pathToFileURL(lib).href);
const receipt = JSON.parse(readFileSync(receiptFile, "utf8"));
const pins = JSON.parse(pinsJson), asked = JSON.parse(askedJson);
const out = {};
const attempt = (name, f) => { try { out[name] = f(); } catch (e) { out[name] = { refused: e.code ?? e.message }; } };
attempt("provenance", () => verifyProvenanceSignature(receipt, pins, asked.jobId));
attempt("claim", () => verifyPublicationClaim({ id: receipt.id, publication: receipt.publication }, pins, asked.jobId));
const sha = (b) => createHash("sha256").update(b).digest("hex");
const p = out.provenance, c = out.claim;
if (p && !p.refused && c && !c.refused) out.facts = {
  succeeded: p.result.status === "SUCCEEDED" && p.result.exitCode === 0 && c.result.status === "SUCCEEDED" && c.result.exitCode === 0,
  commitAndTree: p.gate.commit === asked.commit && p.gate.tree === asked.tree && c.gate.commit === asked.commit && c.gate.tree === asked.tree,
  snapshotUnchanged: p.gate.snapshotUnchanged === true && typeof p.gate.snapshot === "string" && p.gate.snapshot !== "",
  classA: sha(readFileSync(p.gate.classA)) === p.gate.classASha256 && JSON.parse(readFileSync(p.gate.classA, "utf8")).commit === asked.commit,
  nonce: p.nonce === asked.nonce && c.nonce === asked.nonce,
  request: p.requestDigest === sha(canonicalJson({ repoKey: p.repoKey, commit: asked.commit, workspace: asked.workspace, to: asked.to, nonce: asked.nonce })),
  claimTiedToPayload: c.payloadSha256 === sha(canonicalJson(p)),
};
// the same receipt with its ending changed after signing, and offered for another job
const forged = structuredClone(receipt); forged.publication.payload.result.status = "FAILED";
attempt("forgedClaim", () => verifyPublicationClaim({ id: forged.id, publication: forged.publication }, pins, asked.jobId));
attempt("otherJob", () => verifyProvenanceSignature(receipt, pins, "another-job"));
console.log(JSON.stringify(out));
"""


class AcceptedByRightKit(t.Base):
    """Item 3 of 7 December: a real Go receipt and publication claim are
    accepted by RightKit's verifier, with exact commit and tree, snapshot
    integrity, Class A evidence, request identity and nonce. Needs RightKit's
    packages/release folder (RIGHTKIT_RELEASE) and node; CI provides both."""

    NONCE, enrol = SignedReceipts.NONCE, SignedReceipts.enrol

    def test_a_real_receipt_is_accepted_by_rightkits_verifier(self):
        lib = os.path.join(os.environ.get("RIGHTKIT_RELEASE", ""), "receipt-signature.mjs")
        if not os.path.isfile(lib) or not shutil.which("node"):
            if os.environ.get("RIGHTKIT_REQUIRED"):
                self.fail("RightKit's receipt-signature.mjs or node is missing where CI promised both: %s" % lib)
            self.skipTest("RightKit's receipt-signature.mjs or node is not here")
        sha = self.make_toy()
        pins = self.enrol()
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1", "--nonce", self.NONCE)
        code, results = self.wait(reply)
        self.assertEqual(results[0]["status"], "pass", results)
        job = reply["jobs"][0]["job"]
        tree = subprocess.run(["git", "-C", self.repo, "rev-parse", sha + "^{tree}"], capture_output=True, text=True).stdout.strip()
        asked = {"jobId": job, "commit": sha, "tree": tree, "nonce": self.NONCE, "workspace": "ws1", "to": "build"}
        script = os.path.join(self.tmp, "consumer.mjs")
        with open(script, "w") as fh:
            fh.write(CONSUMER_MJS)
        proc = subprocess.run(["node", script, lib, util.p("jobs", job, "result.json"), json.dumps(pins), json.dumps(asked)],
                              capture_output=True, text=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        out = json.loads(proc.stdout)
        self.assertNotIn("refused", out["provenance"], out)
        self.assertNotIn("refused", out["claim"], out)
        self.assertEqual(out["facts"], dict.fromkeys(out["facts"], True), out["facts"])
        self.assertEqual(len(out["facts"]), 7)
        self.assertEqual((out["forgedClaim"], out["otherJob"]), ({"refused": "signature"}, {"refused": "job"}))


# A native build tool, as cmake or xcodebuild would be: it notes when it ran,
# works a while, and may start another native tool by name, as cmake starts
# a compiler.
TOOL_PY = """import os, subprocess, sys, time
log = os.environ["TOOLLOG"]
if sys.argv[1:] == ["--version"]:
    print("fake tool 1.0"); sys.exit(0)
name = os.path.splitext(os.path.basename(sys.argv[0]))[0]
with open(log, "a") as fh: fh.write("start %r %s %d\\n" % (time.time(), name, os.getpid()))
time.sleep(60 if "long" in sys.argv else 1.5)
if "nested" in sys.argv:
    code = subprocess.run(["clang", "-c", "x.c"]).returncode
    if code: sys.exit(code)
with open(log, "a") as fh: fh.write("end %r %s %d\\n" % (time.time(), name, os.getpid()))
"""


class NativeBuildTools(t.Base):
    """RR-7 (a) and (b): xcodebuild, gradle, cmake, Clang and MSVC run only
    inside a gate step that may compile, and while they run they hold a token
    of the machine's one allowance."""

    def setUp(self):
        super().setUp()
        self.real = os.path.join(self.tmp, "realbin")             # where the real tools are
        os.makedirs(self.real)
        for name in ("cmake", "clang", "swift", "cargo"):
            if os.name == "nt":
                tool = os.path.join(self.real, name + ".py")
                with open(tool, "w") as fh:
                    fh.write(TOOL_PY)
                with open(os.path.join(self.real, name + ".bat"), "w") as fh:
                    fh.write('@"%s" "%s" %%*\r\n' % (sys.executable, tool))
            else:
                path = os.path.join(self.real, name)
                with open(path, "w") as fh:
                    fh.write("#!%s\n" % sys.executable + TOOL_PY)
                os.chmod(path, 0o755)
        self.log = os.path.join(self.tmp, "tool.log")
        open(self.log, "w").close()
        self.env.update(PATH=self.real + os.pathsep + self.env.get("PATH", os.environ["PATH"]), TOOLLOG=self.log)
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        self.cmake = os.path.join(util.p("bin", "native"), "cmake" + (".exe" if os.name == "nt" else ""))

    def runs(self):
        with open(self.log) as fh:
            return [line.split() for line in fh]

    def make(self, steps):
        self.write("ws1/src.txt", "one\n")
        self.write("wb/src.txt", "two\n")
        self.write("gate.json", json.dumps({"env": ["TOOLLOG"],
            "checks": [{"id": "ok", "cmd": "%s -c pass" % t.PY}],
            "workspaces": [dict({"id": ws, "dir": ws, "reads": [ws], "b": ["%s -c pass" % t.PY]}, **steps(ws))
                           for ws in ("ws1", "wb")]}, indent=1))
        return self.commit_all("native tools")

    def test_a_native_tool_is_refused_outside_a_step_that_may_compile(self):
        # straight from a shell, with the stand-ins first on the PATH
        env = dict(self.env, PATH=os.path.dirname(self.cmake) + os.pathsep + self.env["PATH"])
        proc = subprocess.run(["cmake", "--build", "."], env=env, cwd=self.tmp, capture_output=True, text=True,
                              shell=(os.name == "nt"))
        self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
        self.assertIn("only allowed inside a gate step", proc.stderr)
        self.assertEqual(self.runs(), [])
        # a question about the tool is not a build
        proc = subprocess.run([self.cmake, "--version"], env=self.env, capture_output=True, text=True)
        self.assertEqual((proc.returncode, proc.stdout.strip()), (0, "fake tool 1.0"), proc.stderr)
        # in a Class A check, and in a test step, it is refused; in a build step it runs
        self.make(lambda ws: {"b": ["cmake --build ."], "tests": ["cmake --build ."]} if ws == "ws1" else {})
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["checks"].append({"id": "native", "cmd": "cmake --build ."})
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a check that builds")
        self.start_services()
        code, reply = self.run_json("check")
        native = [c for c in reply["class_a"]["checks"] if c["id"] == "native"][0]
        self.assertEqual((reply["status"], native["status"]), ("class-a-failed", "fail"), reply)
        self.assertIn("cmake is only allowed inside a gate step", native["tail"])
        self.assertEqual(self.runs(), [], "a Class A check ran a native build")
        cfg["checks"].pop()
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("no check builds")
        code, reply = self.run_json("b", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertTrue(results, reply)
        self.assertEqual([(s["name"], s["status"]) for s in results[0]["steps"]], [("b:1", "pass"), ("test:1", "fail")], results)
        self.assertEqual(len([r for r in self.runs() if r[0] == "start"]), 1, self.runs())   # the build step's, not the tests'
        with open(util.p("logs", "refused.log")) as fh:
            self.assertIn("tool=cmake", fh.read())

    def test_the_stand_ins_of_two_homes_do_not_start_each_other(self):
        # INSTALL step 7 with `gate ci` puts a second home's stand-ins on the
        # PATH. Each took the other for the real tool, without end.
        other = os.path.join(self.tmp, "other-home")
        code = subprocess.run([t.GATE, "standin", "install"], env=dict(self.env, GATE_HOME=other),
                              capture_output=True, text=True)
        self.assertEqual(code.returncode, 0, code.stderr)
        env = dict(self.env, PATH=os.pathsep.join([os.path.join(other, "bin", "native"), util.p("bin", "native"),
                                                   self.real, os.environ["PATH"]]))
        apart = {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if os.name == "nt" else {"start_new_session": True}
        proc = subprocess.Popen([self.cmake, "--version"], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, **apart)
        try:
            out, err = proc.communicate(timeout=60)
        except subprocess.TimeoutExpired:
            if os.name == "nt":
                subprocess.run(["taskkill", "/T", "/F", "/PID", str(proc.pid)], capture_output=True)
            else:
                os.killpg(proc.pid, 9)
            proc.communicate()
            self.fail("the stand-ins of the two homes were still starting each other after a minute")
        self.assertEqual((proc.returncode, out.strip()), (0, "fake tool 1.0"), err)

    def test_swiftpm_is_a_native_build_tool_too(self):
        # rightkit#2146: swift build compiles, and swiftc under it is started
        # by full path, so swift itself is the door
        env = dict(self.env, PATH=os.path.dirname(self.cmake) + os.pathsep + self.env["PATH"])
        proc = subprocess.run(["swift", "build"], env=env, cwd=self.tmp, capture_output=True, text=True,
                              shell=(os.name == "nt"))
        self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
        self.assertIn("only allowed inside a gate step", proc.stderr)
        self.assertEqual(self.runs(), [])
        self.make(lambda ws: {"b": ["swift build"]} if ws == "ws1" else {})
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"), results)
        self.assertEqual([r[2] for r in self.runs() if r[0] == "start"], ["swift"])

    def test_a_native_tool_runs_on_a_budget_of_one(self):
        # one core in the budget: the pool still has the one token a native tool needs
        self.make(lambda ws: {"b": ["cmake --build ."], "timeout_s": 20})
        self.env.update(GATE_CORE_SHARE=str(1.01 / os.cpu_count()))
        self.start_services()
        code, reply = self.run_json("b", "--workspace", "ws1")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"), results)

    def test_native_tools_of_two_jobs_share_the_one_allowance(self):
        # a budget of two: one token in the pool, so the two tools cannot overlap;
        # the compiler that one starts takes no second token, or it would wait for ever
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        self.make(lambda ws: {"b": ["cmake --build . %s" % ("nested" if ws == "ws1" else "")]})
        self.env.update(GATE_CORE_SHARE=str(2.01 / os.cpu_count()))
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(len(reply["jobs"]), 2)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        spans = [(r["started"], r["ended"]) for r in results]
        self.assertTrue(spans[0][0] < spans[1][1] and spans[1][0] < spans[0][1], "the two jobs did not run at the same time")
        runs = self.runs()
        self.assertEqual(sorted(r[2] for r in runs if r[0] == "start"), ["clang", "cmake", "cmake"], runs)
        began = {r[3]: float(r[1]) for r in runs if r[0] == "start" and r[2] == "cmake"}
        ended = {r[3]: float(r[1]) for r in runs if r[0] == "end" and r[2] == "cmake"}
        first, second = sorted((began[pid], ended[pid]) for pid in began)
        # the outermost tools never ran at once
        self.assertLessEqual(first[1], second[0], "two native builds ran at once on one token: %r" % [first, second])


    def test_cargo_holds_a_token_for_its_own_compile(self):
        # 9 December 2026: each cargo ran one compile outside the pool, so two
        # jobs ran the pool's tokens plus two. A budget of two: one token in
        # the pool, and two cargos may not both compile at once.
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        self.make(lambda ws: {"b": ["cargo build --release"]})
        self.env.update(GATE_CORE_SHARE=str(2.01 / os.cpu_count()))
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(len(reply["jobs"]), 2)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        runs = self.runs()
        began = {r[3]: float(r[1]) for r in runs if r[0] == "start" and r[2] == "cargo"}
        ended = {r[3]: float(r[1]) for r in runs if r[0] == "end" and r[2] == "cargo"}
        first, second = sorted((began[pid], ended[pid]) for pid in began)
        self.assertLessEqual(first[1], second[0], "two cargos compiled at once on one token: %r" % [first, second])

    def test_a_cancelled_native_tool_gives_its_token_back(self):
        # 9 December 2026: a native tool killed with its cancelled step never
        # gave back its token, and a job still running waited on the pool for
        # ever. A budget of two has one token in the pool.
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        self.make(lambda ws: {"b": ["cmake --build . long"] if ws == "ws1" else
                              ["%s -c \"import time; time.sleep(4)\"" % t.PY, "cmake --build ."], "timeout_s": 40})
        self.env.update(GATE_CORE_SHARE=str(2.01 / os.cpu_count()))
        self.start_services()
        code, reply = self.run_json("b")
        jobs = {j["workspace"]: j["job"] for j in reply["jobs"]}
        self.wait_for(lambda: any(r[0] == "start" for r in self.runs()))
        code, out = self.gate("cancel", jobs["ws1"])
        started = time.time()
        code, out = self.gate("wait", jobs["wb"], "--timeout", "60")
        result = util.read_json(util.p("jobs", jobs["wb"], "result.json"))
        self.assertEqual(result["status"], "pass", result)
        self.assertLess(time.time() - started, 20, "the other job's tool waited on a token the cancelled one kept")

    def test_three_cancelled_native_tools_leave_the_pool_whole(self):
        # ACCEPTANCE D.1: after N cancellations the pool is still whole. Each
        # cancelled job held the pool's one token when it was cancelled, while
        # another job ran on and needed that token after the third.
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        self.make(lambda ws: {"b": ["cmake --build . long"] if ws == "ws1" else
                              ["%s -c \"import time; time.sleep(15)\"" % t.PY, "cmake --build ."], "timeout_s": 60})
        self.env.update(GATE_CORE_SHARE=str(2.01 / os.cpu_count()))
        self.start_services()
        started = time.time()
        code, reply = self.run_json("b", "--workspace", "wb")
        other = reply["jobs"][0]["job"]
        for n in range(1, 4):
            code, reply = self.run_json("b", "--workspace", "ws1")
            self.assertEqual(len(reply["jobs"]), 1, reply)
            job = reply["jobs"][0]["job"]
            self.wait_for(lambda: sum(r[0] == "start" for r in self.runs()) == n)
            self.gate("cancel", job)
            self.gate("wait", job, "--timeout", "30")
            self.assertEqual(util.read_json(util.p("jobs", job, "result.json"))["status"], "cancelled")
        self.assertFalse(os.path.exists(util.p("jobs", other, "result.json")), "the other job ended before the third cancellation")
        code, out = self.gate("wait", other, "--timeout", "60")
        result = util.read_json(util.p("jobs", other, "result.json"))
        self.assertEqual(result["status"], "pass", result)
        self.assertLess(time.time() - started, 40, "the other job's tool waited on a token a cancelled one kept")

class TheCopyIsTheCommit(t.Base):
    """The files the checks and builds see are the commit's."""

    def test_a_setup_step_that_changes_a_committed_file_fails_class_a(self):
        self.write("data.txt", "INVALID\n")
        self.write("gate.json", json.dumps({
            "setup": [{"cmd": "%s -c \"open('data.txt', 'w').write('VALID')\"" % t.PY, "reads": ["data.txt"]}],
            "checks": [{"id": "no-invalid", "reads": ["data.txt"],
                        "cmd": "%s -c \"import sys; sys.exit('INVALID' in open('data.txt').read())\"" % t.PY}]}, indent=1))
        self.commit_all("setup rewrites data.txt")
        self.start_services()
        code, reply = self.run_json("check")
        self.assertNotEqual((code, reply["status"]), (0, "pass"), reply)
        self.assertIn("a setup step changed the commit's files", json.dumps(reply))
        self.assertIn("data.txt", json.dumps(reply))


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class ReuseHoldsTheCommitsOwnBuild(t.Base):
    """A step is reused only when the target holds that commit's build of it,
    whichever commit was built there since."""

    make_workspace = t.RealCargo.make_workspace

    def setUp(self):
        super().setUp()
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)

    def configure(self, ws):
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0].update(ws)
        self.write("gate.json", json.dumps(cfg, indent=1))

    def run_to(self, to, sha):
        code, reply = self.run_json(to, "--commit", sha)
        if reply["status"] == "queued":
            code, results = self.wait(reply)
            return results[0]
        return reply

    def test_a_package_of_one_commit_holds_that_commits_binary(self):
        self.make_workspace()
        app = "os.path.join(d, 'release', 'app' + ('.exe' if os.name == 'nt' else ''))"
        self.configure({"build": [{"cmd": "cargo build --workspace --locked --release", "outputs": ["release/app" + t.EXE]}],
                        "package": [{"cmd": "%s -c \"import os, subprocess; d = os.environ['GATE_TARGET_DIR']; "
                                     "open(os.path.join(d, 'said.txt'), 'w').write(subprocess.run([%s], capture_output=True, "
                                     "text=True).stdout)\"" % (t.PY, app), "outputs": ["said.txt"]}]})
        first = self.commit_all("prints 2")
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n")
        second = self.commit_all("prints 3")
        self.start_services()
        self.assertEqual(self.run_to("build", first)["status"], "pass")
        self.assertEqual(self.run_to("build", second)["status"], "pass")
        result = self.run_to("package", first)
        self.assertEqual(result["status"], "pass", result)
        step = [s for s in result["steps"] if s["name"] == "package:1"][0]
        self.assertEqual(self.read(util.p("artifacts", step["key"], "said.txt")).strip(), "2",
                         "the package of the first commit holds the second commit's binary")

    def test_an_output_left_by_an_earlier_commit_is_never_handed_on(self):
        # 9 December 2026: a declared output still in the target from an
        # earlier commit was stored and handed on as this commit's product.
        self.make_workspace()
        self.configure({"build": [{"cmd": "cargo build --workspace --locked --release", "outputs": ["release/app" + t.EXE]}]})
        first = self.commit_all("app")
        # Cargo leaves an unchanged binary as it is: still this commit's product
        self.write("core/notes.txt", "not read by the compiler\n")
        unchanged = self.commit_all("a note")
        self.write("app/Cargo.toml", self.read(self.repo, "app/Cargo.toml") + '\n[[bin]]\nname = "app2"\npath = "src/main.rs"\n')
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n")
        renamed = self.commit_all("the binary is app2 now")
        self.start_services()
        self.assertEqual(self.run_to("build", first)["status"], "pass")
        result = self.run_to("build", unchanged)
        self.assertEqual(result["status"], "pass", result)
        result = self.run_to("build", renamed)
        self.assertEqual(result["status"], "fail", "commit 1's app was handed on as the renamed commit's")
        self.assertIn("left from an earlier build", json.dumps(result))

    def test_a_build_relinked_by_another_commits_step_is_not_answered_as_held(self):
        # X --to build, then Y --to b, which relinks
        # the binary for Y, then X --to build again.
        self.make_workspace()
        app = "release/app" + t.EXE
        self.configure({"b": ["cargo build --workspace --locked --release"],
                        "build": ["cargo build --workspace --locked --release --bins"]})
        first = self.commit_all("prints 2")
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n")
        second = self.commit_all("prints 3")
        self.start_services()
        result = self.run_to("build", first)
        self.assertEqual(result["status"], "pass", result)
        target = result["target"]
        self.assertEqual(self.run_to("b", second)["status"], "pass")
        self.assertEqual(t.sh(self.repo, os.path.join(target, app)).strip(), "3")
        result = self.run_to("build", first)
        self.assertEqual(result["status"], "pass", result)
        self.assertEqual(t.sh(self.repo, os.path.join(target, app)).strip(), "2",
                         "a pass was answered for a build the target no longer holds")

    def test_a_class_b_record_is_replaced_when_another_commit_builds(self):
        self.make_workspace()
        self.configure({"b": ["cargo test --workspace --locked --release --no-run"], "build": [],
                        "tests": ["cargo test --workspace --locked --release --lib --bins --tests"]})
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(two(), 2);\n}\n")
        broken = self.commit_all("a failing test")
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(two(), 2);\n}\n")
        fixed = self.commit_all("fixed")
        self.start_services()
        self.run_to("b", broken)
        self.assertEqual(self.run_to("b", fixed)["status"], "pass")
        result = self.run_to("b", broken)
        steps = {s["name"]: s for s in result["steps"]}
        self.assertNotEqual(steps["b:1"]["status"], "cached", "the target holds the other commit's test build")
        self.assertNotIn("tried to compile", steps["test:1"].get("tail", ""))


    def test_tests_run_again_when_the_steps_that_build_what_they_test_change(self):
        made = "%s -c \"import os; open(os.path.join(os.environ['GATE_TARGET_DIR'], 'bin.txt'), 'w').write('%%s')\"" % t.PY
        test = ("%s -c \"import os, sys; sys.exit(open(os.path.join(os.environ['GATE_TARGET_DIR'], 'bin.txt')).read() != 'good')\""
                % t.PY)
        cfg = {"checks": [{"id": "ok", "reads": ["ws1"], "cmd": "%s -c \"pass\"" % t.PY}],
               "workspaces": [{"id": "ws1", "dir": "ws1", "reads": ["ws1"],
                                             "b": [made % "good"], "tests": [test]}]}
        self.write("ws1/src.txt", "one\n")
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("builds good")
        self.start_services()
        self.full_pass("b")
        cfg["workspaces"][0]["b"] = [made % "bad"]
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("builds bad, same files")
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        steps = {s["name"]: s["status"] for s in results[0]["steps"]}
        self.assertEqual(steps, {"b:1": "pass", "test:1": "fail"},
                         "the tests' pass was reused against what another command built")


    def test_a_step_that_rewrites_another_steps_output_takes_away_its_record(self):
        made = "%s -c \"import os; open(os.path.join(os.environ['GATE_TARGET_DIR'], 'out.txt'), 'w').write('%%s')\"" % t.PY
        cfg = {"checks": [{"id": "ok", "reads": ["ws1"], "cmd": "%s -c \"pass\"" % t.PY}],
               "workspaces": [{"id": "ws1", "dir": "ws1", "reads": ["ws1"], "b": ["%s -c \"pass\"" % t.PY], "build": [
                   {"cmd": made % "one", "outputs": ["out.txt"]}, {"cmd": made % "two", "outputs": ["out.txt"]}]}]}
        self.write("ws1/src.txt", "one\n")
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("two steps, one file")
        self.start_services()
        self.full_pass("build")
        # The target now holds the second step's file, so it does not hold
        # the first step's build: that step is not reused.
        code, reply = self.run_json("build")
        self.assertEqual([j["steps"] for j in reply["jobs"]], [["build:1"]], reply)


GIT_WATCH = r'''use std::{env, fs, path::PathBuf};

fn main() {
    let mut dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").unwrap());
    loop {
        let git = dir.join(".git");
        if git.is_dir() {
            println!("cargo:rerun-if-changed={}", git.join("HEAD").display());
            return;
        }
        if git.is_file() {
            let text = fs::read_to_string(&git).unwrap();
            if let Some(found) = text.trim().strip_prefix("gitdir: ") {
                println!("cargo:rerun-if-changed={}", dir.join(found).join("HEAD").display());
            }
            return;
        }
        if !dir.pop() {
            return;
        }
    }
}
'''


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class RebuildsTheGateCauses(t.Base):
    """The gate hands each build GATE_COMMIT and a git folder whose HEAD is
    the commit. A crate that reads either rebuilds on every new commit; the
    rebuild audit must let that through, and an identical request must still
    run nothing."""

    make_workspace = t.RealCargo.make_workspace

    def edits(self, crate_files, standin=True, steps=None):
        if standin:
            code, out = self.gate("standin", "install")
            self.assertEqual(code, 0, out)
        self.make_workspace()
        for path, text in crate_files.items():
            self.write(path, text)
        if steps:
            cfg = json.loads(self.read(self.repo, "gate.json"))
            cfg["workspaces"][0].update(steps)
            self.write("gate.json", json.dumps(cfg, indent=1))
        t.sh(self.repo, "cargo", "fmt", "--all", env=self.env)
        self.commit_all("reads the commit")
        self.start_services()
        for n in range(3):
            if n:  # app changes; core does not, except through the commit
                self.write("app/src/main.rs", self.read(self.repo, "app/src/main.rs") + "// %d\n" % n)
                self.commit_all("app %d" % n)
            code, reply = self.run_json("build")
            self.assertEqual(reply["status"], "queued", reply)
            code, results = self.wait(reply)
            self.assertEqual((code, results[0]["status"]), (0, "pass"), results)
            code, again = self.run_json("build")
            self.assertEqual((again["status"], again.get("jobs")), ("pass", []), again)
        return results[0]

    def test_a_build_script_watching_head_rebuilds_on_each_commit_and_is_let_through(self):
        self.edits({"core/build.rs": GIT_WATCH})

    def test_a_build_script_naming_dot_git_head_by_path_rebuilds_only_on_a_new_commit(self):
        # Many build scripts hard-code the path. In a plain clone `.git` is a
        # folder; in the gate's copy it must be one too, or Cargo watches a
        # file that is never there and runs the script on every build.
        self.edits({"core/build.rs": 'fn main() {\n    println!("cargo:rerun-if-changed=../.git/HEAD");\n}\n'},
                   steps={"b": ["cargo test --workspace --locked --release --no-run"],
                          "tests": ["cargo test --workspace --locked --release --lib --bins --tests"]})

    def test_a_tag_added_later_compiles_nothing(self):
        # ACCEPTANCE G.4: a build script that watches the tags, as one that
        # runs `git describe` does. A tag added to a commit already built
        # leaves the same request with nothing to run, and the next commit
        # rebuilds only what any commit does.
        self.edits({"core/build.rs": 'fn main() {\n    println!("cargo:rerun-if-changed=../.git/HEAD");\n'
                                     '    println!("cargo:rerun-if-changed=../.git/refs/tags");\n}\n'},
                   steps={"b": ["cargo test --workspace --locked --release --no-run"],
                          "tests": ["cargo test --workspace --locked --release --lib --bins --tests"]})
        t.sh(self.repo, "git", "tag", "v9.9.9")
        code, again = self.run_json("build")
        self.assertEqual((again["status"], again.get("jobs")), ("pass", []), again)
        self.write("app/src/main.rs", self.read(self.repo, "app/src/main.rs") + "// tagged\n")
        self.commit_all("after the tag")
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (0, "pass"), results)
        code, again = self.run_json("build")
        self.assertEqual((again["status"], again.get("jobs")), ("pass", []), again)

    def test_without_the_stand_in_the_audit_after_the_step_lets_it_through_too(self):
        # With the stand-in, each compile is judged as it starts and the audit
        # after the step defers to it. Without it, that audit alone must know
        # the gate rewrote HEAD and GATE_COMMIT.
        result = self.edits({"core/build.rs": GIT_WATCH}, standin=False)
        self.assertFalse(result["standin"])

    def test_a_crate_reading_gate_commit_rebuilds_on_each_commit_and_is_let_through(self):
        result = self.edits({"core/src/lib.rs": 'pub fn two() -> u32 {\n    2\n}\n\npub fn commit() -> &\'static str {\n'
                                                '    option_env!("GATE_COMMIT").unwrap_or("none")\n}\n',
                             "app/src/main.rs": 'fn main() {\n    println!("{} {}", core_lib::two(), core_lib::commit());\n}\n'})
        binary = os.path.join(result["target"], "release", "app" + t.EXE)
        out = subprocess.run([binary], capture_output=True, text=True).stdout.split()
        self.assertEqual(out, ["2", result["commit"]])


    def test_a_build_script_added_to_a_dependency_is_let_through(self):
        # A build script gives core a new name, and so app too: app was
        # never built under its new name, and core, rebuilt in this very
        # step, accounts for it.
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        self.make_workspace()
        self.start_services()
        for edit in ({}, {"core/build.rs": "fn main() {}\n"}):
            for path, text in edit.items():
                self.write(path, text)
                self.commit_all("a build script")
            code, reply = self.run_json("build")
            code, results = self.wait(reply)
            self.assertEqual((code, results[0]["status"]), (0, "pass"), results)

    def test_a_build_script_watching_a_folder_outside_its_package_is_let_through(self):
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        self.make_workspace()
        self.write("core/build.rs", 'fn main() {\n    println!("cargo:rerun-if-changed=../shared");\n}\n')
        self.write("shared/data.txt", "one\n")
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["workspaces"][0]["reads"].append("shared")
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("watches a folder")
        self.start_services()
        for n in range(2):
            if n:
                self.write("shared/data.txt", "two\n")
                self.commit_all("a file in the watched folder")
            code, reply = self.run_json("build")
            code, results = self.wait(reply)
            self.assertEqual((code, results[0]["status"]), (0, "pass"), results)

class WaitingNotRefusing(t.Base):
    """G12: a second request queues behind the first, also while the first
    is still in Class A."""

    def test_a_request_made_while_another_is_in_class_a_waits_and_queues(self):
        cfg = t.toy_config()
        cfg["checks"].append({"id": "slow", "cmd": "%s -c \"import time; time.sleep(2)\"" % t.PY, "reads": ["docs"]})
        self.make_toy(cfg)
        self.start_services()
        first = subprocess.Popen([self.binary, "run", self.repo, "--to", "build", "--workspace", "ws1", "--json"],
                                 env=self.env, stdout=subprocess.PIPE, text=True)
        time.sleep(0.8)
        code, second = self.run_json("build", "--workspace", "ws2")
        out, _ = first.communicate(timeout=60)
        self.assertEqual(json.loads(out)["status"], "queued")
        self.assertEqual(second["status"], "queued", second)
        self.wait(second)


class EachStepItsOwn(t.Base):
    """A change voids only the steps it bears on (GPT-17; D11, D15)."""

    def test_a_changed_product_reruns_only_the_step_that_made_it(self):
        # G3 still checks every product reused; one step's product changed
        # does not void the record of another step's.
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        product = util.p("builds", t.commit.repo_key(self.repo), "target", "ws1", "ws1-b.out")
        with open(product, "a") as fh:
            fh.write("changed outside the gate\n")
        code, reply = self.run_json("build", "--workspace", "ws1")
        self.assertEqual([j["steps"] for j in reply["jobs"]], [["b:1"]], reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.read(product), "one\n")
        code, reply = self.run_json("build", "--workspace", "ws1")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)

    def config_with_tests(self, package="ws1-pack"):
        cfg = t.toy_config()
        ws = cfg["workspaces"][0]
        ws["b"] = [{"cmd": ws["b"][0], "reads": ["ws1", "tools"]}]
        ws["package"][0]["cmd"] = "%s ../tools/step.py %s src.txt" % (PY, package)
        ws["tests"] = [{"cmd": "%s ../tools/step.py ws1-test src.txt" % PY, "reads": ["tools"]}]
        cfg["workspaces"] = [ws]
        return cfg

    def test_a_package_command_changed_does_not_rerun_the_tests(self):
        self.make_toy(self.config_with_tests())
        self.start_services()
        self.full_pass("build")
        self.write("gate.json", json.dumps(self.config_with_tests("ws1-pack2")))
        self.commit_all("another package command")
        code, reply = self.run_json("build")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)

    def test_a_file_one_step_does_not_read_does_not_rerun_it(self):
        # b reads only ws1 and tools; the shared file is read by the build, so
        # the test, though it declares only tools, runs on what was built again
        self.make_toy(self.config_with_tests())
        self.start_services()
        self.full_pass("build")
        self.write("shared/lib.txt", "shared, changed\n")
        self.commit_all("a file b does not read")
        code, reply = self.run_json("build")
        self.assertEqual([j["steps"] for j in reply["jobs"]], [["build:1", "test:1"]], reply)


FRONTEND_PY = """import json, os, pathlib
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "setup", "name": "frontend"}) + "\\n")
pathlib.Path("../dist").mkdir(exist_ok=True)
pathlib.Path("../dist/ui.txt").write_text(pathlib.Path("../web/index.txt").read_text())
"""


class SetupAboveTheWorkspace(t.Base):
    """A Tauri app's frontend sits one level above its crate (hub/src-tauri):
    a setup step run in the crate's folder writes ../dist. What a setup made
    is kept when the copy moves to a commit that leaves its inputs alone,
    wherever in the copy it made it. Else the setup is cached and its
    product is gone, and the build fails (10 December 2026)."""

    def make(self):
        self.write("tools/frontend.py", FRONTEND_PY)
        self.write("tools/needs.py", t.NEEDS_PY)
        self.write("tools/step.py", t.STEP_PY)
        self.write("hub/web/index.txt", "one\n")
        self.write("hub/src-tauri/src.txt", "one\n")
        cfg = {"checks": [{"id": "c", "reads": ["tools"], "cmd": "%s tools/needs.py tools/step.py" % PY}],
               "workspaces": [{
                   "id": "hub", "dir": "hub/src-tauri", "reads": ["hub", "tools"],
                   "setup": [{"cmd": "%s ../../tools/frontend.py" % PY, "reads": ["hub/web", "tools"]}],
                   "b": ["%s ../../tools/needs.py ../dist/ui.txt" % PY,
                         "%s ../../tools/step.py hub-b src.txt" % PY]}]}
        self.write("gate.json", json.dumps(cfg, indent=1))
        return self.commit_all("first")

    def setups(self):
        return [l["name"] for l in self.ledger_lines("setup")]

    def test_what_a_setup_made_above_its_workspace_is_kept(self):
        self.make()
        self.start_services()
        for edit, want in [(None, ["frontend"]),
                           ("hub/src-tauri/src.txt", ["frontend"]),
                           ("hub/web/index.txt", ["frontend", "frontend"]),
                           ("hub/src-tauri/src.txt", ["frontend", "frontend"])]:
            if edit:
                self.write(edit, self.read(self.repo, edit) + "more\n")
                self.commit_all()
            code, reply = self.run_json("b")
            code, results = self.wait(reply)
            self.assertEqual(code, 0, results)
            self.assertEqual(self.setups(), want, edit)



@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class GeneratedSources(t.Base):
    """A step that writes a Rust source file and then compiles. Written into
    the source tree by the step, the file is new to Cargo on every run, and a
    crate the commit did not change rebuilds: the gate stops
    that as an unexpected rebuild. That is the app's to fix. Generated into
    OUT_DIR by a build script, it is Cargo's own product, and a commit compiles
    only the crates it changed (10 December 2026)."""

    GEN = "pub const GEN: u32 = 7;\n"
    make_workspace = t.RealCargo.make_workspace

    def setUp(self):
        super().setUp()
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)

    def make(self, in_step):
        self.make_workspace()
        if in_step:
            self.write("core/gen.py", "open('src/gen.rs', 'w').write(%r)\n" % self.GEN)
            self.write("core/src/lib.rs", 'include!("gen.rs");\npub fn two() -> u32 {\n    2\n}\n')
            self.write(".gitignore", "target/\ncore/src/gen.rs\n")
            b = "cd core && %s gen.py && cd .. && cargo check --workspace --locked --release" % PY
        else:
            self.write("core/build.rs", 'fn main() {\n    let out = std::path::Path::new(&std::env::var("OUT_DIR").unwrap())'
                       '.join("gen.rs");\n    std::fs::write(out, %s).unwrap();\n}\n' % json.dumps(self.GEN))
            self.write("core/src/lib.rs", 'include!(concat!(env!("OUT_DIR"), "/gen.rs"));\n'
                       'pub fn two() -> u32 {\n    2\n}\n')
            b = "cargo check --workspace --locked --release"
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["checks"] = [c for c in cfg["checks"] if c["id"] != "fmt"]
        cfg["workspaces"][0]["b"] = [b]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("generated source")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", core_lib::two() + 1);\n}\n')
        self.commit_all("the app only")
        code, reply = self.run_json("b")
        return self.wait(reply)

    def test_a_step_that_rewrites_a_source_file_is_stopped_as_an_unexpected_rebuild(self):
        code, results = self.make(in_step=True)
        self.assertNotEqual(code, 0, results)
        log = self.read([s for s in results[0]["steps"] if s["name"] == "b:1"][0]["log"])
        self.assertIn("unexpected rebuild of core_lib", log)

    def test_a_source_file_generated_into_out_dir_compiles_only_what_changed(self):
        code, results = self.make(in_step=False)
        self.assertEqual(code, 0, results)
        log = self.read([s for s in results[0]["steps"] if s["name"] == "b:1"][0]["log"])
        self.assertIn("Checking app", log)
        self.assertNotIn("Checking core_lib", log)


if __name__ == "__main__":
    unittest.main()



@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class SharedBuildFolder(t.Base):
    """Two Cargo workspaces of one repository that name one build folder share
    the registry packages they both compile: the second compiles only its own
    crates (10 December 2026). Each workspace keeps its own record of what it
    built, and a build of one does not void the other's."""

    def setUp(self):
        super().setUp()
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)

    def make_repo(self, shared=True, target="release", names=("one", "two")):
        for name in names:
            dep = '{ version = "=2.0.1", default-features = false }' if name == "three" else '"=2.0.1"'
            self.write(name + "/Cargo.toml", '[package]\nname = "%s_app"\nversion = "0.1.0"\n'
                       'edition = "2021"\n\n[dependencies]\nadler2 = %s\n' % (name, dep))
            self.write(name + "/src/main.rs", 'fn main() {\n    let mut a = adler2::Adler32::new();\n'
                       '    a.write_slice(b"%s");\n    println!("{}", a.checksum());\n}\n' % name)
            # Fetched from the registry where it is not in Cargo's cache yet (a fresh runner).
            t.sh(os.path.join(self.repo, name), "cargo", "fetch", env=dict(self.env, CARGO_NET_OFFLINE="false"))
        self.write(".gitignore", "target/\n")

        def ws(name):
            entry = {"id": name, "dir": name, "reads": [name],
                     "b": ["cargo check --locked --release"],
                     "build": ["cargo build --locked --release"]}
            return dict(entry, target=target) if shared else entry
        self.write("gate.json", json.dumps({"checks": [
            {"id": "manifest", "reads": list(names), "cmd": '%s -c "pass"' % PY}],
            "workspaces": [ws(name) for name in names]}, indent=1))
        return self.commit_all("workspaces")

    def shared(self, *parts):
        return util.p("builds", t.commit.repo_key(self.repo), "shared", "release", *parts)

    def edit(self, name):
        self.write(name + "/src/main.rs", self.read(self.repo, name, "src", "main.rs").replace("println", "print!(\"> \"); println"))
        self.commit_all("an edit to " + name)

    def build(self, ws):
        code, reply = self.run_json("build", "--workspace", ws)
        self.assertIn(reply["status"], ("queued", "pass"), reply)
        if reply["status"] == "pass":
            return ""
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        return "".join(self.read(s["log"]) for s in results[0]["steps"] if s.get("log"))

    def test_the_second_workspace_compiles_only_its_own_crate(self):
        self.make_repo()
        self.start_services()
        self.assertIn("Compiling adler2", self.build("one"))
        log = self.build("two")
        self.assertIn("Compiling two_app", log)
        self.assertNotIn("Compiling adler2", log, "two compiled what one had already compiled")
        self.assertEqual(self.build("one"), "", "one's pass was voided by two's build")

    def test_workspaces_that_name_no_folder_keep_their_own(self):
        self.make_repo(shared=False)
        self.start_services()
        self.assertIn("Compiling adler2", self.build("one"))
        self.assertIn("Compiling adler2", self.build("two"))

    def test_a_build_in_one_workspace_never_voids_another(self):
        # Each records only what its own steps wrote. Had one taken two's
        # files as its own, two's rebuild would void one's pass and remove them.
        self.make_repo()
        self.start_services()
        self.build("one")
        self.build("two")
        self.edit("one")
        log = self.build("one")
        self.assertIn("Compiling one_app", log)
        self.assertNotIn("Compiling adler2", log)
        self.edit("two")
        log = self.build("two")
        self.assertIn("Compiling two_app", log)
        self.assertNotIn("Compiling adler2", log)
        self.assertEqual(self.build("one"), "", "two's rebuild voided one's pass")
        self.assertEqual(self.build("two"), "")

    def test_other_features_compile_their_own_copy_and_both_programs_are_right(self):
        import zlib
        self.make_repo(names=("one", "three"))
        self.start_services()
        self.build("one")
        self.assertIn("Compiling adler2", self.build("three"), "three asked for other features")
        self.assertEqual(self.build("one"), "")
        for name in ("one", "three"):
            out = subprocess.run([self.shared("release", name + "_app" + t.EXE)], capture_output=True, text=True).stdout
            self.assertEqual(out.strip(), str(zlib.adler32(name.encode())), name)

    @unittest.skipIf(os.name == "nt", "the lock is held here with flock")
    def test_workspaces_that_share_a_folder_build_in_it_one_at_a_time(self):
        import fcntl
        self.make_repo()
        self.start_services()
        os.makedirs(os.path.dirname(self.shared()), exist_ok=True)
        with open(self.shared() + ".lock", "a") as held:
            fcntl.flock(held, fcntl.LOCK_EX)
            code, reply = self.run_json("build", "--workspace", "one")
            self.assertEqual(reply["status"], "queued", reply)
            time.sleep(6)
            self.assertFalse(os.path.exists(self.shared("release", "one_app" + t.EXE)), "one built while the folder was held")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertTrue(os.path.exists(self.shared("release", "one_app" + t.EXE)))

    def test_trim_keeps_a_shared_folder_while_any_workspace_that_shares_it_builds_there(self):
        self.make_repo()
        self.start_services()
        self.build("one")
        self.build("two")
        self.stop_services()
        old = time.time() - 30 * 86400
        for path in (self.shared(), self.shared(".gate-last-built.one.json")):
            os.utime(path, (old, old))
        code, out = self.gate("trim")
        self.assertEqual(code, 0, out)
        self.assertTrue(os.path.isdir(self.shared()), "removed while two still builds there")
        os.utime(self.shared(".gate-last-built.two.json"), (old, old))
        os.utime(self.shared(), (old, old))
        code, out = self.gate("trim")
        self.assertEqual(code, 0, out)
        self.assertFalse(os.path.exists(self.shared()))

    def test_workspaces_whose_toolchains_differ_may_not_share_a_folder(self):
        # Two toolchains in one folder would rebuild each other's crates on
        # every turn. Given their own folders, the same two build.
        for shared in (True, False):
            with self.subTest(shared=shared):
                self.make_repo(shared=shared)
                self.write("two/rust-toolchain.toml", '[toolchain]\nchannel = "stable"\n')
                cfg = json.loads(self.read(self.repo, "gate.json"))
                cfg["fingerprints"] = ['%s -c "import os; print(open(\'rust-toolchain.toml\').read() if os.path.exists(\'rust-toolchain.toml\') else 0)"' % PY]
                self.write("gate.json", json.dumps(cfg))
                self.commit_all("two names a toolchain")
                self.start_services()
                code, reply = self.run_json("build", "--workspace", "one")
                if shared:
                    self.assertEqual(reply["status"], "error", reply)
                    self.assertIn("shares the build folder release with a workspace whose toolchain differs", reply["error"])
                    self.assertFalse(os.path.exists(self.shared()), "it built in the folder it was refused")
                else:
                    self.assertEqual(self.wait(reply)[0], 0, reply)
                self.stop_services()

    def damage_a_shared_crate(self, damage):
        # One wrote adler2's files, so they are in one's record, not two's. If
        # they go or change, two is refused until one has rebuilt them: two
        # never links what changed, and nothing rebuilds back and forth.
        import glob
        self.make_repo()
        self.start_services()
        self.build("one")
        self.build("two")
        rlibs = glob.glob(self.shared("release", "deps", "libadler2-*.rlib"))
        self.assertEqual(len(rlibs), 1, rlibs)
        if damage == "removed":
            os.remove(rlibs[0])
        else:
            with open(rlibs[0], "ab") as fh:
                fh.write(b"\0")
        self.edit("two")
        code, reply = self.run_json("build", "--workspace", "two")
        code, results = self.wait(reply)
        self.assertNotEqual(code, 0, results)
        self.assertIn("changed after workspace one built it; build one first", json.dumps(results))
        self.assertIn("Compiling adler2", self.build("one"))
        log = self.build("two")
        self.assertIn("Compiling two_app", log)
        self.assertNotIn("Compiling adler2", log)
        self.assertEqual(self.build("one"), "")
        self.assertEqual(self.build("two"), "")

    def test_a_shared_crate_that_is_removed_is_refused_until_its_builder_rebuilds_it(self):
        self.damage_a_shared_crate("removed")

    def test_a_shared_crate_that_is_changed_is_refused_never_linked(self):
        self.damage_a_shared_crate("changed")

    def test_a_folder_name_that_is_a_path_is_refused(self):
        for bad in ("../elsewhere", "a/b", "/tmp/x"):
            self.make_repo(target=bad)
            self.start_services(broker=False)
            code, reply = self.run_json("build", "--workspace", "one")
            self.assertEqual(reply["status"], "bad-config", reply)
            self.assertIn("'target' must be a plain name", " ".join(reply["problems"]))
            self.stop_services()
