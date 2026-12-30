#!/usr/bin/env python3
"""Run one historical Gate regression through the installed Gate binary."""
import json
import os
import pathlib
import subprocess
import sys


def main() -> int:
    if len(sys.argv) != 4:
        raise SystemExit("case, test and result path are required")
    case, test, result = sys.argv[1:]
    root = pathlib.Path.cwd()
    env = os.environ.copy()
    env.setdefault("GATE_HOME", str(root / ".gate-home"))
    subprocess.run(["git", "init", "-q"], cwd=root, env=env, check=True)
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


if __name__ == "__main__":
    raise SystemExit(main())
