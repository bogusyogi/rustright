"""Tests for run_script_tests.py itself (26 December 2026): a skipped test ends the runner with 1; a run without a skip ends with 0.
Each case runs the runner on a temporary folder of its own, so the forced skip is never part of the list it guards."""
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

RUNNER = os.path.join(os.path.dirname(os.path.abspath(__file__)), "run_script_tests.py")


def run_on(files):
    folder = tempfile.mkdtemp(prefix="runner-check-")
    try:
        for name, text in files.items():
            with open(os.path.join(folder, name), "w", encoding="utf-8") as handle:
                handle.write(text)
        return subprocess.run([sys.executable, RUNNER, "*_test.py", folder], text=True, capture_output=True, timeout=120)
    finally:
        shutil.rmtree(folder, ignore_errors=True)


class TheRunnerRefusesASkip(unittest.TestCase):
    def test_a_forced_skip_ends_the_runner_with_1_and_is_named(self):
        done = run_on({"forced_skip_test.py": "import unittest\n\n\nclass Forced(unittest.TestCase):\n"
                                              "    def test_skips(self):\n        self.skipTest('forced for the runner test')\n"})
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("1 skipped", done.stdout)
        self.assertIn("skipped and not allowed", done.stderr)
        self.assertIn("forced for the runner test", done.stderr)

    def test_a_run_without_a_skip_ends_with_0(self):
        done = run_on({"passing_test.py": "import unittest\n\n\nclass Passing(unittest.TestCase):\n"
                                          "    def test_passes(self):\n        self.assertTrue(True)\n"})
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("0 skipped", done.stdout)

    def test_a_run_that_finds_no_test_ends_with_1(self):
        done = run_on({"notes.txt": "no tests here\n"})
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("0 tests", done.stdout)
        self.assertIn("zero tests is a failure", done.stderr)

    def test_a_pattern_that_matches_no_file_ends_with_1(self):
        folder = tempfile.mkdtemp(prefix="runner-check-")
        try:
            with open(os.path.join(folder, "passing_test.py"), "w", encoding="utf-8") as handle:
                handle.write("import unittest\n\n\nclass Passing(unittest.TestCase):\n"
                             "    def test_passes(self):\n        self.assertTrue(True)\n")
            miss = subprocess.run([sys.executable, RUNNER, "renamed_*.py", folder], text=True, capture_output=True, timeout=120)
        finally:
            shutil.rmtree(folder, ignore_errors=True)
        self.assertEqual(miss.returncode, 1, miss.stdout + miss.stderr)
        self.assertIn("zero tests is a failure", miss.stderr)


if __name__ == "__main__":
    unittest.main()
