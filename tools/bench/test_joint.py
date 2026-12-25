"""python3 -m unittest test_joint. With a stand-in for Cargo: what the comparison calls sound or valid is tested here, and no time is."""
import contextlib, io, os, pathlib, subprocess, sys, tempfile, unittest
from unittest import mock

import joint

HERE = pathlib.Path(__file__).parent


class Joint(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = pathlib.Path(tmp.name)
        fake = self.tmp / "cargo"
        fake.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{HERE / "fake_cargo.py"}" "$@"\n')
        fake.chmod(0o755)
        env = mock.patch.dict(os.environ, {"CARGO": str(fake), "DISPOSABLE_MACHINE": "yes"})
        env.start()
        self.addCleanup(env.stop)

    def ask(self, *args):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = joint.main([str(a) for a in args])
        return code, out.getvalue()

    def repo(self):
        repo = self.tmp / "repo"
        for name in "base", "asks", "till", "stock":
            (repo / "crates" / name / "src").mkdir(parents=True)
            (repo / "crates" / name / "src" / "lib.rs").write_text("//\n")
            (repo / "crates" / name / "Cargo.toml").write_text(f'[package]\nname = "{name}"\n' + ("" if name == "base" else '[dependencies]\nbase = { path = "../base"' + (', features = ["extra"]' if name == "asks" else "") + " }\n"))
        for args in ["init", "-q"], ["add", "-A"], ["-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "one"]:
            subprocess.run(["git", "-C", repo, *args], check=True)
        return repo

    def test_the_witnesses_catch_joint_building_and_clear_the_filled_way(self):
        code, said = self.ask("witness", self.tmp)
        self.assertEqual(code, 0, said)
        self.assertIn("it does not compile alone: alone fails, together passes, filled fails", said)
        self.assertIn("its test fails alone: alone fails, together passes, filled fails", said)
        self.assertIn("both are right: alone passes, together passes, filled passes", said)
        self.assertIn("sound: alone yes, together NO, filled yes", said)

    def test_a_filled_way_that_lets_the_first_command_judge_is_found_out(self):
        real = joint.commands
        with mock.patch.object(joint, "commands", lambda way, crates: real("together" if way == "filled" else way, crates)):
            self.assertEqual(self.ask("witness", self.tmp)[0], 3)

    def test_witnesses_that_cannot_fail_prove_nothing(self):
        with mock.patch.dict(joint.WITNESS, {"leans/Cargo.toml": joint.WITNESS["asks/Cargo.toml"], "hides/Cargo.toml": joint.WITNESS["asks/Cargo.toml"]}):
            self.assertEqual(self.ask("witness", self.tmp)[0], 3)

    def test_a_valid_comparison_judges_the_same_units(self):
        code, said = self.ask("time", self.repo(), self.tmp / "out", "asks", "till", "stock")
        self.assertEqual(code, 0, said)
        self.assertIn("filled judged the same units as alone", said)
        self.assertIn("This one machine only", said)

    def test_the_features_a_crate_is_asked_for_with_are_gates(self):
        alone, together = ([c for c, _ in joint.commands(way, ["models:rightapps", "till"])] for way in ("alone", "together"))
        self.assertEqual(alone[0][:5], ["build", "-p", "models", "--features", "rightapps"])
        self.assertEqual(alone[1][:4], ["build", "-p", "till", "--locked"])
        self.assertEqual([c[0] for c in alone], ["build", "build", "test", "test"])  # Gate builds every app before it compiles a test
        self.assertEqual(together[0][:7], ["build", "-p", "models", "-p", "till", "--features", "models/rightapps"])

    def test_a_file_that_changes_during_the_rounds_spoils_them(self):
        with mock.patch.dict(os.environ, {"FAKE_SPOILS": "1"}):
            code, said = self.ask("time", self.repo(), self.tmp / "out", "asks", "till")
        self.assertEqual(code, 3)
        self.assertIn("so the cache is not warm", said)
        self.assertIn("another time and were not declared", said)

    def test_a_crate_that_fails_is_not_timed(self):
        repo = self.repo()
        (repo / "crates" / "leans" / "src").mkdir(parents=True)
        (repo / "crates" / "leans" / "src" / "lib.rs").write_text("//\n")
        (repo / "crates" / "leans" / "Cargo.toml").write_text('[package]\nname = "leans"\n[dependencies]\nbase = { path = "../base" }\n')
        code, said = self.ask("time", repo, self.tmp / "out", "asks", "leans")
        self.assertEqual(code, 3)
        self.assertIn("alone did not pass", said)
        self.assertIn("filled did not pass", said)

    def test_it_runs_on_no_machine_that_is_kept(self):
        with mock.patch.dict(os.environ, {"DISPOSABLE_MACHINE": ""}), self.assertRaises(SystemExit):
            joint.main(["witness", str(self.tmp)])


if __name__ == "__main__":
    unittest.main()
