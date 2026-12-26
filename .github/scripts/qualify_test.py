"""Tests for qualify.py and the consolidated workflow it serves (26 December 2026). Run: python3 -m unittest <this file>."""
import collections
import json
import os
import pathlib
import re
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import qualify as q  # noqa: E402

ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
WORKFLOW = os.path.join(HERE, "..", "workflows", "consolidated-gate-qualification.yml")
SCOPE = os.path.join(ROOT, "qualification-gate", "src", "scope_test.go")
MAIN = "refs/heads/main"
BRANCH = "refs/heads/watchdog/step-zero"
EXAMPLE = {"systems": ["linux"], "part": "small", "test": "TestP045"}


def read(path):
    with open(path, encoding="utf-8") as stream:
        return stream.read()


def job_blocks(text):
    """The text under each job key of the jobs mapping."""
    jobs = text.split("\njobs:\n", 1)[1]
    parts = re.split(r"(?m)^  ([A-Za-z][\w-]*):\n", jobs)
    return {parts[index]: parts[index + 1] for index in range(1, len(parts), 2)}


def events(*items):
    return "\n".join(json.dumps(item) for item in items)


class Repo:
    """A scratch checkout: optional qualify.json and e2e test files."""

    def __init__(self, request=None, tests=("TestAlpha", "TestBeta", "TestGamma", "TestDelta")):
        self.root = tempfile.mkdtemp(prefix="qualify-test-")
        self.out = os.path.join(self.root, "github-output")
        os.makedirs(os.path.join(self.root, ".github"))
        os.makedirs(os.path.join(self.root, q.E2E))
        if request is not None:
            with open(os.path.join(self.root, ".github", "qualify.json"), "w", encoding="utf-8") as stream:
                stream.write(request if isinstance(request, str) else json.dumps(request))
        body = "".join(f"func {name}(t *testing.T) {{\n}}\n" for name in tests)
        with open(os.path.join(self.root, q.E2E, "journey_test.go"), "w", encoding="utf-8") as stream:
            stream.write("package e2e\n\n" + body)

    def plan(self, ref=BRANCH):
        os.environ["GITHUB_OUTPUT"] = self.out
        try:
            q.plan(self.root, ref)
        finally:
            del os.environ["GITHUB_OUTPUT"]
        values = dict(line.split("=", 1) for line in read(self.out).splitlines())
        return values["has_file"], json.loads(values["matrix"])["include"]

    def close(self):
        shutil.rmtree(self.root, ignore_errors=True)


class Letter_A(unittest.TestCase):
    def test_without_a_file_every_part_runs_on_all_three_systems(self):
        repo = Repo()
        try:
            has_file, include = repo.plan()
        finally:
            repo.close()
        self.assertEqual("false", has_file)
        self.assertEqual(3 * (1 + q.PIECES), len(include))
        self.assertEqual({"ubuntu-latest", "macos-latest", "windows-latest"}, {job["os"] for job in include})
        self.assertEqual(q.PIECES, sum(1 for job in include if job["part"] == "e2e" and job["os"] == "ubuntu-latest"))
        self.assertEqual(1, sum(1 for job in include if job["part"] == "small" and job["os"] == "ubuntu-latest"))

    def test_without_a_file_the_verdict_is_green_only_when_every_job_succeeded(self):
        final = job_blocks(read(WORKFLOW))["verdict"]
        self.assertIn("needs.plan.outputs.has_file != 'true'", final)
        self.assertIn('test "$PLAN_RESULT" = success && test "$TEST_RESULT" = success', final)


