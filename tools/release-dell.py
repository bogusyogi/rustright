"""Dell half of Gate release. Run signing in the signed-in desktop session."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_evidence import (HEX40, HEX64, TARGETS, binary_target, digest, release_settings, require,
                              stored, verify_gate)


def safe_dell_path(value):
    require(re.fullmatch(r"[A-Za-z]:/[A-Za-z0-9_./-]+", value)
            and all(x not in ("", ".", "..") for x in value[3:].split("/")), "invalid Dell path")
    return Path(value)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--action", choices=("prepare", "make"), required=True)
    ap.add_argument("--folder", required=True)
    ap.add_argument("--sha", required=True)
    ap.add_argument("--rightkit", required=True)
    ap.add_argument("--version", required=True)
    ap.add_argument("--gate", required=True)
    ap.add_argument("--gate-sha256", required=True)
    ap.add_argument("--rustright-home", required=True)
    ap.add_argument("--rightkit-home", required=True)
    a = ap.parse_args()
    require(sys.platform == "win32" and re.fullmatch(r"D:/scratch/rr-release-[0-9a-f]{32}", a.folder),
            "invalid Dell release folder")
    require(HEX40.fullmatch(a.sha) and HEX40.fullmatch(a.rightkit)
            and re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", a.version),
            "invalid release identity")
    folder = safe_dell_path(a.folder)
    gate = verify_gate(safe_dell_path(a.gate), a.gate_sha256)
    rr_home, rk_home = safe_dell_path(a.rustright_home), safe_dell_path(a.rightkit_home)
    rr = stored(gate, rr_home, Path("D:/Claude/rustright"), a.sha, "qualification-gate-src")
    binary_target(rr["gate.exe"], "windows-x86_64", a.sha)
    require(release_settings(folder / "right-direct.json") ==
            release_settings(Path("D:/Claude/rustright/right-direct.json")),
            "transferred release settings differ from the qualified checkout")
    rk = stored(gate, rk_home, Path("D:/Claude/rightkit"), a.rightkit, "r2-upload-go")
    package, direct = rk["bin/right-package.exe"], rk["bin/right-direct.exe"]
    if a.action == "prepare":
        for target in TARGETS:
            (folder / "native" / target / "bin").mkdir(parents=True)
        return
    expected = json.loads((folder / "native-inputs.json").read_bytes())
    require(set(expected) == set(TARGETS) and all(HEX64.fullmatch(v) for v in expected.values()),
            "invalid native input list")
    for target in TARGETS:
        p = folder / "native" / target / "bin" / ("gate.exe" if target.startswith("windows") else "gate")
        require(p.is_file() and not p.is_symlink() and digest(p) == expected[target], "native transfer mismatch")
        binary_target(p, target, a.sha)
    subprocess.run([str(package), "sign", str(folder / "native/windows-x86_64/bin/gate.exe")], check=True)
    # PowerShell 7 can export its own module directory to Windows PowerShell 5.
    # Let the catalog process load the matching native security module.
    catalog_env = {k: v for k, v in os.environ.items() if k.upper() != "PSMODULEPATH"}
    subprocess.run([str(direct), "make", "--commit", a.sha, "--version", a.version,
                    "--native", str(folder / "native"), "--out", str(folder / "out"),
                    str(folder / "right-direct.json")], check=True, env=catalog_env)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError, subprocess.CalledProcessError) as e:
        print(f"release-dell: {e}", file=sys.stderr)
        sys.exit(1)
