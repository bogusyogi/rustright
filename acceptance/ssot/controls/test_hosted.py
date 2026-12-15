"""Tests of the GitHub report verifier only. No fixture is host evidence."""
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "hosted"))
import run_hosted as hosted
from verify_pack import qualification_errors, SHIPPED_PLATFORMS


class LinuxReceipt(unittest.TestCase):
    def setUp(self):
        self.commit = "a" * 40
        repo = {"full_name":hosted.REPOSITORY}
        self.run = dict(repository=repo, head_repository=repo, id=71, run_attempt=2, event="workflow_dispatch",
                        path=hosted.WORKFLOW, head_sha=self.commit, status="completed",
                        conclusion="success", html_url="https://github.com/" + hosted.REPOSITORY + "/actions/runs/71")
        self.success = ["candidate-admission", "packaged-launcher (ubuntu-24.04)"]
        self.jobs = [dict(name=name, run_id=71, run_attempt=2, id=100+i, head_sha=self.commit, status="completed",
                          conclusion="success" if name in self.success else "skipped")
                     for i,name in enumerate(self.success + ["qualified"])]

    def verify(self, jobs):
        with patch.object(hosted, "fetch", return_value=self.run), patch.object(hosted, "list_all", return_value=jobs):
            return hosted.github_run("71", "2", self.commit, self.success, {"qualified"})

    def test_expected_release_skip_is_the_only_allowed_skip(self):
        self.assertEqual(self.verify(self.jobs)["jobs"]["qualified"], "102")
        for index in range(3):
            with self.subTest(index=index), self.assertRaisesRegex(ValueError, "Required hosted job"):
                changed = self.jobs.copy()
                changed[index] = dict(changed[index], conclusion="success" if index == 2 else "skipped")
                self.verify(changed)

    def test_different_attempt_cannot_supply_the_consumer(self):
        self.verify(self.jobs)
        with self.assertRaisesRegex(ValueError, "Required hosted job"):
            self.verify([self.jobs[0], dict(self.jobs[1], run_attempt=1), self.jobs[2]])

    def test_linux_identity_cannot_count_as_a_release(self):
        report = dict(scope="coordinated-acceptance", manifest_complete=True,
                      candidate=dict(commit=self.commit, source_binding_verified=True, distribution_consumption_verified=True,
                                     distribution=dict(profile="linux-loop"), custom_target_binding=False,
                                     target_binding_sha256="a"*64), platform=dict(os="linux", arch="x86_64"),
                      status="pass", results=[dict(case_id="sample",status="pass")])
        data = dict(cases=[dict(id="sample", implementation=dict(status="implemented"))])
        self.assertEqual(qualification_errors(data,[report],self.commit,["linux/x86_64"]), [])
        self.assertTrue(any("Linux loop cannot supply release" in e
                            for e in qualification_errors(data,[report],self.commit,SHIPPED_PLATFORMS)))
