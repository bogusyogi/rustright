#!/usr/bin/env python3
"""Measure the build chain itself, with plain Cargo, on the qualification app.

  python3 chain.py [--work DIR] [--weight N] [--only base,onepass,...]

The owner, 10 December 2026: check and compile, "one of them duplicates the
other"; "measure sccache and any other alternatives"; "faster linkers [...] or
any other inefficiencies across the gate and build chain". This measures, it
decides nothing. Each variant builds the same app from a fresh checkout into a
fresh target folder:

  base      what STANDARD.md says today: clippy, then the tests' programs, then the build
  onepass   no clippy step: the tests' programs and the build are compiled by clippy's own
            compiler (RUSTC_WORKSPACE_WRAPPER=clippy-driver), which lints and compiles in one go
  sccache   base, behind sccache
  kache     base, behind kache
  a linker  base, linked by another linker (which ones depends on the system)

For each: `cold` (the first build), `leaf` (after an edit to the program), and
for a cache `second` (the same commit in another folder with an empty target:
another app, a branch, a worktree). Seconds are split by command. A variant
whose tool is not on the machine is reported as not run; only `base` failing
fails the script.
"""

import argparse
import json
import os
import pathlib
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import zipfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import qualapp  # noqa: E402

CLEAN = {"RUSTFLAGS", "RUSTDOCFLAGS", "RUSTC_WRAPPER", "RUSTC_WORKSPACE_WRAPPER", "RUSTC", "CARGO_TARGET_DIR", "CARGO_BUILD_JOBS",
         "CARGO_INCREMENTAL", "CARGO_ENCODED_RUSTFLAGS", "MAKEFLAGS", "CARGO_MAKEFLAGS", "CLIPPY_ARGS"}
OWN = re.compile(r"(const OWN: u64 = )(\d+);")
SPACES = (("app", ""), ("tools", ""), ("desk", " --manifest-path src-tauri/Cargo.toml"))
EXE = ".exe" if os.name == "nt" else ""


class Skip(Exception):
    pass


def base_env(**more):
    env = {k: v for k, v in os.environ.items() if k.upper() not in CLEAN and not k.upper().startswith("CARGO_PROFILE_")}
    env.update(RUSTC_WRAPPER="", CARGO_NET_OFFLINE="true", GIT_AUTHOR_NAME="chain", GIT_AUTHOR_EMAIL="chain@example.invalid",
               GIT_COMMITTER_NAME="chain", GIT_COMMITTER_EMAIL="chain@example.invalid")
    env.update(more)
    return env


def run(cmd, cwd=None, env=None, shell=False):
    return subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env, shell=shell, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                          text=True, encoding="utf-8", errors="replace")


def must(cmd, cwd=None, env=None, shell=False):
    done = run(cmd, cwd, env, shell)
    if done.returncode != 0:
        raise RuntimeError("failed: %s\n%s" % (cmd, done.stdout[-3000:]))
    return done.stdout


def fetch_tool(repo, name, work):
    """A released program from GitHub, for this system, if `gh` can get it."""
    found = shutil.which(name)
    if found:
        return found
    machine = {"amd64": "x86_64", "arm64": "aarch64"}.get(platform.machine().lower(), platform.machine().lower())
    system = {"win32": "windows", "darwin": "apple-darwin"}.get(sys.platform, "linux")
    if not shutil.which("gh"):
        raise Skip("%s is not installed and there is no gh to fetch it" % name)
    listed = run(["gh", "api", "repos/%s/releases/latest" % repo, "--jq", ".assets[].name"])
    names = [n for n in listed.stdout.split() if machine in n and system in n and n.endswith((".tar.gz", ".zip", ".tgz"))]
    names.sort(key=lambda n: ("musl" not in n, "dist" in n, len(n)))
    if listed.returncode != 0 or not names:
        raise Skip("no release of %s for %s %s (%s)" % (name, machine, system, listed.stdout.strip()[-200:]))
    into = work / "tools" / name
    into.mkdir(parents=True, exist_ok=True)
    got = run(["gh", "release", "download", "--repo", repo, "--pattern", names[0], "--dir", str(into), "--clobber"])
    if got.returncode != 0:
        raise Skip("could not download %s: %s" % (names[0], got.stdout[-200:]))
    archive = into / names[0]
    if names[0].endswith(".zip"):
        zipfile.ZipFile(archive).extractall(into)
    else:
        with tarfile.open(archive) as tar:
            tar.extractall(into)
    for path in into.rglob(name + EXE):
        if path.is_file():
            path.chmod(0o755)
            return str(path)
    raise Skip("%s is not in %s" % (name + EXE, names[0]))


