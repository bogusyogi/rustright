#!/usr/bin/env python3
"""What a release profile costs to build, on the qualification app.

  python3 profiles.py [--work DIR] [--jobs N]

For each profile: a cold build of the app workspace (`cargo test --no-run`,
then `cargo build`, both --release, as the gate's step list has them), then
an edit to the library everything uses and the same two commands again.
Plain Cargo, one build folder for each profile. The program's size is noted.
How fast the program runs is not measured: the qualification app does too
little for that to mean anything.
"""
import argparse
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import time

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import qualapp  # noqa: E402

PROFILES = {
    "Cargo's default": "",
    "thin LTO, 16 units": 'lto = "thin"\n',
    "thin LTO, 8 units": 'lto = "thin"\ncodegen-units = 8\n',
    "thin LTO, 1 unit": 'lto = "thin"\ncodegen-units = 1\n',
    "fat LTO, 1 unit": 'lto = "fat"\ncodegen-units = 1\n',
}
OWN = re.compile(r"(pub const OWN: u64 = )(\d+);")


def timed(cmd, cwd, env):
    started = time.time()
    done = subprocess.run(cmd, cwd=str(cwd), env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    if done.returncode != 0:
        raise SystemExit("failed: %s\n%s" % (" ".join(cmd), done.stderr[-3000:]))
    return time.time() - started


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work")
    parser.add_argument("--jobs", type=int, help="CARGO_BUILD_JOBS: the gate's budget on this machine")
    parser.add_argument("--report")
    args = parser.parse_args()
    work = pathlib.Path(args.work or tempfile.mkdtemp(prefix="gate-profiles-"))
    repo = work / "qual"
    qualapp.write(repo)
    qualapp.prepare(repo)
    manifest = repo / "app" / "Cargo.toml"
    base = manifest.read_text()
    flags = ["--workspace", "--locked", "--offline", "--release"]
    rows = []
    for name, body in PROFILES.items():
        manifest.write_text(base + ("\n[profile.release]\n" + body if body else ""), newline="\n")
        env = {k: v for k, v in os.environ.items() if not k.startswith(("CARGO_PROFILE_", "RUSTFLAGS", "CARGO_TARGET_DIR"))}
        env.update(CARGO_TARGET_DIR=str(work / "target" / re.sub(r"\W+", "-", name)), CARGO_NET_OFFLINE="true")
        if args.jobs:
            env["CARGO_BUILD_JOBS"] = str(args.jobs)
        cold = sum(timed(["cargo"] + cmd + flags, repo / "app", env) for cmd in (["test", "--no-run"], ["build"]))
        lib = repo / "app" / "crates" / "core" / "src" / "lib.rs"
        original = lib.read_text()
        lib.write_text(OWN.sub(lambda m: "%s%d;" % (m.group(1), int(m.group(2)) + 1), original, count=1), newline="\n")
        edit = sum(timed(["cargo"] + cmd + flags, repo / "app", env) for cmd in (["test", "--no-run"], ["build"]))
        lib.write_text(original, newline="\n")
        program = pathlib.Path(env["CARGO_TARGET_DIR"], "release", "cli" + (".exe" if os.name == "nt" else ""))
        rows.append({"profile": name, "cold": round(cold, 1), "edit": round(edit, 1), "size": program.stat().st_size})
        print("  %-20s cold %6.1f s   edit to the shared library %6.1f s   program %7d bytes" % (name, cold, edit, rows[-1]["size"]), flush=True)
    if args.report:
        pathlib.Path(args.report).write_text(json.dumps({"cores": os.cpu_count(), "jobs": args.jobs, "rows": rows}, indent=1))


if __name__ == "__main__":
    main()
