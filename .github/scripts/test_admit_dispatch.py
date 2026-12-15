"""Local binding checks. These fixtures cannot establish a hosted dispatch."""
import json
import unittest

from admit_dispatch import check


class Admission(unittest.TestCase):
    def setUp(self):
        self.env = dict(REQUEST_ID="r123", GITHUB_REPOSITORY="org/app", GITHUB_EVENT_NAME="workflow_dispatch",
                        GITHUB_RUN_ATTEMPT="1", GITHUB_RUN_ID="402", GITHUB_REF="refs/heads/main",
                        EXPECTED_SHA="a"*40, EXPECTED_TREE="b"*40, GITHUB_SHA="a"*40, ENGINE_SHA="c"*40,
                        GITHUB_WORKFLOW_REF="org/app/.github/workflows/ci.yml@refs/heads/main")
        self.start = dict(schema="rightkit.gate-start/1", request_id="r123", repo="org/app", sha="a"*40,
                          tree="b"*40, run=dict(id=402, attempt=1), workflow=".github/workflows/ci.yml",
                          ref="refs/heads/main")
        self.pointer = dict(ref="refs/rightkit-gate-starts/r123", object=dict(sha="d"*40, type="commit"))
        self.record = dict(tree=dict(sha="b"*40), sha="d"*40, parents=[])
        self.reads = []

    def read(self, path):
        self.reads.append(path)
        if path == "repos/org/app/git/ref/rightkit-gate-starts/r123":
            return self.pointer
        self.assertEqual(path, "repos/org/app/git/commits/" + "d"*40)
        return dict(self.record, message=json.dumps(self.start))

    def test_gate_writes_after_the_run_starts(self):
        attempts = []
        def delayed(path):
            if not attempts:
                raise RuntimeError("not written yet")
            return self.read(path)
        self.assertEqual(check(self.env, delayed, attempts.append), "ci.yml")
        self.assertEqual(attempts, [5])
        self.assertEqual(len(self.reads), 2)

    def test_request_never_bound(self):
        attempts = []
        def unavailable(_):
            raise RuntimeError("not written")
        with self.assertRaises(RuntimeError):
            check(self.env, unavailable, attempts.append)
        self.assertEqual(len(attempts), 11)

    def test_mismatches(self):
        self.assertEqual(check(self.env, self.read), "ci.yml")
        for row, changes in (
            (self.env, dict(REQUEST_ID="../x", GITHUB_RUN_ATTEMPT="2", GITHUB_EVENT_NAME="push",
                            GITHUB_SHA="b"*40, GITHUB_REF="refs/heads/fork", ENGINE_SHA="main")),
            (self.start, dict(sha="0"*40, tree="0"*40, repo="other/app", request_id="r124",
                              ref="refs/heads/another", workflow=".github/workflows/other.yml",
                              schema="unknown", extra=True)),
            (self.start["run"], dict(id=403, attempt=2)),
            (self.record, dict(tree={"sha":"a"*40}, parents=[{"sha":"a"*40}], sha="c"*40)),
            (self.pointer, dict(ref="refs/heads/r123", object={"sha":"d"*40,"type":"tag"})),
        ):
            for key, fault in changes.items():
                saved = row.copy()
                row[key] = fault
                with self.subTest(key=key, fault=fault), self.assertRaises(ValueError):
                    check(self.env, self.read)
                row.clear()
                row.update(saved)
        self.start["run"]["attempt"] = True
        with self.assertRaises(ValueError):
            check(self.env, self.read)


if __name__ == "__main__":
    unittest.main()
