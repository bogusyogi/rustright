"""Tests for the release gates P096 (release.yml) and P100 (release-local.mjs), 26 December 2026. Run: python3 -m unittest <this file>."""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SCRIPT = os.path.join(ROOT, ".github", "scripts", "require_qualification.py")
SHA = "a" * 40
OTHER = "b" * 40


def read(path):
    with open(os.path.join(ROOT, path), encoding="utf-8") as handle:
        return handle.read()


class FakeGH:
    """A `gh` on PATH that prints the answer file it is given and exits with FAKE_GH_EXIT (a stand-in for GitHub's runs list)."""

    def __init__(self, folder):
        self.bin = os.path.join(folder, "bin")
        os.makedirs(self.bin)
        self.answer = os.path.join(folder, "answer.json")
        gh = os.path.join(self.bin, "gh")
        with open(gh, "w", encoding="utf-8") as handle:
            handle.write('#!/bin/sh\ncat "$FAKE_GH_ANSWER"\nexit "${FAKE_GH_EXIT:-0}"\n')
        os.chmod(gh, 0o755)

    def say(self, runs, exit_code=0):
        with open(self.answer, "w", encoding="utf-8") as handle:
            json.dump({"workflow_runs": runs}, handle)
        self.exit_code = exit_code

    def env(self):
        return {**os.environ, "PATH": self.bin + os.pathsep + os.environ["PATH"], "FAKE_GH_ANSWER": self.answer,
                "FAKE_GH_EXIT": str(getattr(self, "exit_code", 0))}


def run_row(id=42, sha=SHA, conclusion="success", status="completed"):
    return {"id": id, "head_sha": sha, "conclusion": conclusion, "status": status}


