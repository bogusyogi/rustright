"""Run a named regression against the revision supplied by Legion on macOS."""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


def qualify(root, case, test, marker):
    # Gate builds primary checkouts only. The test project has its own local
    # origin. The module under test is copied without modifying production files.
    module = Path("qualification-gate/src")
    shutil.copytree(module, root / module, symlinks=True)
    witness = Path("tools/regression") / (case + ".go.txt")
    shutil.copyfile(witness, root / module / "dec30_replay_test.go")
    support = Path("tools/regression/result.go.txt").read_text()
    (root / module / "dec30_result_test.go").write_text(
        support + "\nconst replayResult = " + json.dumps(str(marker)) + "\n")
    (root / ".gate.toml").write_text(f'''[workspace.qualification-gate-src]
toolchain = "go1.27.5"
timeout_s = 180
build = ['go build -trimpath -buildvcs=false -o "$GATE_TARGET_DIR/gate" .']
tests = ['go test -v -count=1 -timeout=90s -run ^{test}$ .']
''')

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=root, text=True).strip()

    git("init", "-q")
    git("remote", "add", "origin", root.as_uri())
    git("add", "-f", ".")
    git("-c", "user.name=Gate replay", "-c", "user.email=replay@example.invalid",
        "commit", "-qm", "Qualify historical module with one regression test")
    run = subprocess.run(["gate", "build", ".", "--workspace", "qualification-gate-src",
                          "--commit", git("rev-parse", "HEAD")], cwd=root,
                         env=dict(os.environ, GATE_HOME=str(marker.parent / "gate-home")),
                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    # The Go assertion writes the result. A Gate failure alone is never evidence.
    if not marker.is_file():
        print(run.stdout[-1200:])
        raise RuntimeError("no named outcome from the regression")
    name, outcome = marker.read_text().splitlines()
    passed = outcome == "pass"
    if name != test or run.returncode != (0 if passed else 1):
        raise RuntimeError("Gate and named result disagree")
    return passed, test + " passed" if passed else outcome


def main():
    case, test, result = sys.argv[1:]
    if not re.fullmatch(r"D(?:0[3-9]|1[0-8])", case) or test != "TestReplay" + case:
        raise ValueError("unknown witness")
    with tempfile.TemporaryDirectory(prefix="gate-replay-", dir="/Volumes/D/claude") as work:
        with tempfile.TemporaryDirectory() as output:
            passed, reason = qualify(Path(work), case, test, Path(output) / "outcome")
    status = "pass" if passed else "fail"
    print(test, reason)
    Path(result).write_text(json.dumps(dict(schema=1, case=case, test=test, status=status, reason=reason)))
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
