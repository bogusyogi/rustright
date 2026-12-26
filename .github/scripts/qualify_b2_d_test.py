"""Tests for the build constraints of qualify.py and the per-system duties of each job (26 December 2026). Run: python3 -m unittest <this file>."""
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import qualify as q  # noqa: E402


def make_root(test, files):
    """A repository folder holding the given Go files under qualification-gate/src (path relative to it -> text)."""
    root = tempfile.mkdtemp(prefix="qualify-b2-d-")
    test.addCleanup(shutil.rmtree, root, True)
    for folder in (q.E2E, q.GATE, os.path.join(q.GATE, "internal")):
        os.makedirs(os.path.join(root, folder), exist_ok=True)
    for name, text in files.items():
        with open(os.path.join(root, q.GATE, name), "w", encoding="utf-8") as handle:
            handle.write(text)
    return root


def func(name):
    return f"package e2e_test\n\nimport \"testing\"\n\nfunc {name}(t *testing.T) {{}}\n"


def tagged(tag, name):
    return f"//go:build {tag}\n\npackage e2e_test\n\nimport \"testing\"\n\nfunc {name}(t *testing.T) {{}}\n"


def events(*items):
    return "\n".join(json.dumps(item) for item in items)


class BuildConstraintsDecideWhatASystemCompiles(unittest.TestCase):
    def test_a_test_file_named_for_windows_is_not_compiled_on_linux_and_is_on_windows(self):
        root = make_root(self, {"e2e/a_windows_test.go": func("TestOnlyWindows"), "e2e/b_test.go": func("TestBoth")})
        self.assertEqual(["TestBoth"], q.list_tests(root, "linux"))
        self.assertEqual(["TestBoth", "TestOnlyWindows"], q.list_tests(root, "windows"))

    def test_a_build_tag_is_read_and_a_unix_name_is_no_constraint_in_go(self):
        root = make_root(self, {
            "e2e/c_test.go": tagged("!windows", "TestNotOnWindows"),
            "e2e/d_unix_test.go": func("TestUnixNameOnly"),
        })
        self.assertEqual(["TestNotOnWindows", "TestUnixNameOnly"], q.list_tests(root, "linux"))
        self.assertEqual(["TestUnixNameOnly"], q.list_tests(root, "windows"))

    def test_an_unknown_build_tag_is_refused_and_not_guessed(self):
        root = make_root(self, {"e2e/e_test.go": tagged("ignore", "TestIgnored"), "e2e/f_test.go": func("TestPlain")})
        with self.assertRaises(q.Refused) as refused:
            q.list_tests(root, "linux")
        self.assertIn("ignore", str(refused.exception))

    def test_the_small_part_reads_the_root_and_internal_packages_the_same_way(self):
        root = make_root(self, {"g_windows_test.go": func("TestRootWindows"), "h_test.go": func("TestRootAll")})
        os.makedirs(os.path.join(root, q.GATE, "internal", "deep"))
        with open(os.path.join(root, q.GATE, "internal", "deep", "i_linux_test.go"), "w", encoding="utf-8") as handle:
            handle.write(func("TestDeepLinux"))
        self.assertEqual(["TestRootAll", "TestRootWindows"], q.small_tests(root, "windows"))
        self.assertEqual(["TestDeepLinux", "TestRootAll"], q.small_tests(root, "linux"))


class EveryListedTestIsDemanded(unittest.TestCase):
    def test_an_end_to_end_piece_names_every_test_it_must_see_pass(self):
        tests = [f"TestT{index}" for index in range(7)]
        _, _, pattern, must = q.command({"systems": ["linux"], "part": "e2e", "piece": 2, "test": None, "package": None}, tests)
        self.assertEqual(q.split(tests)[1], must)
        self.assertTrue(must)
        self.assertEqual("^(" + "|".join(must) + ")$", pattern)

    def test_the_small_part_names_every_compiled_test_when_none_is_named(self):
        _, _, pattern, must = q.command({"systems": ["windows"], "part": "small", "piece": None, "test": None, "package": None},
                                        ["TestX", "TestY"])
        self.assertIsNone(pattern)
        self.assertEqual(["TestX", "TestY"], must)

    def test_a_listed_test_that_skips_here_but_may_skip_here_is_green(self):
        allowed = q.MAY_SKIP["windows"][0]
        items = q.read_events(events({"Action": "pass", "Test": "TestA"}, {"Action": "skip", "Test": allowed}))[0]
        self.assertEqual([], q.verdict(items, 0, ["TestA", allowed], "windows"))

    def test_a_listed_test_that_did_not_run_is_red(self):
        items = q.read_events(events({"Action": "pass", "Test": "TestA"}))[0]
        self.assertTrue(q.verdict(items, 0, ["TestA", "TestMissing"], "linux"))


class ThePlanNamesWhatASystemDoesNotCompile(unittest.TestCase):
    def test_the_plan_lines_name_the_tests_a_system_leaves_out(self):
        root = make_root(self, {"e2e/a_windows_test.go": func("TestOnlyWindows"), "e2e/b_test.go": func("TestBoth")})
        lines = q.compiled_report(root)
        self.assertIn("qualify: linux compiles 1 end-to-end tests and does not compile 1: TestOnlyWindows", lines)
        self.assertIn("qualify: windows compiles 2 end-to-end tests and does not compile 0", lines)


if __name__ == "__main__":
    unittest.main()
