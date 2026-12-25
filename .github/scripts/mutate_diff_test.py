"""Tests for mutate_diff.py (standard library unittest; run from .github/scripts)."""
import os
import tempfile
import unittest

import mutate_diff


DIFF = """diff --git a/x/a.go b/x/a.go
--- a/x/a.go
+++ b/x/a.go
@@ -3,0 +4,2 @@ func f() {
+\tif a == b {
+\t\treturn
@@ -9 +11 @@
-\told
+\tnew
"""


class AddedLines(unittest.TestCase):
    def test_added_lines_keep_their_new_file_numbers(self):
        self.assertEqual(
            mutate_diff.added_lines(DIFF),
            [("x/a.go", 4, "\tif a == b {"), ("x/a.go", 5, "\t\treturn"), ("x/a.go", 11, "\tnew")],
        )

    def test_deleted_file_adds_nothing(self):
        diff = "+++ /dev/null\n@@ -1,2 +0,0 @@\n-one\n-two\n"
        self.assertEqual(mutate_diff.added_lines(diff), [])


class MutateLine(unittest.TestCase):
    def test_condition_is_turned_round(self):
        self.assertEqual(mutate_diff.mutate_line("\tif a == b {"), ("condition", "\tif a != b {"))
        self.assertEqual(mutate_diff.mutate_line("\tx := a && b"), ("condition", "\tx := a || b"))
        self.assertEqual(mutate_diff.mutate_line("\tif n < 3 {"), ("condition", "\tif n >= 3 {"))

    def test_number_goes_up_by_one(self):
        self.assertEqual(mutate_diff.mutate_line("\tn := 3"), ("number", "\tn := 4"))

    def test_error_result_becomes_nil(self):
        self.assertEqual(mutate_diff.mutate_line("\treturn v, err"), ("return-err", "\treturn v, nil"))

    def test_bool_is_exchanged(self):
        self.assertEqual(mutate_diff.mutate_line("\tok := true"), ("bool", "\tok := false"))

    def test_bare_call_is_removed(self):
        self.assertEqual(mutate_diff.mutate_line("\tf.Close()"), ("call", ""))

    def test_assignment_is_not_a_bare_call(self):
        self.assertEqual(mutate_diff.mutate_line("\tv = f()"), (None, "no-kind"))

    def test_comments_braces_and_messages_are_skipped(self):
        self.assertEqual(mutate_diff.mutate_line("// a == b"), (None, "comment"))
        self.assertEqual(mutate_diff.mutate_line("}"), (None, "structure"))
        self.assertEqual(mutate_diff.mutate_line('\t"hello 3"'), (None, "message"))
        self.assertEqual(mutate_diff.mutate_line('import "os"'), (None, "structure"))
        self.assertEqual(mutate_diff.mutate_line("   "), (None, "blank"))

    def test_string_contents_are_not_mutated(self):
        self.assertEqual(mutate_diff.mutate_line('\ts := "x == y, 3, true"'), (None, "no-kind"))


class Plan(unittest.TestCase):
    def test_one_break_per_line_and_test_files_are_not_planned(self):
        diff = (
            "+++ b/pkg/a.go\n"
            "@@ -0,0 +1,2 @@\n"
            "+\tif a == 1 {\n"
            "+\t\tx := 2\n"
            "+++ b/pkg/a_test.go\n"
            "@@ -0,0 +1 @@\n"
            "+\tif a == 1 {\n"
        )
        plan = mutate_diff.make_plan(diff)
        self.assertEqual([p["line"] for p in plan["patches"]], [1, 2])
        self.assertEqual([p["kind"] for p in plan["patches"]], ["condition", "number"])
        self.assertEqual(plan["patches"][0]["package"], "./pkg")
        self.assertEqual(plan["skipped"], {"test-file": 1})


class ApplyAndRestore(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.mkdtemp()
        self.path = os.path.join(self.folder, "a.go")
        self.backup = os.path.join(self.folder, "backup.go")
        with open(self.path, "w", encoding="utf-8") as handle:
            handle.write("x := 3\ny := 4\n")

    def plan(self, old, new):
        return {"patches": [{"id": 1, "file": self.path, "line": 1, "kind": "number", "old": old, "new": new}]}

    def test_apply_then_restore_gives_back_the_original_bytes(self):
        patch = mutate_diff.apply_patch(self.plan("x := 3", "x := 4"), 1, self.backup)
        self.assertEqual(patch["kind"], "number")
        with open(self.path, encoding="utf-8") as handle:
            self.assertEqual(handle.read(), "x := 4\ny := 4\n")
        mutate_diff.restore(self.backup, self.path)
        with open(self.path, encoding="utf-8") as handle:
            self.assertEqual(handle.read(), "x := 3\ny := 4\n")

    def test_a_changed_line_is_refused(self):
        with self.assertRaises(ValueError):
            mutate_diff.apply_patch(self.plan("zzz", "zzz"), 1, self.backup)


if __name__ == "__main__":
    unittest.main()
