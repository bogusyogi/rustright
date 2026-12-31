"""Supplemental proof that hosted unit/journey tests execute on every Gate run.

The script is intentionally inert until called by a hosted replay job.  Gate is
the only program that builds or tests the disposable Go repository.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import tempfile
import tomllib


ROOT = Path(__file__).resolve().parents[3]
CONFIG = ROOT / ".gate.toml"
PATTERN = "^(TestJourneyProbe)$"


def _configured_commands() -> tuple[list[str], str, str]:
    config = tomllib.loads(CONFIG.read_text(encoding="utf-8"))
    workspaces = config["workspace"]
    host = "windows" if os.name == "nt" else ("macos" if sys_platform() == "darwin" else "linux")
    unit = [item if isinstance(item, str) else item["cmd"]
            for item in workspaces["qualification-gate-unit"]["tests"]
            if isinstance(item, str) or host in item["systems"]]
    unit = [cmd for cmd in unit if cmd.startswith("go test")]
    if not any("./internal/..." in cmd for cmd in unit) or not any(cmd.split()[-1] == "." or " . " in cmd for cmd in unit):
        raise RuntimeError("root or internal unit test command missing")
    journeys = workspaces["qualification-gate-journeys"]["tests"]
    listed = next(command for command in journeys if isinstance(command, str) and "-list=." in command)
    selected = next(command["cmd"] for command in journeys
                    if isinstance(command, dict) and host in command["systems"]
                    and "GATE_QUALIFICATION_PATTERN" in command["cmd"])
    return unit, listed, selected


def _build_command() -> str:
    config = tomllib.loads(CONFIG.read_text(encoding="utf-8"))
    builds = config["workspace"]["qualification-gate-src"]["build"]
    wanted = "windows" if os.name == "nt" else ("macos" if sys_platform() == "darwin" else "linux")
    return next(item["cmd"] for item in builds if wanted in item["systems"])


def sys_platform() -> str:
    # Kept as a function so the OS decision is easy to exercise without imports
    # hidden in a subprocess.
    return os.uname().sysname.lower() if hasattr(os, "uname") else "windows"


def _write_fixture(root: Path, trace: Path) -> None:
    module = root / "qualification-gate" / "src"
    (module / "internal" / "probe").mkdir(parents=True)
    (module / "e2e").mkdir()
    (module / "go.mod").write_text("module sample\n\ngo 1.27\n", encoding="utf-8")
    (module / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
    trace_literal = json.dumps(str(trace))
    body = f'''package probe
import ("os"; "testing")
func record(t *testing.T, label string) {{
 f, err := os.OpenFile({trace_literal}, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
 if err != nil {{ t.Fatal(err) }}
 if _, err = f.WriteString(label + "\\n"); err != nil {{ t.Fatal(err) }}
 if err = f.Close(); err != nil {{ t.Fatal(err) }}
}}
func TestUnitProbe(t *testing.T) {{ record(t, "unit") }}
'''
    (module / "internal" / "probe" / "effect_test.go").write_text(body, encoding="utf-8")
    main = body.replace("package probe", "package main").replace('"unit"', '"root"')
    (module / "effect_test.go").write_text(main, encoding="utf-8")
    journey = body.replace("package probe", "package e2e").replace("TestUnitProbe", "TestJourneyProbe").replace('"unit"', '"journey"')
    (module / "e2e" / "effect_test.go").write_text(journey, encoding="utf-8")
    runner = root / "tools" / "qualification"
    runner.mkdir(parents=True)
    (runner / "unit_parallel.py").write_text((ROOT / "tools/qualification/unit_parallel.py").read_text(encoding="utf-8"), encoding="utf-8")


def _git(root: Path, *args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=root, text=True).strip()


def main() -> None:
    unit, listed, selected = _configured_commands()
    base = Path(os.environ.get("GATE_REPLAY_PROJECTS", tempfile.gettempdir()))
    if not base.is_dir():
        base = Path(tempfile.gettempdir())
    with tempfile.TemporaryDirectory(dir=base, prefix="rr-uncached-") as directory:
        root = Path(directory) / "repo"
        trace = Path(directory) / "trace.log"
        _write_fixture(root, trace)
        build = _build_command()
        config = f'''env = ["GATE_QUALIFICATION_PATTERN", "GITHUB_ACTIONS"]

[workspace.qualification-gate-src]
toolchain = "go1.27.5"
build = ['{build}']
extra_reads = ["tools/qualification/unit_parallel.py"]
tests = {json.dumps([*unit, listed, selected])}
'''
        (root / ".gate.toml").write_text(config, encoding="utf-8")
        _git(root, "init", "-q")
        _git(root, "remote", "add", "origin", root.as_uri())
        _git(root, "add", "-f", ".")
        _git(root, "-c", "user.name=Replay", "-c", "user.email=replay@example.invalid", "commit", "-qm", "uncached probe")
        commit = _git(root, "rev-parse", "HEAD")
        expected: list[str] = []
        for run_id in ("one", "two"):
            home = Path(directory) / ("gate-home-" + run_id)
            env = os.environ.copy()
            env.update(GATE_HOME=str(home), GATE_QUALIFICATION_PATTERN=PATTERN)
            result = subprocess.run(
                ["gate", "build", ".", "--workspace", "qualification-gate-src", "--commit", commit],
                cwd=root, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False,
            )
            if result.returncode:
                raise RuntimeError(f"Gate failed on {run_id}:\n{result.stdout}")
            expected.extend(["root", "unit", "journey"])
            observed = trace.read_text(encoding="utf-8").splitlines()
            if sorted(observed) != sorted(expected) or observed[-1:] != ["journey"]:
                raise RuntimeError(f"trace after {run_id}: expected {expected!r}, got {observed!r}")
        print(json.dumps({"commands": [*unit, listed, selected], "trace": expected}, separators=(",", ":")))


if __name__ == "__main__":
    main()
