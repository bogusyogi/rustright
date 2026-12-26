"""Tests for the one reader of the release pins (P098, 26 December 2026). Run: python3 -m unittest <this file>."""
import json
import os
import shutil
import subprocess
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SCRIPT = os.path.join(ROOT, ".github", "scripts", "rightkit-release-version.mjs")
NODE = shutil.which("node")


def read(path):
    with open(os.path.join(ROOT, path), encoding="utf-8") as handle:
        return handle.read()


def read_pin(config_text, *args):
    """Runs the script in a folder that holds only this config, as the workflow runs it in the repository root."""
    with tempfile.TemporaryDirectory() as folder:
        with open(os.path.join(folder, "right-release.config.mjs"), "w", encoding="utf-8") as handle:
            handle.write(config_text)
        return subprocess.run([NODE, SCRIPT, *args], cwd=folder, text=True, capture_output=True, timeout=60)


def config_with(rightkit):
    literal = "undefined" if rightkit is None else json.dumps(rightkit)
    return f"export default {{ version: \"1.2.3\", rightkitRelease: {literal} }};\n"


class P098Workflow(unittest.TestCase):
    def test_both_release_jobs_read_the_pin_through_the_script(self):
        text = read(".github/workflows/release.yml")
        self.assertEqual(text.count("rightkit-release-version.mjs rightkitRelease"), 2)  # sign-macos and finalize-and-publish
        self.assertEqual(text.count("rightkit-release-version.mjs version"), 0)  # build-natives builds at the commit and needs no version
        self.assertNotRegex(text, r"@rightkit/release@\d")  # each install takes the script's pin, never a version written here

    def test_no_job_reads_a_pin_through_an_inline_node_expression(self):
        self.assertNotIn("node -e", read(".github/workflows/release.yml"))
        self.assertNotIn("m.default.rightkitRelease", read(".github/workflows/release.yml"))

    def test_the_windows_job_refuses_an_empty_or_odd_pin_before_npm(self):
        text = read(".github/workflows/release.yml")
        self.assertLess(text.index("rightkit-release-version.mjs rightkitRelease"), text.index("npm --prefix $rkDir"))
        self.assertIn("$LASTEXITCODE -ne 0", text)


@unittest.skipUnless(NODE, "node is not installed on this machine")
class P098Script(unittest.TestCase):
    def test_a_semver_pin_is_printed_and_exits_zero(self):
        done = read_pin(config_with("0.6.104"), "rightkitRelease")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, "0.6.104\n")

    def test_the_version_field_is_read_the_same_way(self):
        done = read_pin(config_with("0.6.104"), "version")
        self.assertEqual((done.returncode, done.stdout), (0, "1.2.3\n"))

    def test_a_pin_that_is_not_x_y_z_is_red(self):
        for bad in ["", "0.6", "latest", "^0.6.104", "0.6.104-beta", "0.6.x", " 0.6.104"]:
            with self.subTest(pin=bad):
                done = read_pin(config_with(bad), "rightkitRelease")
                self.assertEqual(done.returncode, 1, f"{bad!r} was accepted: {done.stdout!r}")
                self.assertEqual(done.stdout, "")
                self.assertIn("is not x.y.z", done.stderr)

    def test_a_missing_pin_is_red_and_prints_nothing(self):
        done = read_pin(config_with(None), "rightkitRelease")
        self.assertEqual((done.returncode, done.stdout), (1, ""))
        self.assertIn("is not x.y.z", done.stderr)

    def test_an_unknown_field_is_refused_before_the_config_is_read(self):
        done = read_pin(config_with("0.6.104"), "latest")
        self.assertEqual((done.returncode, done.stdout), (2, ""))
        self.assertIn("usage:", done.stderr)


if __name__ == "__main__":
    unittest.main()
