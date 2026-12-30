#!/usr/bin/env python3
"""Run one historical Gate regression through the installed Gate binary."""
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile


def main() -> int:
    if len(sys.argv) != 4:
        raise SystemExit("case, test and result path are required")
    case, test, result = sys.argv[1:]
    source = pathlib.Path.cwd()
    # Gate's desktop policy allows a build only from a canonical child of its
    # repository root. Legion intentionally gives checks a Git-less copy in a
    # scratch directory, so make a disposable byte-identical primary checkout
    # for this replay and remove it on every exit.
    root = pathlib.Path(tempfile.mkdtemp(prefix="gate-replay-", dir="/Volumes/D/claude"))
    shutil.copytree(source, root, dirs_exist_ok=True, ignore=shutil.ignore_patterns(".git", ".gate-home"))
    env = os.environ.copy()
    env.setdefault("GATE_HOME", str(root / ".gate-home"))
    try:
        subprocess.run(["git", "init", "-q"], cwd=root, env=env, check=True)
        subprocess.run(["git", "remote", "add", "origin", f"https://example.invalid/{root.name}.git"], cwd=root, env=env, check=True)
        subprocess.run(["git", "config", "user.email", "legion@example.invalid"], cwd=root, env=env, check=True)
        subprocess.run(["git", "config", "user.name", "Legion replay"], cwd=root, env=env, check=True)
        subprocess.run(["git", "add", "-A"], cwd=root, env=env, check=True)
        subprocess.run(["git", "commit", "-qm", "Legion replay input"], cwd=root, env=env, check=True)
        proc = subprocess.run(
            ["gate", "build", str(root), "--workspace", "qualification-gate-src", "--commit", "HEAD"],
            cwd=root,
            env=env,
            text=True,
        )
        passed = proc.returncode == 0
        payload = {
            "schema": 1,
            "case": case,
            "test": test,
            "status": "pass" if passed else "fail",
            "reason": "Gate qualification passed" if passed else "Gate qualification failed",
        }
        pathlib.Path(result).write_text(json.dumps(payload), encoding="utf-8")
        return 0 if passed else 1
    finally:
        shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
