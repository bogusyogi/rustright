"""CI-only diagnostic harness. No release qualification or attestation."""
import os, re, subprocess, sys
from pathlib import Path
from bundle import hosted, require

tests = """TestReuseStopsAtFirstFailedPredicate
TestGateDecisionIsNotCargoForecast
TestRegistrySeparatesFailuresFromNeverStarted
TestDiscoveryFailureBeforePreflight
TestPrewarmRequiresMatchingImmutableTree
TestPreparationIsNotStageWork
TestMachinePreflightStillRevalidates
TestMalformedMemberNeverWarmsLockedSubset
TestWorkspaceDotPairCannotRejectPreparation
TestWarmDuplicateMemberStillExcluded
TestMissingMemberBlobDoesNotPublish
TestSecondaryTicketOrderAcrossParts
TestSecondaryTurnUsesPartArrival""".splitlines()
tmp = Path(os.environ["RUNNER_TEMP"])
hosted(os.environ["GITHUB_SHA"])
require(os.environ["GITHUB_WORKFLOW_REF"].endswith("@refs/heads/ci/gate14-focused-0102"), "Wrong diagnostic branch")
if sys.argv[1] == "run":
    folder = tmp / "test-programs"
    subprocess.run([folder / "unit", "-test.v", "-test.count=1", "-test.timeout=2m",
                    "-test.run=^(" + "|".join(tests) + ")$"],
                   env=dict(os.environ, GATE_E2E_BINS=str(folder / "helpers")), check=True)
else:
    logs = "\n".join(f.read_text(errors="replace") for f in (tmp / "qualify-home/jobs").glob("*/*.log"))
    results = re.findall(r"(?m)^--- (PASS|FAIL|SKIP): (Test\w+) ", logs)
    print(results)
    require(sorted(results) == sorted(("PASS", name) for name in tests), "Missing, skipped or repeated regression")
