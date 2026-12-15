"""The Linux development loop and the desktop release run have separate exit criteria."""
import json
from pathlib import Path
import re
import unittest

import yaml


WORKFLOW = Path(__file__).resolve().parents[1] / "workflows/consolidated-gate-qualification.yml"


def alternatives(value):
    match = re.fullmatch(r"\s*\$\{\{\s*fromJSON\(inputs.linux_loop &&\s*'([^']+)'\s*\|\|\s*'([^']+)'\)\s*\}\}\s*", value)
    if not match:
        raise AssertionError("Expected an explicit Linux and release matrix")
    return [json.loads(raw) for raw in match.groups()]


class LinuxLoop(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = yaml.load(WORKFLOW.read_text(), Loader=yaml.BaseLoader)
        cls.jobs = cls.workflow["jobs"]

    def test_managed_selection_and_required_native_run(self):
        root = WORKFLOW.parents[2]
        manifest = json.loads((root / "testkit/manifest.json").read_text())["journeys"]
        config = json.loads((root / "gate.json").read_text())
        workspace, = [w for w in config["workspaces"] if w["id"] == "gate-journeys"]
        vet, process = [step["cmd"] for step in workspace["tests"]]
        self.assertEqual(vet, "go vet ./...")
        self.assertEqual(process, "go test -count=1 -timeout=15m -skip=TestNativeCargo .")
        excluded = {j["name"] for j in manifest if re.search("TestNativeCargo", j["name"])}
        self.assertEqual(excluded, {"TestNativeCargo"})
        self.assertEqual(excluded, {j["name"] for j in manifest if j["lane"] != "process"})
        executions = [s.get("run", "") for s in self.jobs["qualify"]["steps"]]
        self.assertTrue(any("go run ./cmd/qualify -repo .. -lanes all " in cmd for cmd in executions))

    def test_raw_cargo_baselines_stay_required_in_standalone_qualification(self):
        root = WORKFLOW.parents[2]
        src = root / "qualification-gate/src/e2e"
        raw = {
            "TestRR01TwoSourcesOfOneLocalPackageAreNotMixedInTheSharedBuildFolder",
            "TestStandInBlockingWorksThroughCargoConfigAloneAndCanBeUndone",
        }
        tagged = set()
        for path in src.glob("*_test.go"):
            text = path.read_text()
            if text.startswith("//go:build !gate_managed\n"):
                tagged.update(re.findall(r"^func (Test\w+)\(t \*testing.T\)", text, re.M))
        self.assertEqual(tagged, raw)
        reviewed = json.loads((root / "acceptance/ssot/history/go_cases.json").read_text())
        self.assertTrue(raw.issubset(reviewed))
        self.assertNotIn("gate_managed", WORKFLOW.read_text())
        self.assertNotIn("gate_managed", (root / "acceptance/ssot/history/run_go.py").read_text())
        config = json.loads((root / "gate.json").read_text())
        workspace, = [w for w in config["workspaces"] if w["id"] == "gate"]
        self.assertEqual([s["cmd"] for s in workspace["tests"] if "./e2e" in s["cmd"]],
                         ["go test -timeout=45m -tags=gate_managed ./e2e"])

    def test_dispatch_is_explicit(self):
        self.assertEqual(list(self.workflow["on"]), ["workflow_dispatch"])
        controls = self.workflow["on"]["workflow_dispatch"]["inputs"]
        self.assertEqual(controls["linux_loop"]["type"], "boolean")
        self.assertEqual(controls["linux_loop"]["default"], "false")
        for expected in ["expected_sha", "expected_tree", "request_id"]:
            self.assertEqual(controls[expected]["required"], "true")

    def test_linux_has_every_test_and_seed_and_no_desktop_jobs(self):
        linux, native = alternatives(self.jobs["qualify"]["strategy"]["matrix"]["include"])
        self.assertEqual({j["os"] for j in linux}, {"ubuntu-latest"})
        self.assertEqual({j["os"] for j in native}, {"windows-latest", "macos-latest"})
        self.assertEqual(self.jobs["qualify"]["runs-on"], "${{ matrix.os }}")
        self.assertEqual(self.jobs["mutation"]["strategy"]["matrix"]["of"], [f"{i}/6" for i in range(1, 7)])
        self.assertEqual(self.jobs["mutation"]["runs-on"], "ubuntu-latest")
        for system in ["ubuntu-latest", "windows-latest", "macos-latest"]:
            group = [j for j in linux + native if j["os"] == system]
            tests = [j["of"] for j in group if j["part"] == "tests"]
            self.assertEqual(tests, [f"{i}/{len(tests)}" for i in range(1, len(tests) + 1)])
            self.assertTrue(tests)
            intervals = [map(int, j["seeds"].split("-")) for j in group if j["part"] == "lab"]
            self.assertEqual([i for a,b in intervals for i in range(a,b+1)], list(range(1,13)))

    def test_every_linux_shard_requires_and_preserves_observed_go_passes(self):
        steps = self.jobs["qualify"]["steps"]
        step = next(s for s in steps if "./selfcheck e2e-part" in s.get("run", ""))
        self.assertEqual(step["if"], "${{ matrix.part == 'tests' }}")
        script = step["run"]
        self.assertIn("set -euo pipefail", script)
        self.assertIn('if [[ "$RUNNER_OS" = Linux ]]', script)
        self.assertIn('go test -json -count=1', script)
        self.assertIn('-run "$pattern" ./e2e > "$RUNNER_TEMP/e2e.jsonl"', script)
        self.assertIn('./selfcheck verify-e2e-part "$part" < "$RUNNER_TEMP/e2e.jsonl"', script)
        upload = next(s for s in steps if s.get("with", {}).get("path") == "${{ runner.temp }}/e2e.jsonl")
        self.assertIn("runner.os == 'Linux'", upload["if"])
        self.assertIn("matrix.part == 'tests'", upload["if"])
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        self.assertEqual(upload["with"]["name"], "linux-e2e-${{ strategy.job-index }}-${{ github.run_attempt }}")

    def test_linux_evidence_cannot_promote_a_release(self):
        self.assertEqual(alternatives(self.jobs["ssot"]["strategy"]["matrix"]["os"]),
                         [["ubuntu-latest"], ["ubuntu-latest", "windows-latest", "macos-latest"]])
        steps = self.jobs["ssot"]["steps"]
        run = next(s for s in steps if "tools/run_acceptance.py" in s.get("run", ""))
        self.assertEqual(run["env"]["LINUX_LOOP"], "${{ inputs.linux_loop }}")
        self.assertIn('test "$RUNNER_OS" = Linux', run["run"])
        self.assertIn("hosted+=(--linux-loop)", run["run"])
        join = self.jobs["acceptance"]
        self.assertEqual(set(join["needs"]), {"qualify", "mutation", "ssot"})
        final = next(s for s in join["steps"] if "--qualify" in s.get("run", ""))
        self.assertEqual(final["env"]["LINUX_LOOP"], run["env"]["LINUX_LOOP"])
        for expected in ["labels=(ubuntu-latest windows-latest macos-latest)",
                         'if [[ "$LINUX_LOOP" = true ]]', "args+=(--platform linux/x86_64)",
                         "--check-evidence", 'test "$ENGINE/$MUTATIONS/$NATIVE" = success/success/success']:
            self.assertIn(expected, final["run"])