class Letter_B(unittest.TestCase):
    def test_the_example_file_is_accepted_and_hands_one_job(self):
        repo = Repo(EXAMPLE)
        try:
            has_file, include = repo.plan()
        finally:
            repo.close()
        self.assertEqual("true", has_file)
        self.assertEqual([("linux", "ubuntu-latest", "small", "TestP045")],
                         [(job["system"], job["os"], job["part"], job["test"]) for job in include])

    def test_every_part_and_the_systems_are_accepted(self):
        self.assertEqual(["ubuntu-latest", "windows-latest", "macos-latest"],
                         [q.SYSTEMS[name] for name in ("linux", "windows", "macos")])
        for request in ({"systems": ["windows", "macos"], "part": "small"},
                        {"systems": ["linux"], "part": "e2e", "piece": q.PIECES},
                        {"systems": ["linux"], "part": "one", "test": "TestAlpha", "package": "./e2e"},
                        {"systems": ["macos"], "part": "one", "test": "TestP045", "package": "."}):
            self.assertIsNotNone(q.check_request(request), request)

    def test_unknown_words_extra_fields_and_empty_lists_are_refused_with_a_sentence(self):
        bad = [
            {"systems": ["freebsd"], "part": "small"},
            {"systems": [], "part": "small"},
            {"part": "small"},
            {"systems": ["linux"], "part": "big"},
            {"systems": ["linux"], "part": "small", "extra": 1},
            {"systems": ["linux", "linux"], "part": "small"},
            {"systems": ["linux"], "part": "e2e"},
            {"systems": ["linux"], "part": "e2e", "piece": q.PIECES + 1},
            {"systems": ["linux"], "part": "e2e", "piece": True},
            {"systems": ["linux"], "part": "e2e", "piece": 1, "test": "TestAlpha"},
            {"systems": ["linux"], "part": "one", "test": "TestAlpha"},
            {"systems": ["linux"], "part": "one", "test": "TestAlpha", "package": "./cmd"},
            {"systems": ["linux"], "part": "small", "test": "notATest"},
            {"systems": ["linux"], "part": "small", "package": "."},
            ["linux"],
        ]
        for data in bad:
            with self.assertRaises(q.Refused, msg=str(data)) as caught:
                q.check_request(data)
            self.assertGreater(len(str(caught.exception)), 15)
        repo = Repo("{not json")
        try:
            with self.assertRaises(q.Refused):
                repo.plan()
        finally:
            repo.close()


class Letter_C(unittest.TestCase):
    def test_a_name_that_matches_no_test_is_red(self):
        package_only = events({"Action": "pass", "Package": "x"})
        items, _ = q.read_events(package_only)
        self.assertTrue(q.verdict(items, 0, ["TestNope"], "linux"))
        passing, _ = q.read_events(events({"Action": "run", "Test": "TestP045"},
                                          {"Action": "pass", "Test": "TestP045"}))
        self.assertEqual([], q.verdict(passing, 0, ["TestP045"], "linux"))
        skipped, _ = q.read_events(events({"Action": "skip", "Test": "TestP045"}))
        self.assertTrue(q.verdict(skipped, 0, ["TestP045"], "linux"))

    def test_zero_tests_is_red_for_every_part(self):
        items, _ = q.read_events(events({"Action": "pass", "Package": "x"}))
        self.assertTrue(q.verdict(items, 0, [], "linux"))
        self.assertTrue(q.verdict([], 0, [], "linux"))
        self.assertEqual([], q.verdict(q.read_events(events({"Action": "pass", "Test": "TestA"}))[0], 0, [], "linux"))

    def test_a_failure_or_a_non_zero_exit_is_red(self):
        failing, _ = q.read_events(events({"Action": "pass", "Test": "TestA"}, {"Action": "fail", "Test": "TestA"}))
        self.assertTrue(q.verdict(failing, 0, [], "linux"))
        passing, _ = q.read_events(events({"Action": "pass", "Test": "TestA"}))
        self.assertTrue(q.verdict(passing, 1, [], "linux"))
        garbled, problems = q.read_events("not json")
        self.assertTrue(problems and garbled == [])

    def test_the_run_pattern_is_anchored_and_names_the_test(self):
        self.assertEqual((False, ["./e2e"], "^(TestP045)$", ["TestP045"]),
                         q.command({"systems": ["linux"], "part": "one", "piece": None, "test": "TestP045",
                                    "package": "./e2e"}, []))
        vet, packages, pattern, must = q.command({"systems": ["linux"], "part": "small", "piece": None,
                                                  "test": "TestP045", "package": None}, [])
        self.assertTrue(vet)
        self.assertEqual("^(TestP045)$", pattern)
        self.assertEqual(q.PACKAGES[:2], tuple(packages))


