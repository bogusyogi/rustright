"""Run the same fixture contracts in qualification and Legion's revision copies."""
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile

SRC = Path(__file__).resolve().parents[1] / "qualification-gate/src"


def version_matches():
    cli = (SRC / "cli.go").read_text()
    journey = (SRC / "e2e/journey_machine_test.go").read_text()
    version, = re.findall(r'^var version = "([^"]+)"', cli, re.M)
    # The second assertion checks the replacement binary, deliberately stamped 9.9.9.
    journey = journey.split('j.say(0, "version", "--install-bin"', 1)[0]
    expected, = re.findall(r'strings\.HasPrefix\(out, "simple-gate ([^ ]+) "\)', journey)
    return version == expected


def web_state_ignored():
    source = (SRC / "e2e/web_build_l171_test.go").read_text()
    setup = source.split('j.write("package.json"', 1)[0]
    rules = re.findall(r'^\s*j\.write\("\.gitignore", ("[^"]*")\)', setup, re.M)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        def git(*args):
            return subprocess.check_output(
                ["git", "-c", "core.excludesFile=" + str(root / "empty"), *args],
                cwd=root, text=True)
        git("init", "-q")
        (root / ".gitignore").write_text(json.loads(rules[-1]) if rules else "")
        paths = {"node_modules/.package-map.json", "node_modules/.pnpm-workspace-state-v1.json"}
        (root / "node_modules").mkdir()
        for path in paths | {"build.mjs"}:
            (root / path).touch()
        visible = set(git("ls-files", "--others", "--exclude-standard").splitlines())
        return not visible.intersection(paths) and "build.mjs" in visible


CASES = {
    "D01": (version_matches, "journey version mismatch", "journey version matches"),
    "D02": (web_state_ignored, "pnpm state visible", "pnpm state isolated"),
}


def run(case, result=None):
    check, failure, passed = CASES[case]
    ok = check()
    reason = passed if ok else failure
    print(case, check.__name__, reason)
    if result:
        result.write_text(json.dumps(dict(schema=1, case=case, test=check.__name__,
                                          status="pass" if ok else "fail", reason=reason)))
    return int(not ok)


if __name__ == "__main__":
    if len(sys.argv) == 1:
        sys.exit(max(map(run, CASES)))
    _, case, name, path = sys.argv
    if name != CASES[case][0].__name__:
        raise ValueError("wrong test name")
    sys.exit(run(case, Path(path)))
