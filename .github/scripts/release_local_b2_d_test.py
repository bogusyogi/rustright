import os
import re
import unittest

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")


def read(path):
    with open(os.path.join(ROOT, path), encoding="utf-8") as handle:
        return handle.read()


class ReleaseLocalVersionAndCheckoutTest(unittest.TestCase):
    # 26 December 2026: a release whose config said 0.6.40 shipped a gate that said 0.6.39, because only the config was raised.

    def test_the_gate_version_and_the_release_config_are_one_number(self):
        cli = re.search(r'var version = "([^"]+)"', read("qualification-gate/src/cli.go"))
        config = re.search(r'const VERSION = "([^"]+)";', read("right-release.config.mjs"))
        self.assertIsNotNone(cli)
        self.assertIsNotNone(config)
        self.assertEqual(cli.group(1), config.group(1))

    def test_release_local_refuses_before_the_build_when_the_two_versions_differ(self):
        text = read("tools/release-local.mjs")
        self.assertIn("qualification-gate/src/cli.go", text)
        self.assertRegex(text, r'var version = "\(\[\^"\]\+\)"')
        build = text.index('step("build the five natives')
        refusal = text.index("the gate's version")
        self.assertLess(refusal, build)
        self.assertIn("right-release.config.mjs", text[refusal - 400:refusal + 400])

    def test_release_local_runs_the_built_mac_binary_and_checks_its_version_and_commit(self):
        text = read("tools/release-local.mjs")
        build = text.index('step("build the five natives')
        sign = text.index('step("sign and notarize the macOS binaries')
        between = text[build:sign]
        self.assertIn('"macos-arm64", "bin", "gate"', between)
        self.assertIn('["version"]', between)
        self.assertIn("simple-gate ${version} ${sha}", between)


class ReleasingNotesTest(unittest.TestCase):
    # RELEASING.md:50 said the cloud rehearsal keeps nothing; release.yml keeps two artifacts for one day.

    def test_releasing_says_what_the_rehearsal_keeps_and_not_that_it_keeps_nothing(self):
        text = read("RELEASING.md")
        self.assertNotIn("keeps nothing", text)
        self.assertIn("retention-days: 1", text)
        self.assertIn("finalize", text)
        self.assertNotIn("finalize-and-publish", text)


if __name__ == "__main__":
    unittest.main()
