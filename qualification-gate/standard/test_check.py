#!/usr/bin/env python3
"""The standard's checker passes the qualification app and names each rule
an app breaks. python3 standard/test_check.py"""
import json
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent / "bench"))
import check  # noqa: E402
import qualapp  # noqa: E402


class TheStandard(unittest.TestCase):
    def setUp(self):
        self.repo = pathlib.Path(tempfile.mkdtemp(prefix="standard-"))
        qualapp.write(self.repo, 2)
        for ws in ("app", "tools", "desk/src-tauri"):  # locks without the network: only their presence is read
            (self.repo / ws / "Cargo.lock").write_text("version = 4\n")
        self.commit()

    def commit(self):
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True)
        subprocess.run(["git", "-C", str(self.repo), "add", "-A"], check=True)

    def broken(self):
        self.commit()
        return sorted({line.split()[0] for line in check.check(self.repo)})

    def steps(self, change):
        cfg = json.loads((self.repo / "gate.json").read_text())
        change(cfg)
        (self.repo / "gate.json").write_text(json.dumps(cfg))

    def test_the_qualification_app_meets_it(self):
        self.assertEqual(check.check(self.repo), [])

    def test_the_check_runs_in_the_apps_own_copy(self):
        done = subprocess.run([sys.executable, "gate-standard/check.py"], cwd=str(self.repo), stdout=subprocess.PIPE, text=True)
        self.assertEqual((done.returncode, done.stdout.strip()), (0, "app standard: met"))

    def test_the_floor_entry_is_not_held_to_reads(self):
        # Rev 5, F3: where a machine pins the standard check, the list names it
        # and the gate runs it over the whole commit
        self.steps(lambda cfg: cfg["checks"].__setitem__(0, {"id": "standard", "standard": True}))
        self.assertEqual(self.broken(), [])
        self.steps(lambda cfg: cfg["checks"].__setitem__(0, {"id": "standard", "standard": "yes", "cmd": "true"}))
        self.assertEqual(self.broken(), ["S1"])

    def test_reads_of_the_whole_repository(self):
        self.steps(lambda cfg: cfg["workspaces"][0].update(reads=["."]))  # app
        self.assertEqual(self.broken(), ["S1"])

    def test_a_setup_step_with_no_reads(self):
        self.steps(lambda cfg: cfg["workspaces"][2]["setup"][0].pop("reads"))
        self.assertEqual(self.broken(), ["S2"])

    def test_a_debug_compile(self):
        self.steps(lambda cfg: cfg["workspaces"][1]["build"].append("cargo build --workspace --locked"))
        self.assertEqual(self.broken(), ["S4"])

    def test_a_profile_of_its_own(self):
        with open(self.repo / "tools" / "Cargo.toml", "a") as fh:
            fh.write("\n[profile.release]\ncodegen-units = 4\n")
        self.assertEqual(self.broken(), ["P1"])

    def test_a_setting_that_is_already_cargos_default(self):
        with open(self.repo / "app" / "Cargo.toml", "a") as fh:
            fh.write('\n[profile.release]\npanic = "unwind"\nopt-level = 3\n')
        self.assertEqual(self.broken(), [])

    def test_a_profile_for_one_package(self):
        with open(self.repo / "app" / "Cargo.toml", "a") as fh:
            fh.write('\n[profile.release.package.core_types]\nopt-level = "s"\n')
        self.assertEqual(self.broken(), ["P1"])

    def test_a_dev_profile(self):
        with open(self.repo / "app" / "Cargo.toml", "a") as fh:
            fh.write("\n[profile.dev]\nopt-level = 1\n")
        self.assertEqual(self.broken(), ["P5"])

    def test_a_registry_vendored_in_the_repository(self):
        (self.repo / ".cargo").mkdir()
        (self.repo / ".cargo" / "config.toml").write_text('[source.vendored]\ndirectory = "vendor"\n')
        self.assertEqual(self.broken(), ["P3"])

    def test_a_build_script_that_watches_the_commit(self):
        (self.repo / "app" / "crates" / "core" / "build.rs").write_text('fn main() {\n    println!("cargo:rerun-if-changed=../../../.git/HEAD");\n}\n')
        self.assertEqual(self.broken(), ["B1"])

    def test_cargo_check_beside_clippy_and_a_command_in_two_stages(self):
        self.steps(lambda cfg: cfg["workspaces"][0]["b"].insert(0, "cargo check --workspace --locked --offline --release"))
        self.assertEqual(self.broken(), ["S6"])
        self.steps(lambda cfg: (cfg["workspaces"][0]["b"].pop(0), cfg["workspaces"][0]["b"].append(cfg["workspaces"][0]["build"][0])))
        self.assertEqual(self.broken(), ["S6"])

    def test_a_compiler_wrapper_anywhere(self):
        self.steps(lambda cfg: cfg.update(env=["RUSTC_WRAPPER"]))
        self.assertEqual(self.broken(), ["W1"])
        self.steps(lambda cfg: cfg.pop("env"))
        (self.repo / ".github" / "workflows").mkdir(parents=True)
        (self.repo / ".github" / "workflows" / "other.yml").write_text("on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - uses: mozilla-actions/sccache-action@v1\n")
        self.assertEqual(self.broken(), ["W1"])

    def test_the_ci_workflow_is_started_only_by_the_gate(self):
        good = ("name: CI\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n"
                "      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  a:\n    runs-on: x\n")
        (self.repo / ".github" / "workflows").mkdir(parents=True)
        workflow = self.repo / ".github" / "workflows" / "ci.yml"
        self.steps(lambda cfg: cfg.update(ci={"workflow": "ci.yml"}))
        self.assertEqual(self.broken(), ["C1"])                       # named, and not committed
        workflow.write_text(good)
        self.assertEqual(self.broken(), [])
        workflow.write_text(good.replace("on:\n", "on:\n  push:\n    branches: [main]\n"))
        self.assertEqual(self.broken(), ["C1"])                       # a push starts it too
        workflow.write_text(good.replace("      request_id:\n        required: true\n", ""))
        self.assertEqual(self.broken(), ["C1"])                       # it does not take what the gate sends
        workflow.write_text(good.replace("on:\n  workflow_dispatch:", "on: [push, workflow_dispatch]\nx:\n  y:"))
        self.assertEqual(self.broken(), ["C1"])

    def test_no_lock_file(self):
        (self.repo / "tools" / "Cargo.lock").unlink()
        subprocess.run(["git", "-C", str(self.repo), "rm", "-q", "--cached", "tools/Cargo.lock"], check=True)
        self.assertEqual(self.broken(), ["R1"])

    def test_no_toolchain_file(self):
        (self.repo / "rust-toolchain.toml").unlink()
        subprocess.run(["git", "-C", str(self.repo), "rm", "-q", "--cached", "rust-toolchain.toml"], check=True)
        self.assertEqual(self.broken(), ["P2"])


if __name__ == "__main__":
    unittest.main()
