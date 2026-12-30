"""Run one probe inside a Legion snapshot. Never convert setup failures into reds."""
import json
from pathlib import Path
import re
import shutil
import sys
import tempfile

from replay import BASE, DIAGNOSTICS, HERE, MODULE, command, gate


def select(key):
    folder = HERE / "probes"
    candidates = sorted(folder.glob(key + ".*"))
    if len(candidates) == 1:
        return candidates[0]
    if key == "H025":
        modern = "func diskID(repo string, deadline" in (MODULE / "commit.go").read_text(encoding="utf-8")
    elif key == "H338":
        modern = any("func TestAJourneyListThatCannotBeReadIsRefused" in p.read_text(encoding="utf-8")
                     for p in MODULE.glob("*_test.go"))
        return folder / (key + (".go.txt" if modern else ".old.go.txt"))
    elif key in ("H123a", "H124a"):
        modern = any("an edit does not stop a build: it ends" in p.read_text(encoding="utf-8")
                     for p in (MODULE / "e2e").glob("*_test.go"))
    else:
        modern = any("func TestJourneyACrateIsBuiltAndTestedWithItsOwnFeatures" in p.read_text(encoding="utf-8")
                     for p in (MODULE / "e2e").glob("*_test.go"))
    return next(p for p in candidates if (".current." in p.name) == modern)


def run(key, path):
    if path.suffix == ".py":
        code, output = command([sys.executable, str(path)], Path.cwd(), 120)
        if code == 0 or (code == 1 and key + ":" in output and "Traceback (" not in output):
            return code
        raise RuntimeError("Source probe did not reach its assertion")
    with tempfile.TemporaryDirectory(dir=BASE, prefix="rrh-") as temp:
        root = Path(temp)
        shutil.copytree(MODULE, root / MODULE)
        code, _, job, log = gate(root, [(key, path)])
        print("Gate job", job)
        journey = path.suffix == ".journey"
        name = re.escape(path.read_text().strip()) if journey else "Test" + key
        marker = re.search(DIAGNOSTICS[key], log) if journey else key + ":" in log
        if code == 0 and re.search(r"(?m)^ *--- PASS: " + name + r" \(", log):
            return 0
        if code == 1 and marker and re.search(r"(?m)^ *--- FAIL: " + name + r" \(", log):
            return 1
        raise RuntimeError("Gate job did not establish the expected result")


if __name__ == "__main__":
    _, key, test, dest = sys.argv
    if test != "history_" + key:
        raise ValueError(test)
    status = run(key, select(key))
    reason = key + (" contract violated" if status else " contract satisfied")
    print(key, test, reason)
    Path(dest).write_text(json.dumps(dict(schema=1, case=key, test=test,
        status="fail" if status else "pass", reason=reason)), encoding="utf-8")
    sys.exit(status)