class Chain:
    def __init__(self, work, weight):
        self.work, self.weight = pathlib.Path(work), weight
        self.origin = self.work / "origin"
        self.rows, self.notes = [], []

    def make(self):
        qualapp.write(self.origin, self.weight)
        net = base_env()
        net.pop("CARGO_NET_OFFLINE")
        qualapp.prepare(self.origin, net)
        must(["git", "init", "-q", "-b", "main", str(self.origin)])
        must(["git", "config", "core.autocrlf", "false"], self.origin)
        must(["git", "add", "-A"], self.origin, base_env())
        must(["git", "commit", "-q", "-m", "cold"], self.origin, base_env())

    def checkout(self, name):
        at = self.work / name / "src"
        must(["git", "clone", "-q", str(self.origin), str(at)], env=base_env())
        return at

    def build(self, src, target, env, onepass=False):
        """Every command of every workspace, as plain Cargo runs them. Seconds by command."""
        took = {"clippy": 0.0, "tests": 0.0, "build": 0.0}
        must(qualapp.PY + " bundle.py", src / "desk", base_env(), shell=True)  # the frontend: not Rust, not timed
        for ws, at in SPACES:
            flags = qualapp.FLAGS + at
            env_ws = dict(env, CARGO_TARGET_DIR=str(target / ws))
            cmds = [("tests", "cargo test %s --no-run" % flags), ("build", "cargo build %s" % flags)]
            if onepass:
                env_ws.update(RUSTC_WORKSPACE_WRAPPER="clippy-driver", CLIPPY_ARGS="-Dwarnings__CLIPPY_HACKERY__")
            else:
                cmds.insert(0, ("clippy", "cargo clippy %s --all-targets -- -D warnings" % flags))
            for kind, cmd in cmds:
                started = time.time()
                must(cmd, src / ws, env_ws, shell=True)
                took[kind] += time.time() - started
        return took

    def edit(self, src, text=None):
        path = src / "app" / "crates" / "cli" / "src" / "main.rs"
        body = path.read_text()
        body = OWN.sub(lambda m: "%s%d;" % (m.group(1), int(m.group(2)) + 1), body, count=1)
        path.write_text(body + (text or ""), newline="\n")

    def row(self, variant, request, took, note=""):
        total = sum(took.values())
        self.rows.append({"variant": variant, "request": request, "seconds": round(total, 2), "note": note,
                          **{k: round(v, 2) for k, v in took.items()}})
        print("  %-10s %-7s %8.2f s   clippy %7.2f   tests %7.2f   build %7.2f   %s"
              % (variant, request, total, took["clippy"], took["tests"], took["build"], note), flush=True)

    def variant(self, name, env=None, onepass=False, second=False, stats=None):
        env = base_env(**(env or {}))
        src, target = self.checkout(name), self.work / name / "target"
        self.row(name, "cold", self.build(src, target, env, onepass))
        if second:  # the same commit somewhere else, nothing built there yet: only the cache can help
            other = self.checkout(name + "-second")
            if stats:
                run(stats[0], env=env)
            took = self.build(other, self.work / (name + "-second") / "target", env, onepass)
            said = " ".join(run(stats[1], env=env).stdout.split()) if stats else ""
            found = re.findall(r"(?i)(cache hits|cache misses|hits|misses|non-cacheable calls)\D{0,24}?(\d+)", said)
            self.row(name, "second", took, ", ".join("%s %s" % pair for pair in found[:5]))
        self.edit(src)
        self.row(name, "leaf", self.build(src, target, env, onepass))
        if onepass:  # does the one pass still refuse what clippy refuses?
            self.edit(src, "\n#[allow(dead_code)]\nfn lint_me(v: &Vec<u8>) -> usize {\n    v.len()\n}\n")
            try:
                self.build(src, target, env, onepass)
                self.notes.append("%s: a clippy lint (ptr_arg) was NOT refused: the one pass does not hold what clippy holds" % name)
            except RuntimeError as err:
                held = "ptr_arg" in str(err) or "clippy" in str(err)
                self.notes.append("%s: a clippy lint (ptr_arg) %s" % (name, "is refused, as under clippy" if held else "failed the build for another reason: " + str(err)[-300:]))

    def linkers(self):
        out = []
        if sys.platform == "win32":
            for linker in ("lld-link", "rust-lld"):
                if shutil.which(linker):
                    out.append((linker, {"CARGO_TARGET_X86_64_PC_WINDOWS_MSVC_LINKER": linker, "CARGO_TARGET_AARCH64_PC_WINDOWS_MSVC_LINKER": linker}))
        elif sys.platform == "darwin":
            if shutil.which("ld64.lld"):
                out.append(("lld", {"RUSTFLAGS": "-C link-arg=-fuse-ld=lld"}))
        else:
            if shutil.which("mold"):
                out.append(("mold", {"RUSTFLAGS": "-C link-arg=-fuse-ld=mold"}))
            if shutil.which("wild"):
                shim = self.work / "tools" / "wild-as-ld"
                shim.mkdir(parents=True, exist_ok=True)
                if not (shim / "ld").exists():
                    os.symlink(shutil.which("wild"), shim / "ld")
                out.append(("wild", {"RUSTFLAGS": "-C link-arg=-B%s" % shim}))
        return out


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--work")
    parser.add_argument("--weight", type=int, default=24)
    parser.add_argument("--only", default="")
    parser.add_argument("--report")
    args = parser.parse_args()
    work = pathlib.Path(args.work or tempfile.mkdtemp(prefix="chain-")).resolve()
    work.mkdir(parents=True, exist_ok=True)
    only = set(filter(None, args.only.split(",")))
    chain = Chain(work, args.weight)
    chain.make()
    print("%s, %d cores, %s" % (platform.platform(), os.cpu_count() or 1, must(["rustc", "-V"]).strip()))
    print("Seconds for every command of every workspace, plain Cargo:\n", flush=True)

    def attempt(name, go):
        if only and name not in only:
            return
        try:
            go()
        except Skip as why:
            chain.notes.append("%s: not run: %s" % (name, why))
        except RuntimeError as err:
            if name == "base":
                raise SystemExit(str(err))
            chain.notes.append("%s: failed: %s" % (name, " ".join(str(err).split())[-400:]))

    attempt("base", lambda: chain.variant("base"))
    attempt("onepass", lambda: chain.variant("onepass", onepass=True))

    def sccache():
        tool = fetch_tool("mozilla/sccache", "sccache", work)
        env = {"RUSTC_WRAPPER": tool, "SCCACHE_DIR": str(work / "sccache-store"), "SCCACHE_CACHE_SIZE": "20G"}
        chain.variant("sccache", env, second=True, stats=([tool, "--zero-stats"], [tool, "--show-stats"]))
        run([tool, "--stop-server"], env=base_env(**env))

    def kache():
        tool = fetch_tool("kunobi-ninja/kache", "kache", work)
        env = {"RUSTC_WRAPPER": tool, "KACHE_CACHE_DIR": str(work / "kache-store"), "KACHE_DIR": str(work / "kache-store")}
        chain.variant("kache", env, second=True, stats=([tool, "--version"], [tool, "stats"]))

    attempt("sccache", sccache)
    attempt("kache", kache)
    for linker, env in chain.linkers():
        attempt(linker, lambda env=env, linker=linker: chain.variant(linker, env))
    if not chain.linkers():
        chain.notes.append("linkers: no other linker is on this machine")

    print()
    for note in chain.notes:
        print("  " + note)
    if args.report:
        pathlib.Path(args.report).write_text(json.dumps({"system": platform.platform(), "cores": os.cpu_count(), "rows": chain.rows,
                                                         "notes": chain.notes}, indent=1))


if __name__ == "__main__":
    main()
