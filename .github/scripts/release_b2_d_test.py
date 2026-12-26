"""Tests for the release of the gate, round 22 (26 December 2026): Gate compiles the five natives, and the workflow refuses any branch
but main before a job that holds secrets or an identity. Run: python3 -m unittest <this file>."""
import os
import re
import shutil
import subprocess
import tomllib
import unittest

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
NODE = shutil.which("node")
NATIVES = {"macos-arm64/gate", "macos-x86_64/gate", "linux-x86_64/gate", "linux-arm64/gate", "windows-x86_64/gate.exe"}


def read(path):
    with open(os.path.join(ROOT, path), encoding="utf-8") as handle:
        return handle.read()


def job_blocks(text):
    """The text under each job key of the jobs mapping of a workflow."""
    jobs = text.split("\njobs:\n", 1)[1]
    parts = re.split(r"(?m)^  ([A-Za-z][\w-]*):\n", jobs)
    return {parts[index]: parts[index + 1] for index in range(1, len(parts), 2)}


def needs_of(block):
    found = re.search(r"(?m)^    needs: \[([^\]]*)\]$", block)
    return [name.strip() for name in found.group(1).split(",")] if found else []


class GateCompilesTheNatives(unittest.TestCase):
    # Adrian's rule: Go is compiled only by Gate. The five natives are a package step of Gate's workspace, stamped with the commit.

    def test_release_local_runs_no_go_build_of_its_own(self):
        text = read("tools/release-local.mjs")
        self.assertNotIn('run("go", ["build"', text)

    def test_gate_packages_the_five_natives_with_the_commit_stamped_and_each_target_named(self):
        workspace = tomllib.loads(read(".gate.toml"))["workspace"]["qualification-gate-src"]
        packaged = workspace.get("package", [])
        self.assertEqual(NATIVES, {output for step in packaged for output in step["outputs"]})
        for step in packaged:
            self.assertIn("$GATE_COMMIT", step["cmd"])
            self.assertIn("GOOS=", step["cmd"])
            self.assertIn("GOARCH=", step["cmd"])
            self.assertEqual(["macos"], step["systems"])

    def test_release_local_takes_the_natives_from_gates_store_and_checks_their_sums(self):
        text = read("tools/release-local.mjs")
        self.assertIn("storedOutputs", text)
        self.assertIn('"--to", "package"', text)

    def test_releasing_no_longer_names_an_exception_for_raw_compiles(self):
        text = read("RELEASING.md")
        self.assertNotIn("raw compile", text)
        self.assertNotIn("open exception", text)


class TheWorkflowRefusesEveryBranchButMain(unittest.TestCase):
    # Round 22: any branch whose commit is green could be dispatched and given the release environment and an identity token.

    def test_the_first_job_refuses_a_ref_other_than_main(self):
        jobs = job_blocks(read(".github/workflows/release.yml"))
        first = jobs["require-qualification"]
        self.assertIn('"$GITHUB_REF" != "refs/heads/main"', first)
        self.assertIn("exit 1", first)

    def test_every_job_with_secrets_or_an_identity_needs_the_main_check(self):
        jobs = job_blocks(read(".github/workflows/release.yml"))
        for name, block in jobs.items():
            if "secrets." in block or "id-token: write" in block or "environment: release" in block:
                reached, todo = set(), list(needs_of(block))
                while todo:
                    job = todo.pop()
                    if job not in reached:
                        reached.add(job)
                        todo += needs_of(jobs[job])
                self.assertIn("require-qualification", reached, name)


class NodeTestsRunWithThePythonList(unittest.TestCase):
    # 26 December 2026: tools/release-resume.test.mjs was started by the hosted job's glob only; the Python list starts it here too.
    @unittest.skipUnless(NODE, "node is not installed on this machine")
    def test_the_release_resume_node_tests_pass(self):
        done = subprocess.run([NODE, "--test", "--test-reporter=tap", "tools/release-resume.test.mjs"], cwd=ROOT, text=True, capture_output=True,
                              timeout=120)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("# SKIP", done.stdout)  # a skip is a test that did not run: red (26 December 2026)
        self.assertNotIn("not ok", done.stdout)


class SkipsAreRedAndTheWorkflowRunsTheRunner(unittest.TestCase):
    # 26 December 2026: the hosted job ran `unittest discover`, which ends 0 with skips; a skipped test looked like a passing one.

    def test_the_hosted_job_runs_the_script_tests_through_the_runner_that_refuses_a_skip(self):
        workflow = read(".github/workflows/consolidated-gate-qualification.yml")
        self.assertIn("run_script_tests.py '*_test.py'", workflow)
        self.assertIn("run_script_tests.py 'test_*.py'", workflow)
        self.assertNotIn("unittest discover", workflow)

    def test_the_release_go_tests_are_judged_by_the_verdict_not_by_exit_code_alone(self):
        text = read(".github/workflows/release.yml")
        self.assertIn("go test -json -count=1 . ./internal/...", text)
        self.assertIn("qualify.py verdict", text)


class EveryTestFileRunsSomewhere(unittest.TestCase):
    # A test file that no list starts is a test that never runs. The hosted job starts *_test.py (discover) and test_*.py
    # (discover) in .github/scripts, and node --test on tools/*.test.mjs; the Python list must name each .test.mjs file.

    def test_every_test_file_is_started_by_a_list_that_runs(self):
        found = []
        for here, dirs, files in os.walk(ROOT):
            dirs[:] = [d for d in dirs if not d.startswith(".") and d not in ("node_modules", "testdata", "dist")]
            for name in files:
                if name.endswith(".test.mjs") or name.endswith("_test.py") or re.fullmatch(r"test_.*\.py", name):
                    found.append(os.path.relpath(os.path.join(here, name), ROOT).replace(os.sep, "/"))
        self.assertTrue(found)
        workflow = read(".github/workflows/consolidated-gate-qualification.yml")
        listed = "".join(read(os.path.join(".github", "scripts", name)) for name in os.listdir(os.path.join(ROOT, ".github", "scripts"))
                         if name.endswith("_test.py"))
        for path in found:
            name = os.path.basename(path)
            if name.endswith(".test.mjs"):
                self.assertIn(path, listed, f"{path} is started by no Python test, and so by no list that runs it")
                self.assertIn("node --test --test-reporter=tap tools/*.test.mjs", workflow, path)
            elif name.endswith("_test.py"):
                self.assertEqual(".github/scripts", os.path.dirname(path), path)
                self.assertIn("run_script_tests.py '*_test.py'", workflow, path)
            else:
                self.assertEqual(".github/scripts", os.path.dirname(path), path)
                self.assertIn("run_script_tests.py 'test_*.py'", workflow, path)


if __name__ == "__main__":
    unittest.main()
