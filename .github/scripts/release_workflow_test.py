"""Tests for the release workflow after the attack of 26 December 2026: every PowerShell step stops on a failed native command,
the workflow publishes nothing (RELEASING.md names the local release), and check_release_files.py checks the archives first.
Run: python3 -m unittest <this file>."""
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
RELEASE = os.path.join(ROOT, ".github", "workflows", "release.yml")
CHECK = os.path.join(ROOT, ".github", "scripts", "check_release_files.py")
STOP = "$ErrorActionPreference = 'Stop'"
NATIVE_STOP = "$PSNativeCommandUseErrorActionPreference = $true"
VERSION = "0.6.4"
ARCHIVES = [f"rustright-{VERSION}-{end}" for end in (
    "macos-arm64.tar.gz", "macos-x86_64.tar.gz", "linux-x86_64.tar.gz", "linux-arm64.tar.gz", "windows-x86_64.zip")]


def read(path):
    with open(path, encoding="utf-8") as handle:
        return handle.read()


def pwsh_steps(text):
    """The text of each workflow step that runs PowerShell: a step starts at a line with six spaces, a dash and a space."""
    return [step for step in re.split(r"\n(?=      - )", text) if "shell: pwsh" in step]


class PowerShellStops(unittest.TestCase):
    def test_every_powershell_step_stops_on_a_failed_native_command(self):
        steps = pwsh_steps(read(RELEASE))
        self.assertTrue(steps, "release.yml has no PowerShell step to check")
        for step in steps:
            first = step.splitlines()[0]
            self.assertIn(STOP, step, first)
            self.assertIn(NATIVE_STOP, step, first)
            self.assertLess(step.index(NATIVE_STOP), step.index("node "), first)


class Publishing(unittest.TestCase):
    def test_the_release_workflow_publishes_nothing(self):
        text = read(RELEASE)
        for words in ("gh release create", "release_tag", "RELEASE_TAG", "bogusyogi/rustright --target"):
            self.assertNotIn(words, text)

    def test_the_candidate_is_checked_after_it_is_finalized(self):
        step = [s for s in pwsh_steps(read(RELEASE)) if "direct-release-command.mjs" in s]
        self.assertEqual(len(step), 1)
        self.assertIn("check_release_files.py", step[0])
        self.assertGreater(step[0].index("check_release_files.py"), step[0].index("direct-release-command.mjs"))

    def test_releasing_md_says_the_cloud_workflow_does_not_publish(self):
        text = read(os.path.join(ROOT, "RELEASING.md"))
        section = text.split("## Cloud release", 1)[1].split("\n## ", 1)[0]
        self.assertIn("does not publish", section)
        self.assertIn("tools/release-local.mjs", section)


class CheckReleaseFiles(unittest.TestCase):
    def setUp(self):
        self.base = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.base, True)
        self.archives = os.path.join(self.base, "archives")
        self.direct = os.path.join(self.base, "direct-release")
        os.makedirs(self.archives)
        os.makedirs(self.direct)
        sums = {}
        for name in ARCHIVES:
            content = f"archive {name}".encode()
            with open(os.path.join(self.archives, name), "wb") as handle:
                handle.write(content)
            sums[name] = hashlib.sha256(content).hexdigest()
        self.sums_path = os.path.join(self.direct, "checksums.json")
        self.write_sums(sums)

    def write_sums(self, sums):
        with open(self.sums_path, "w", encoding="utf-8") as handle:
            json.dump({"assets": sums}, handle)

    def run_check(self):
        self.assertTrue(os.path.exists(CHECK), "check_release_files.py does not exist")
        return subprocess.run([sys.executable, CHECK, self.archives, self.sums_path], text=True, capture_output=True, timeout=60)

    def test_five_archives_each_with_its_digest_pass(self):
        done = self.run_check()
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_a_missing_archive_fails(self):
        os.remove(os.path.join(self.archives, ARCHIVES[3]))
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("missing an archive for linux-arm64.tar.gz", done.stderr)

    def test_an_archive_that_differs_from_its_digest_fails(self):
        with open(os.path.join(self.archives, ARCHIVES[0]), "wb") as handle:
            handle.write(b"changed")
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn(f"{ARCHIVES[0]} does not match", done.stderr)

    def test_an_archive_checksums_json_does_not_list_fails(self):
        sums = json.load(open(self.sums_path, encoding="utf-8"))["assets"]
        del sums[ARCHIVES[4]]
        self.write_sums(sums)
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn(f"{ARCHIVES[4]} is not listed", done.stderr)

    def test_a_sixth_archive_fails(self):
        with open(os.path.join(self.archives, f"rustright-{VERSION}-linux-x86_64-extra.tar.gz"), "wb") as handle:
            handle.write(b"extra")
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("not one of the five archives", done.stderr)

    def test_archives_of_two_versions_fail(self):
        other = os.path.join(self.archives, "rustright-0.6.5-macos-arm64.tar.gz")
        shutil.copy(os.path.join(self.archives, ARCHIVES[0]), other)
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("more than one version", done.stderr)

    def test_no_checksums_file_fails(self):
        os.remove(self.sums_path)
        done = self.run_check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("checksums.json is missing", done.stderr)


if __name__ == "__main__":
    unittest.main()