class Letter_D(unittest.TestCase):
    def test_every_test_function_is_in_exactly_one_part(self):
        tests = q.list_tests(ROOT, "linux")
        self.assertGreater(len(tests), 0)
        counts = collections.Counter(name for piece in q.split(tests) for name in piece)
        self.assertEqual(set(tests), set(counts))
        self.assertEqual([1] * len(tests), [counts[name] for name in tests])

    def test_a_new_test_function_falls_into_a_part_at_run_time(self):
        repo = Repo(tests=("TestAlpha", "TestBeta", "TestGamma", "TestDelta", "TestNewOne"))
        try:
            tests = q.list_tests(repo.root, "linux")
        finally:
            repo.close()
        self.assertIn("TestNewOne", tests)
        self.assertEqual(1, sum("TestNewOne" in piece for piece in q.split(tests)))

    def test_every_job_has_a_timeout_of_at_most_sixty_minutes(self):
        jobs = job_blocks(read(WORKFLOW))
        self.assertEqual({"plan", "test", "verdict"}, set(jobs))
        for name, body in jobs.items():
            found = re.search(r"(?m)^    timeout-minutes: (\d+)$", body)
            self.assertIsNotNone(found, name)
            self.assertLessEqual(int(found.group(1)), 60, name)

    def test_each_part_is_expected_under_forty_five_minutes(self):
        self.assertIn("timeout-minutes: 45", job_blocks(read(WORKFLOW))["test"])


class Letter_E(unittest.TestCase):
    def test_the_last_job_needs_every_other_job_and_always_runs(self):
        final = job_blocks(read(WORKFLOW))["verdict"]
        self.assertRegex(final, r"(?m)^    needs: \[plan, test\]$")
        self.assertRegex(final, r"(?m)^    if: always\(\)$")

    def test_with_a_file_the_last_job_fails_on_purpose(self):
        final = job_blocks(read(WORKFLOW))["verdict"]
        self.assertRegex(final, r"if: \$\{\{ needs\.plan\.outputs\.has_file == 'true' \}\}\n(?:.*\n)*?\s+exit 1")
        self.assertIn("partial run, never a pass", final)


class Letter_F(unittest.TestCase):
    def test_on_main_the_file_is_refused(self):
        repo = Repo(EXAMPLE)
        try:
            for ref in (MAIN, "main"):
                with self.assertRaises(q.Refused) as caught:
                    repo.plan(ref)
                self.assertIn("main", str(caught.exception))
            has_file, _ = repo.plan(BRANCH)
            self.assertEqual("true", has_file)
        finally:
            repo.close()

    def test_the_plan_job_runs_the_script_on_the_checked_out_commit(self):
        plan = job_blocks(read(WORKFLOW))["plan"]
        self.assertIn("ref: ${{ inputs.expected_sha }}", plan)
        self.assertIn("python3 .github/scripts/qualify.py plan --root .", plan)


class Letter_G(unittest.TestCase):
    def test_gate_can_start_the_workflow(self):
        text = read(WORKFLOW)
        self.assertRegex(text, r"(?m)^run-name: .*\$\{\{ inputs\.request_id \}\}")
        self.assertRegex(text, r"(?m)^on:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n")
        on_block = text.split("\non:\n", 1)[1].split("\nrun-name:", 1)[0]
        self.assertEqual(["workflow_dispatch"], re.findall(r"(?m)^  (\S+):$", on_block))
        self.assertIn("\npermissions:\n  contents: read\n", text)


