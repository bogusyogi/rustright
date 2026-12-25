"""Tests for the mutate part of qualify.py: the subject of a break, its targeted tests, the pieces, the budget and the
results file (26 December 2026). Run: python3 -m unittest <this file>."""
import contextlib
import io
import json
import os
import tempfile
import unittest

import qualify as q

GO_SOURCE = [
    "package e2e",
    "",
    "var counter = 1",
    "",
    "func (r *Runner) Dispatch(a int) int {",
    "\tif a == 1 {",
    "\t\treturn 2",
    "\t}",
    "\treturn 3",
    "}",
    "",
    "var after = 4",
    "x := 5",
]

TEST_FILE = """package e2e

func TestDispatchRuns(t *testing.T) {
	Dispatch(1)
}

func TestOther(t *testing.T) {
	runner := 1
}

func helper() {
	Dispatch(2)
}

func TestDispatchHelperUse(t *testing.T) {
	helper()
}
"""


class Subject(unittest.TestCase):
    def test_a_line_inside_a_method_belongs_to_that_method(self):
        self.assertEqual(q.subject_of(GO_SOURCE, 6), "Dispatch")

    def test_a_package_level_line_has_no_subject(self):
        self.assertIsNone(q.subject_of(GO_SOURCE, 3))
        self.assertIsNone(q.subject_of(GO_SOURCE, 13))

    def test_a_line_after_a_top_level_closing_brace_has_no_subject(self):
        self.assertIsNone(q.subject_of(GO_SOURCE, 12))


class TargetedTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__("shutil").rmtree(self.folder, ignore_errors=True))
        with open(os.path.join(self.folder, "dispatch_test.go"), "w", encoding="utf-8") as handle:
            handle.write(TEST_FILE)

    def test_only_tests_whose_own_body_mentions_the_subject_are_named(self):
        self.assertEqual(q.tests_for(self.folder, "Dispatch"), ["TestDispatchRuns"])

    def test_the_subject_is_matched_as_a_whole_word(self):
        self.assertEqual(q.tests_for(self.folder, "run"), [])

    def test_no_subject_names_no_test(self):
        self.assertEqual(q.tests_for(self.folder, None), [])


class Pieces(unittest.TestCase):
    def test_every_break_lands_in_exactly_one_piece_and_the_pieces_are_even(self):
        patches = [{"id": number} for number in range(1, 325)]
        members = [[patch["id"] for patch in q.piece_members(patches, number, 12)] for number in range(1, 13)]
        flat = [identifier for piece in members for identifier in piece]
        self.assertEqual(sorted(flat), list(range(1, 325)))
        self.assertEqual({len(piece) for piece in members}, {27})

    def test_the_default_is_twelve_pieces_and_a_piece_is_named_by_its_number(self):
        request = q.check_request({"systems": ["linux"], "part": "mutate"})
        self.assertEqual(request["pieces"], 12)
        jobs = q.jobs_for(request)
        self.assertEqual([job["piece"] for job in jobs], list(range(1, 13)))
        self.assertEqual({job["pieces"] for job in jobs}, {12})
        self.assertEqual(q.label(jobs[0]), "mutate 1 of 12")

    def test_the_count_in_qualify_json_is_used(self):
        request = q.check_request({"systems": ["linux"], "part": "mutate", "pieces": 7})
        self.assertEqual(len(q.jobs_for(request)), 7)
        self.assertEqual(len(q.matrix_for(request)["include"]), 7)


class Refusals(unittest.TestCase):
    def test_a_count_outside_the_limit_or_not_a_whole_number_is_refused(self):
        for bad in [0, q.MUTATE_MAX_PIECES + 1, "3", True, 2.5]:
            with self.subTest(pieces=bad), self.assertRaises(q.Refused):
                q.check_request({"systems": ["linux"], "part": "mutate", "pieces": bad})

    def test_pieces_is_refused_for_the_other_parts(self):
        for part, extra in [("small", {}), ("e2e", {"piece": 1}), ("one", {"test": "TestP045", "package": "."})]:
            with self.subTest(part=part), self.assertRaises(q.Refused):
                q.check_request({"systems": ["linux"], "part": part, "pieces": 4, **extra})

    def test_a_piece_beyond_the_count_is_refused(self):
        with self.assertRaises(q.Refused):
            q.check_request({"systems": ["linux"], "part": "mutate", "piece": 13})
        self.assertEqual(q.check_request({"systems": ["linux"], "part": "mutate", "piece": 12})["piece"], 12)

    def test_mutate_runs_on_linux_only_and_names_no_test_or_package(self):
        with self.assertRaises(q.Refused):
            q.check_request({"systems": ["windows"], "part": "mutate"})
        with self.assertRaises(q.Refused):
            q.check_request({"systems": ["linux"], "part": "mutate", "package": "."})


class Budget(unittest.TestCase):
    def test_no_new_break_starts_once_the_budget_is_spent(self):
        self.assertFalse(q.over_budget(0, q.MUTATE_BUDGET - 1))
        self.assertTrue(q.over_budget(0, q.MUTATE_BUDGET))

    def test_the_budget_plus_the_longest_break_stays_under_thirty_minutes(self):
        worst_break = q.MUTATE_BUILD_WAIT + q.MUTATE_TARGET_WAIT + q.MUTATE_PACKAGE_WAIT
        self.assertLessEqual(q.MUTATE_BUDGET + worst_break, 30 * 60)


class Results(unittest.TestCase):
    def test_each_result_is_on_its_own_line_as_soon_as_it_is_recorded(self):
        folder = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__("shutil").rmtree(folder, ignore_errors=True))
        path = os.path.join(folder, "mutate-piece-1.jsonl")
        shown = io.StringIO()
        with contextlib.redirect_stdout(shown):
            q.record_result(path, {"id": 1, "verdict": "noticed"})
            with open(path, encoding="utf-8") as handle:
                self.assertEqual(len(handle.read().splitlines()), 1)
            q.record_result(path, {"id": 2, "verdict": "unnoticed"})
        with open(path, encoding="utf-8") as handle:
            lines = [json.loads(line) for line in handle.read().splitlines()]
        self.assertEqual([line["id"] for line in lines], [1, 2])
        self.assertIn("mutate result:", shown.getvalue())


class OnePieceOfMany(unittest.TestCase):
    def test_a_request_for_one_piece_makes_one_job_that_knows_how_many_there_are(self):
        with tempfile.TemporaryDirectory() as root:
            os.makedirs(os.path.join(root, ".github"))
            with open(os.path.join(root, ".github", "qualify.json"), "w", encoding="utf-8") as f:
                f.write('{"systems": ["linux"], "part": "mutate", "pieces": 12, "piece": 2}')
            matrix = q.matrix_for(q.read_request(root, "refs/heads/some-branch"))["include"]
        self.assertEqual([(2, 12)], [(entry["piece"], entry["pieces"]) for entry in matrix])


if __name__ == "__main__":
    unittest.main()
