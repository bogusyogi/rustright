"""Acceptance tests for what the Go gate changed from simple-gate 0.4.0.

One test per fix. Each fails on 0.4.0's behaviour and passes on this gate.
They drive the real program, as test_gate.py does.

Run:  python3 -m unittest discover -s acceptance -v
"""

import json
import os
import shutil
import subprocess
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_gate as t  # noqa: E402

PY = t.PY
util = t.util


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
        # what the gate's own doing rebuilt is accounted for: nothing is noted as unexplained
        noted = [step["cache"]["unexpected"] for step in results[0]["steps"] if (step.get("cache") or {}).get("unexpected")]
        self.assertEqual(noted, [], results[0])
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


if __name__ == "__main__":
    unittest.main()
