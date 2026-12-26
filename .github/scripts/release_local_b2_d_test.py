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