class Letter_H(unittest.TestCase):
    def test_the_gate_size_limit_leaves_no_room(self):
        # TestScopeSize refuses a Gate over the limit; a limit far above the real size would refuse nothing (26 December 2026).
        src = pathlib.Path(ROOT, "qualification-gate", "src")
        limit = int(re.search(r"(?m)^\tconst limit = (\d+)$", (src / "scope_test.go").read_text(encoding="utf-8"))[1])
        files = [*src.glob("*.go"), *(src / "internal").rglob("*.go")]
        lines = sum(f.read_bytes().count(b"\n") for f in files if not f.name.endswith("_test.go"))
        self.assertLessEqual(limit - lines, 100, f"the limit is {limit}, Gate has {lines} lines: lower it")

class NamesAndLogs(unittest.TestCase):
    def test_a_test_with_another_parameter_name_is_in_the_split(self):
        self.assertEqual(q.TEST_FUNC.findall("func TestA(t *testing.T) {\nfunc TestB(tt *testing.T) {\nfunc TestMain(m *testing.M) {\n"), ["TestA", "TestB"])

    def test_the_windows_stand_in_tests_run_and_may_not_skip(self):
        # 26 December 2026: their stand-ins are programs on Windows now (writeFakeTool), so a skip there is red.
        for name in ("TestStageTwoKeysHoldTheCompilersStageOneAsksNone", "TestAPinnedToolchainIsInstalledOnceAndNoStepInstallsOne", "TestPlanningDoesNotStartAGitProcessPerCheck"):
            self.assertNotIn(name, q.MAY_SKIP["windows"])
            self.assertTrue(q.verdict(q.read_events(events({"Action": "skip", "Test": name}))[0], 0, [], "windows"))

    def test_a_skip_nobody_allowed_is_red_and_the_allowed_ones_exist(self):
        both = lambda name: q.read_events(events({"Action": "pass", "Test": "TestA"}, {"Action": "skip", "Test": name}))[0]
        allowed = q.MAY_SKIP["windows"][0]
        self.assertEqual([], q.verdict(both(allowed), 0, [], "windows"))
        self.assertTrue(q.verdict(both(allowed), 0, [], "linux"))
        self.assertTrue(q.verdict(both("TestB"), 0, [], "windows"))
        self.assertTrue(q.verdict(both("TestB/a_step"), 0, [], "windows"))
        gate = os.path.join(ROOT, q.GATE)
        text = "".join(read(os.path.join(d, f)) for d in (gate, os.path.join(gate, "e2e")) for f in os.listdir(d) if f.endswith("_test.go"))
        for name in q.MAY_SKIP["windows"]:
            top, _, step = name.partition("/")
            self.assertIn("func " + top + "(", text)
            self.assertIn(step.replace("_", " "), text)


class SeveralNames(unittest.TestCase):
    def test_every_named_test_must_pass(self):
        request = q.check_request({"systems": ["linux"], "part": "one", "package": "./e2e", "test": ["TestA", "TestB"]})
        _, packages, pattern, must = q.command(request, [])
        self.assertEqual((packages, pattern, must), (["./e2e"], "^(TestA|TestB)$", ["TestA", "TestB"]))
        one = q.read_events(events({"Action": "pass", "Test": "TestA"}))[0]
        self.assertTrue(q.verdict(one, 0, must, "linux"))
        self.assertEqual("TestA and 1 more", q.matrix_for(request)["include"][0]["name"])

    def test_a_list_with_something_else_is_refused(self):
        for bad in ([], ["TestA", "x|y"], [1], ["TestA", None], {}):
            with self.assertRaises(q.Refused):
                q.check_request({"systems": ["linux"], "part": "one", "package": "./e2e", "test": bad})

if __name__ == "__main__":
    unittest.main()
