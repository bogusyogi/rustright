"""Validate evidence, run source contracts and optionally stage native checks for CI."""
import csv
import hashlib
from pathlib import Path
import subprocess
import sys
import tempfile

from replay import HERE, MODULE, probe_file

ROOT = HERE.parents[1]
PROBES = HERE / "probes"


def read(name):
    with (HERE / name).open(encoding="utf-8", newline="") as f:
        return list(csv.DictReader(f))


def require(condition, message):
    if not condition:
        raise ValueError(message)


def validate(cases):
    audit = read("audit.csv")
    catalogue = read("catalogue.csv")
    require(len(audit) == len({r["commit"] for r in audit}) == 190, "commit inventory")
    require(len(catalogue) == len({r["catalogue"] for r in catalogue}) == 52, "catalogue")
    ids = {c["id"] for c in cases}
    require(len(ids) == len(cases), "duplicate case")
    for row in audit + catalogue:
        require(set(row["probes"].split()) <= ids, "unknown case in matrix")
    revisions = {r["commit"]: r["probes"].split() for r in audit}
    observed = read("evidence.csv")
    expected = set()
    for c in cases:
        key = c["id"]
        require(key in revisions[c["fixed"]], key + " missing fix")
        for host, platform in (("Mac", "darwin"), ("Dell", "win32")):
            if c["platform"] not in ("any", platform):
                continue
            for role in ("broken", "fixed", "current"):
                path = probe_file(PROBES, c, role)
                digest = hashlib.sha256(path.read_bytes()).hexdigest()
                rev = "050864f95b2eee1fe5cfbdbdf8d8485d9bb8b252" if role == "current" else c[role]
                state = "caught" if role == "broken" else "pass"
                expected.add((key, host, role, rev, digest, state))
    actual = {(r["id"], r["host"], r["role"], r["revision"], r["probe"], r["state"]) for r in observed}
    require(len(actual) == len(observed) and actual == expected,
            f"evidence mismatch, missing {len(expected-actual)}, extra {len(actual-expected)}")
    print(f"{len(audit)} commits, {len(ids)} probes, {len(actual)} verified records")


def check_source(case, path):
    # These checks describe the older 58-minute suite and second lint pass.
    # Replay the originals on the recorded baseline. Current CI separately
    # exercises a 305-second wait and requires one attributed lint (GC-A18).
    historical = {"H153": ".gate.toml", "H347": "qualification-gate/src/lints.go"}
    if case not in historical:
        subprocess.run([sys.executable, str(path)], cwd=ROOT, check=True)
        return
    revision = "050864f95b2eee1fe5cfbdbdf8d8485d9bb8b252"
    with tempfile.TemporaryDirectory() as tmp:
        target = Path(tmp) / historical[case]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(subprocess.check_output(
            ["git", "show", revision + ":" + historical[case]], cwd=ROOT))
        subprocess.run([sys.executable, str(path)], cwd=tmp, check=True)
    print(f"{case} historical source at {revision}. Current behavior requires Test{case}.")


def main():
    mode = sys.argv[1:]
    require(mode in ([], ["--stage"], ["--clean"]), "expected --stage or --clean")
    cases = read("probes/cases.csv")
    validate(cases)
    sources = 0
    for c in cases:
        if c["platform"] not in ("any", sys.platform):
            continue
        path = probe_file(PROBES, c, "current")
        if c["mode"] == "python" and mode != ["--clean"]:
            check_source(c["id"], path)
            sources += 1
        elif c["mode"] == "go" and mode:
            pkg = "internal/discover" if "package discover" in path.read_text(encoding="utf-8") else "."
            target = ROOT / MODULE / pkg / ("history_" + c["id"].lower() + "_test.go")
            if mode == ["--stage"]:
                with target.open("xb") as f:
                    f.write(path.read_bytes())
            elif target.is_file() and target.read_bytes() == path.read_bytes():
                target.unlink()
    print(f"{sources} source contracts checked, including historical H153 & H347")


if __name__ == "__main__":
    main()