class P096(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.mkdtemp()
        self.gh = FakeGH(self.folder)

    def check(self, sha=SHA):
        return subprocess.run([sys.executable, SCRIPT, sha, "--repo", "example/app"], cwd=self.folder, env=self.gh.env(),
                              text=True, capture_output=True, timeout=60)

    def test_the_release_workflow_asks_github_before_it_builds(self):
        # The release refuses before any native is built: build-natives needs the check job, which asks GitHub with read rights only.
        text = read(".github/workflows/release.yml")
        self.assertIn("  build-natives:\n    needs: [require-qualification]\n", text)
        self.assertIn("require_qualification.py", text)
        self.assertIn("actions: read", text)

    def test_no_green_run_refuses_a_dry_run(self):
        self.gh.say([])
        done = self.check()
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("no green run of consolidated-gate-qualification.yml", done.stderr)

    def test_a_failed_run_never_counts(self):
        self.gh.say([run_row(conclusion="failure")])
        done = self.check()
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("no green run of consolidated-gate-qualification.yml", done.stderr)

    def test_a_green_run_of_another_commit_does_not_count(self):
        self.gh.say([run_row(sha=OTHER)])
        done = self.check()
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("no green run of consolidated-gate-qualification.yml", done.stderr)

    def test_a_green_full_run_of_this_commit_passes(self):
        self.gh.say([run_row(id=42)])
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("green qualification run 42", done.stdout)

    def test_a_commit_with_a_partial_qualify_file_is_refused_even_when_green(self):
        os.makedirs(os.path.join(self.folder, ".github"))
        with open(os.path.join(self.folder, ".github", "qualify.json"), "w", encoding="utf-8") as handle:
            handle.write('{"systems": ["linux"], "part": "small"}')
        self.gh.say([run_row()])
        done = self.check()
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("qualify.json", done.stderr)

    def test_github_that_cannot_be_read_refuses(self):
        self.gh.say([run_row()], exit_code=1)
        done = self.check()
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("could not read the runs", done.stderr)


class P095(unittest.TestCase):
    def test_the_full_run_checks_gofmt_and_races_the_small_tests_on_linux(self):
        # The step is Linux only and runs only without qualify.json, and it fails on any unformatted file (26 December 2026).
        text = read(".github/workflows/consolidated-gate-qualification.yml")
        for needle in ("gofmt -l .", "go test -race", "matrix.system == 'linux'", "matrix.part == 'small'", "needs.plan.outputs.has_file != 'true'"):
            self.assertIn(needle, text)

    def test_gate_source_is_gofmt_clean(self):
        gofmt = shutil.which("gofmt")
        if gofmt is None:
            self.skipTest("gofmt is not on this machine")
        done = subprocess.run([gofmt, "-l", "."], cwd=os.path.join(ROOT, "qualification-gate", "src"), text=True, capture_output=True, timeout=120)
        self.assertEqual(done.stdout, "", "not gofmt-formatted: " + done.stdout)


class ReleaseScript(unittest.TestCase):
    def test_the_release_script_starts_and_reaches_its_preconditions(self):
        # A line that read `tag` before it was declared ended every start; found by the attack of 26 December 2026, no test had started it.
        node = shutil.which("node")
        self.assertIsNotNone(node, "node is needed for the release script")
        done = subprocess.run([node, "tools/release-local.mjs", "--no-upload"], cwd=ROOT, text=True, capture_output=True, timeout=120)
        self.assertNotEqual(done.returncode, 0, "a branch is never released")
        # A checkout under scratch is refused by name before the preconditions are printed (26 December 2026): either outcome starts the script.
        self.assertTrue("preconditions for v" in done.stdout or "lies under" in done.stderr, done.stdout + done.stderr)
        self.assertRegex(done.stderr, "not on main|HEAD is not origin/main|the working tree is not clean|is a linked worktree|lies under")


class P235(unittest.TestCase):
    def test_only_the_named_files_are_uploaded(self):
        # Nothing is uploaded by a pattern over the output folder (26 December 2026).
        text = read("tools/release-local.mjs")
        self.assertNotIn("readdirSync", text)
        self.assertNotIn("NOT_UPLOADED", text)
        self.assertIn("const assets = [...new Set([...config.directRelease.assets.map((a) => a.name), ...MANIFESTS])]", text)


class P136(unittest.TestCase):
    # Guards for Gate's own workflows: they pass today and go red when their part is taken out (26 December 2026).
    CONSOLIDATED = ".github/workflows/consolidated-gate-qualification.yml"
    RELEASE = ".github/workflows/release.yml"

    def test_the_script_tests_are_a_step_of_the_small_job(self):
        text = read(self.CONSOLIDATED)
        self.assertIn("      - name: The tests of the scripts\n", text)
        self.assertIn("python3 .github/scripts/run_script_tests.py '*_test.py'", text)  # the runner refuses a skip (26 December 2026)

    def test_the_qualification_has_one_dispatch_trigger_with_its_three_inputs(self):
        text = read(self.CONSOLIDATED)
        self.assertEqual(text.count("\non:\n"), 1)
        self.assertEqual(text.count("\n  workflow_dispatch:\n"), 1)
        for name in ("expected_sha", "expected_tree", "request_id"):
            self.assertIn(f"\n      {name}:\n", text)
        for other in ("push", "pull_request", "schedule"):
            self.assertNotIn(f"\n  {other}:", text)

    def test_every_action_is_pinned_to_a_full_commit(self):
        for path in (self.CONSOLIDATED, self.RELEASE):
            for line in read(path).splitlines():
                if line.strip().startswith("- uses:") or line.strip().startswith("uses:"):
                    self.assertRegex(line, r"@[0-9a-f]{40}\b", path)

    def test_each_job_needs_what_it_reads(self):
        release = read(self.RELEASE)
        self.assertIn("  build-natives:\n    needs: [require-qualification]\n", release)
        self.assertIn("  sign-macos:\n    needs: [build-natives]\n", release)
        self.assertIn("  finalize:\n    needs: [build-natives, sign-macos]\n", release)
        qualification = read(self.CONSOLIDATED)
        self.assertIn("    needs: plan\n", qualification)
        self.assertIn("    needs: [plan, test]\n", qualification)

    def test_each_job_holds_only_the_permissions_it_needs(self):
        release = read(self.RELEASE)
        self.assertIn("permissions:\n  contents: read\n", release)
        self.assertIn("    permissions:\n      contents: read\n      id-token: write\n", release)
        self.assertNotIn("contents: write", release)  # the finalize job publishes nothing (RELEASING.md)
        self.assertIn("    permissions:\n      contents: read\n      actions: read\n", release)
        qualification = read(self.CONSOLIDATED)
        self.assertIn("permissions:\n  contents: read\n", qualification)
        self.assertNotIn("contents: write", qualification)
        self.assertNotIn("id-token", qualification)


class P234(unittest.TestCase):
    def test_an_existing_release_is_resumed_and_never_overwritten(self):
        # A release an earlier run made is resumed: its files are kept, the missing ones uploaded, and no upload overwrites (26 December 2026).
        text = read("tools/release-local.mjs")
        self.assertNotIn("already exists", text)
        self.assertIn('"release", "upload", tag', text)
        self.assertIn("nothing is overwritten", text)
        self.assertNotIn("--clobber", text)


class P236(unittest.TestCase):
    def test_the_dell_picks_node_by_version_number_and_says_a_missing_nvm_folder(self):
        # Text check: PowerShell is not on the machine that runs this, so the sort itself is run on the Dell (26 December 2026).
        text = read("tools/release-dell.ps1")
        self.assertNotIn("Sort-Object Name -Descending", text)
        self.assertIn("Sort-Object { [version]($_.Name.Substring(1)) } -Descending", text)
        self.assertIn("no nvm folder at", text)


class P094(unittest.TestCase):
    def test_the_race_step_judges_a_json_stream_with_the_qualification_verdict(self):
        text = read(".github/workflows/consolidated-gate-qualification.yml")
        self.assertIn("go test -race -count=1 -json", text)
        self.assertIn("qualify.py verdict", text)

    def test_a_skip_is_red_and_only_a_passing_run_is_green(self):
        qualify = os.path.join(ROOT, ".github", "scripts", "qualify.py")
        with tempfile.TemporaryDirectory() as folder:
            skipped = os.path.join(folder, "skipped.json")
            with open(skipped, "w", encoding="utf-8") as handle:
                handle.write('{"Action": "pass", "Test": "TestB"}\n{"Action": "skip", "Test": "TestA"}\n')
            green = os.path.join(folder, "green.json")
            with open(green, "w", encoding="utf-8") as handle:
                handle.write('{"Action": "pass", "Test": "TestB"}\n')
            red = subprocess.run([sys.executable, qualify, "verdict", skipped, "0"], text=True, capture_output=True, timeout=60)
            self.assertEqual(red.returncode, 1, red.stderr)
            self.assertIn("skipped: TestA", red.stderr)
            failed_exit = subprocess.run([sys.executable, qualify, "verdict", green, "1"], text=True, capture_output=True, timeout=60)
            self.assertEqual(failed_exit.returncode, 1, failed_exit.stderr)
            ok = subprocess.run([sys.executable, qualify, "verdict", green, "0"], text=True, capture_output=True, timeout=60)
            self.assertEqual(ok.returncode, 0, ok.stderr)


class P098(unittest.TestCase):
    def test_ci_installs_the_version_the_config_names(self):
        # Both release jobs read one pin from right-release.config.mjs, and no version is written into the workflow (26 December 2026).
        text = read(".github/workflows/release.yml")
        self.assertNotIn("@rightkit/release@0.", text)
        self.assertNotIn("m.default.rightkitRelease", text)  # read by the script alone, which refuses anything but x.y.z
        self.assertEqual(text.count("rightkit-release-version.mjs"), 2)  # sign-macos and finalize; build-natives needs no version

    def test_the_config_names_one_rightkit_version(self):
        self.assertRegex(read("right-release.config.mjs"), r'rightkitRelease: "\d+\.\d+\.\d+"')


class P100(unittest.TestCase):
    def test_release_local_asks_github_before_it_builds(self):
        # A local release of the Gate refuses a tree with no green GitHub run of its commit, before the natives are built.
        text = read("tools/release-local.mjs")
        self.assertIn("require_qualification.py", text)
        self.assertLess(text.index("require_qualification.py"), text.index('step("take the five natives'))


if __name__ == "__main__":
    unittest.main()
