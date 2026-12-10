#!/usr/bin/env python3
"""A fair race: the same commit, the same commands, under plain Cargo and
through the gate, on the qualification app (qualapp.py).

  python3 bench.py --gate /path/to/gate [--work DIR] [--sides plain,budget,ci,resident]

Sides
  plain     an ordinary checkout moved to the commit with git, then the
            checks and every step, one workspace after the other, Cargo with
            all the machine's cores. What a person or a CI script does.
  budget    the same with Cargo held to the gate's budget of compiles
            (CARGO_BUILD_JOBS), to tell the cost of the 80% rule (D41) from
            the cost of the gate.
  ci        `gate ci`: one process, no services.
  alone     `gate ci`, with the first build asked one workspace at a time.
            Only the cold request differs from ci: it shows what a
            repository's first build would cost if it went alone (not built
            into the gate: DECISIONS.md, "The branch qualification/claude").
  resident  `gate run`, then `gate wait`, with the two services running.

Each side keeps its own build folders from one request to the next, as it
would in use. Nothing is timed but the commands themselves.

Requests, in order
  cold      the first build
  again     the same commit again
  docs      a commit that changes only a file no workspace reads
  leaf      an edit to the program's own source (little to rebuild)
  root      an edit to the library everything uses (both workspaces rebuild)
  tools     an edit in the second workspace only
  front     an edit to the frontend's source in the third (its setup step runs)
  both      an edit in each of the first two workspaces
  second    a second app with the same dependencies, built for the first
            time on this machine (its own repository, its own build folders)
"""
import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile
import time

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import qualapp  # noqa: E402

REQUESTS = ("cold", "again", "docs", "leaf", "root", "tools", "front", "both", "second")
CLEAN = {"RUSTFLAGS", "RUSTDOCFLAGS", "RUSTC_WRAPPER", "RUSTC", "CARGO_TARGET_DIR", "CARGO_BUILD_JOBS", "CARGO_INCREMENTAL",
         "CARGO_ENCODED_RUSTFLAGS", "MAKEFLAGS", "CARGO_MAKEFLAGS", "GATE_HOME", "RUSTC_WORKSPACE_WRAPPER", "CLIPPY_ARGS"}
OWN = re.compile(r"(const OWN: u64 = )(\d+);")


def run(cmd, cwd=None, env=None, shell=False):
    return subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env, shell=shell, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          text=True, encoding="utf-8", errors="replace")


def must(cmd, cwd=None, env=None, shell=False):
    done = run(cmd, cwd, env, shell)
    if done.returncode != 0:
        raise SystemExit("failed: %s\n%s%s" % (cmd, done.stdout[-4000:], done.stderr[-4000:]))
    return done.stdout


class Bench:
    def __init__(self, gate, work, weight, standard, one_pass=False):
        self.gate, self.work, self.weight = str(pathlib.Path(gate).resolve()), pathlib.Path(work), weight
        self.FLOOR = [str(pathlib.Path(standard).resolve())]
        self.repo = self.work / "qual"
        self.steps, self.one_pass = qualapp.steps(one_pass), one_pass
        self.shas, self.procs, self.budget = {}, {}, 0

    def env(self, **more):
        env = {k: v for k, v in os.environ.items() if k.upper() not in CLEAN and not k.upper().startswith("CARGO_PROFILE_")}
        # An empty RUSTC_WRAPPER is Cargo's own way to say "no wrapper", over its config: on a machine where
        # `gate standin block` wrote one into ~/.cargo/config.toml, plain Cargo here is still plain (the Dell, 11 December).
        env.update(RUSTC_WRAPPER="", CARGO_NET_OFFLINE="true", GIT_AUTHOR_NAME="bench", GIT_AUTHOR_EMAIL="bench@example.invalid",
                   GIT_COMMITTER_NAME="bench", GIT_COMMITTER_EMAIL="bench@example.invalid", GIT_CONFIG_NOSYSTEM="1")
        env.update(more)
        return env

    # -- the app and its commits ------------------------------------------

    def bump(self, rel):
        path = self.repo / rel
        text = path.read_text()
        assert OWN.search(text), rel
        path.write_text(OWN.sub(lambda m: "%s%d;" % (m.group(1), int(m.group(2)) + 1), text, count=1), newline="\n")

    def commit(self, name):
        must(["git", "add", "-A"], self.repo, self.env())
        must(["git", "commit", "-q", "--allow-empty", "-m", name], self.repo, self.env())
        self.shas[name] = must(["git", "rev-parse", "HEAD"], self.repo).strip()

    breach, with_kache, kache_env = None, False, None
    # The standard's check (src/standard, built as gate-standard) as the machine's
    # floor (Rev 5, F3): the gate runs it as floor.json pins it, and the step
    # list only names it. A breach takes the check out, which a floor would
    # refuse, so a breach runs with none.

    def floor(self):
        return not self.breach

    def make(self):
        qualapp.write(self.repo, self.weight)
        if self.breach:  # the standard's own check would refuse the commit: what breaking a rule costs is what is measured
            self.steps["checks"] = [c for c in self.steps["checks"] if c["id"] != "standard"]
        if self.with_kache:  # declared for every side, set only for the kache side
            self.steps["env"] = self.steps.get("env", []) + ["RUSTC", "KACHE_CACHE_DIR", "KACHE_DIR"]
        if self.breach == "reads-all":  # every workspace and check reads the whole repository
            for item in self.steps["checks"] + self.steps["workspaces"]:
                item["reads"] = ["."]
        elif self.breach == "setup-unread":  # the frontend's build declares nothing it reads or makes
            for space in self.steps["workspaces"]:
                for step in space.get("setup", []):
                    step.pop("reads", None)
        elif self.breach == "own-profile":  # the second workspace keeps a release profile of its own
            with open(self.repo / "tools" / "Cargo.toml", "a", newline="\n") as f:
                f.write("\n[profile.release]\ncodegen-units = 4\n")
        (self.repo / "gate.json").write_text(json.dumps(self.steps, indent=1) + "\n", newline="\n")
        net = self.env()
        net.pop("CARGO_NET_OFFLINE")
        qualapp.prepare(self.repo, net)
        must(["git", "init", "-q", "-b", "main", str(self.repo)])
        must(["git", "config", "core.autocrlf", "false"], self.repo)
        self.commit("cold")
        self.shas["again"] = self.shas["cold"]
        with open(self.repo / "docs" / "README.md", "a", newline="\n") as f:
            f.write("More words.\n")
        self.commit("docs")
        self.bump("app/crates/cli/src/main.rs")
        self.commit("leaf")
        self.bump("app/crates/core/src/lib.rs")
        self.commit("root")
        self.bump("tools/tool/src/main.rs")
        self.commit("tools")
        with open(self.repo / "desk" / "web" / "index.src", "a", newline="\n") as f:
            f.write("and a panel\n")
        self.commit("front")
        self.bump("app/crates/cli/src/main.rs")
        self.bump("tools/tool/src/main.rs")
        self.commit("both")
        self.shas["second"] = self.shas["both"]
        self.second = self.work / "second" / "qual-two"  # another repository: the same commit, somewhere else
        must(["git", "clone", "-q", str(self.repo), str(self.second)], env=self.env())

    # -- plain Cargo ---------------------------------------------------------

    def plain(self, side, sha, jobs=None, second=False):
        ref = self.work / side / ("checkout-two" if second else "checkout")
        if not ref.is_dir():  # getting the repository is not part of any request
            must(["git", "clone", "-q", str(self.second if second else self.repo), str(ref)], env=self.env())
        more = {"CARGO_BUILD_JOBS": str(jobs)} if jobs else {}
        started, work = time.time(), 0.0
        must(["git", "fetch", "-q", "origin"], ref, self.env())
        must(["git", "checkout", "-q", "--detach", sha], ref, self.env())
        for check in self.steps["checks"]:
            if check.get("standard"):
                must(self.FLOOR, ref, self.env(**more))
            else:
                must(check["cmd"], ref / check.get("dir", "."), self.env(**more), shell=True)
        for space in self.steps["workspaces"]:
            env = self.env(CARGO_TARGET_DIR=str(self.work / side / ("target-two" if second else "target") / space["id"]), **more)
            if self.one_pass:  # plain Cargo lints in the same pass too: the same work on both sides
                env.update(RUSTC_WORKSPACE_WRAPPER="clippy-driver", CLIPPY_ARGS="-Dwarnings__CLIPPY_HACKERY__")
            for kind in ("setup", "b", "build", "package", "tests"):
                for step in space.get(kind, []):
                    at = time.time()
                    must(step if isinstance(step, str) else step["cmd"], ref / space["dir"], env, shell=True)
                    work += time.time() - at
        return {"seconds": time.time() - started, "steps": work}

    # -- the gate --------------------------------------------------------------

    def home(self, side):
        home = self.work / side / "home"
        if not home.is_dir():
            home.mkdir(parents=True)  # the steps are each repository's own gate.json
            if self.floor():
                digests = [hashlib.sha256(pathlib.Path(p).read_bytes()).hexdigest() for p in self.FLOOR]
                (home / "floor.json").write_text(json.dumps({"cmd": self.FLOOR, "sha256": digests}))
            must([self.gate, "standin", "install"], env=self.env(GATE_HOME=str(home)))
        return home

    def jobs_of(self, home, names):
        out = []
        for name in sorted(names):
            path = home / "jobs" / name / "result.json"
            job = json.loads(path.read_text()) if path.is_file() else {"status": "no result", "steps": []}
            self.budget = max(self.budget, (job.get("budget") or {}).get("budget", 0))
            out.append({"workspace": job.get("workspace"), "status": job.get("status"),
                        "queued_at": int(name.split("-")[0]) / 1e9, "started_at": job.get("started", 0), "ended_at": job.get("ended", 0),
                        "waited": round(job.get("started", 0) - int(name.split("-")[0]) / 1e9, 3) if job.get("started") else None,
                        "seconds": round(job.get("ended", 0) - job.get("started", 0), 3),
                        "steps": [[s.get("name"), s.get("status"), round(s.get("seconds") or 0, 3)] for s in job.get("steps", [])],
                        "failed": [(s.get("name"), s.get("tail") or s.get("reason")) for s in job.get("steps", []) if s.get("status") == "fail"]
                        + ([("job", job["reason"])] if job.get("reason") else [])})
        return out

    def summed(self, done, started, jobs):
        ok = done.returncode == 0 and all(j["status"] == "pass" for j in jobs)
        if not ok:
            why = "\n".join("  %s %s: %s" % (j["workspace"], name, tail) for j in jobs for name, tail in j["failed"])
            raise SystemExit("the gate did not pass a request plain Cargo passes:\n%s\n%s%s" % (why, done.stdout[-1500:], done.stderr[-1500:]))
        ended = time.time()
        got = {"seconds": ended - started, "steps": sum(s[2] for j in jobs for s in j["steps"]), "jobs": jobs}
        if jobs:  # where the time went: before the first job was queued, until it started, in the jobs, after the last
            got["phases"] = [round(min(j["queued_at"] for j in jobs) - started, 2), round(min(j["started_at"] for j in jobs) - min(j["queued_at"] for j in jobs), 2),
                             round(max(j["ended_at"] for j in jobs) - min(j["started_at"] for j in jobs), 2), round(ended - max(j["ended_at"] for j in jobs), 2)]
        return got

    KACHE_SHIM = """use std::process::{exit, Command};
fn main() {
    let conf = std::fs::read_to_string(std::env::current_exe().unwrap().with_file_name("kache-shim.conf")).unwrap();
    let mut lines = conf.lines();
    let (kache, rustc) = (lines.next().unwrap(), lines.next().unwrap());
    let status = Command::new(kache).arg(rustc).args(std::env::args_os().skip(1)).status().unwrap();
    exit(status.code().unwrap_or(1));
}
"""

    def kache(self):
        """kache behind the gate (the owner, 10 December: "race kache once behind the gate"). Cargo takes one
        wrapper and the gate's stand-in is it, so kache goes where the compiler is named: RUSTC is a small
        program that hands each compile to kache with the real compiler. The step list declares RUSTC and
        kache's folder, so they reach the steps and are in their keys. Returns the variables of that side."""
        import chain
        tool = chain.fetch_tool("kunobi-ninja/kache", "kache", self.work)
        folder = self.work / "kache-shim"
        folder.mkdir(parents=True, exist_ok=True)
        real = must(["rustup", "which", "rustc"], self.repo / "app", self.env()).strip()
        (folder / "shim.rs").write_text(self.KACHE_SHIM)
        shim = folder / ("rustc" + (".exe" if os.name == "nt" else ""))  # by that name: clippy's compiler looks for it
        must([real, "-O", "--edition", "2021", "-o", str(shim), str(folder / "shim.rs")])
        (folder / "kache-shim.conf").write_text("%s\n%s\n" % (tool, real))
        return {"RUSTC": str(shim), "KACHE_CACHE_DIR": str(self.work / "kache-store"), "KACHE_DIR": str(self.work / "kache-store")}

    def ci(self, side, sha, repo, alone=False, more=None):
        home = self.home(side)
        known = {p.parent.name for p in (home / "jobs").glob("*/result.json")}
        started = time.time()
        for ws in [s["id"] for s in self.steps["workspaces"]][:-1] if alone else []:
            must([self.gate, "ci", str(repo), "--to", "package", "--commit", sha, "--workspace", ws, "--json"], env=self.env(GATE_HOME=str(home)))
        done = run([self.gate, "ci", str(repo), "--to", "package", "--commit", sha, "--json"], env=self.env(GATE_HOME=str(home), **(more or {})))
        new = {p.parent.name for p in (home / "jobs").glob("*/result.json")} - known
        return self.summed(done, started, self.jobs_of(home, new))

    def resident(self, side, sha, repo):
        home = self.home(side)
        env = self.env(GATE_HOME=str(home))
        if not self.procs:
            for name in ("serve", "broker"):
                self.procs[name] = subprocess.Popen([self.gate, name], env=env, cwd=str(self.work), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            deadline = time.time() + 20
            while time.time() < deadline and not all((home / "state" / (n + ".alive")).exists() for n in ("gate", "broker")):
                time.sleep(0.05)
        started = time.time()
        done = run([self.gate, "run", str(repo), "--to", "package", "--commit", sha, "--json"], env=env)
        try:
            reply = json.loads(done.stdout[done.stdout.index("{"):])
        except ValueError:
            reply = {}
        names = [j["job"] for j in reply.get("jobs", [])]
        if names:
            done = run([self.gate, "wait"] + names, env=env)
        return self.summed(done, started, self.jobs_of(home, names))

    def why_compiled(self, side, got):
        """What Cargo said of the registry crates in each job's first step: reused, or compiled, and why."""
        for job in got.get("jobs", []):
            logs = sorted((self.home(side) / "jobs").glob("*/01-b-1.log"))
            for log in logs:
                text = log.read_text(errors="replace")
                if ("/ws/%s/" % job["workspace"]) not in text or log.stat().st_mtime < job["started_at"] - 1:
                    continue
                fresh = len(re.findall(r"^\s+Fresh \S+ v", text, re.M))
                compiled = re.findall(r"^\s+(?:Compiling|Checking) (\S+) v\S+$", text, re.M)  # no path: from a registry
                dirty = re.findall(r"^\s+Dirty (.+)$", text, re.M)[:3]
                print("      %s %s: %d fresh, %d registry crates compiled%s" % (side, job["workspace"], fresh, len(compiled),
                      "; " + " | ".join(dirty) if dirty else ""), flush=True)
                break

    def stop(self):
        for proc in self.procs.values():
            proc.terminate()
        for proc in self.procs.values():
            try:
                proc.wait(20)
            except subprocess.TimeoutExpired:
                proc.kill()
        self.procs = {}

    # -- the race --------------------------------------------------------------

    def race(self, sides):
        table = {}
        try:
            for side in sides:
                for name in REQUESTS:
                    sha, second = self.shas[name], name == "second"
                    repo = self.second if second else self.repo
                    if side == "plain":
                        got = self.plain(side, sha, second=second)
                    elif side == "budget":
                        got = self.plain(side, sha, self.budget or max(1, int((os.cpu_count() or 1) * 0.8)), second)
                    elif side in ("ci", "alone"):
                        got = self.ci(side, sha, repo, alone=side == "alone" and name == "cold")
                    elif side == "kache":
                        got = self.ci(side, sha, repo, more=self.kache_env)
                    else:
                        got = self.resident(side, sha, repo)
                    table.setdefault(name, {})[side] = got
                    if side in ("ci", "resident") and name in ("cold", "second"):
                        self.why_compiled(side, got)
                    print("  %-9s %-6s %7.2f s   in the steps %7.2f s%s" % (side, name, got["seconds"], got["steps"],
                          "   checks %.2f, to start %.2f, jobs %.2f, after %.2f" % tuple(got["phases"]) if got.get("phases") else ""), flush=True)
        finally:
            self.stop()
        return table


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--gate", required=True)
    parser.add_argument("--standard", help="the standard's check, built from src/standard (built here if not given)")
    parser.add_argument("--work")
    parser.add_argument("--weight", type=int, default=24, help="record types in each library: the app's compile weight")
    parser.add_argument("--sides", default="ci,resident,plain,budget")
    parser.add_argument("--breach", choices=["reads-all", "own-profile", "setup-unread"],
                        help="the app breaks one rule of STANDARD.md, to measure what that rule is worth")
    parser.add_argument("--one-pass", action="store_true",
                        help="the app says one_pass: no clippy step, lint while compiling (plain Cargo does the same)")
    parser.add_argument("--keep", action="store_true")
    parser.add_argument("--report")
    args = parser.parse_args()
    work = pathlib.Path(args.work or tempfile.mkdtemp(prefix="gate-bench-"))
    if work.exists() and any(work.iterdir()):
        raise SystemExit("%s is not empty" % work)
    work.mkdir(parents=True, exist_ok=True)
    standard = args.standard
    if not standard:  # beside the work folder, not in it: the work folder is the race's own
        standard = str(pathlib.Path(tempfile.mkdtemp(prefix="gate-standard-")) / ("gate-standard" + (".exe" if os.name == "nt" else "")))
        must(["go", "build", "-trimpath", "-o", standard, "./standard"], pathlib.Path(__file__).resolve().parent.parent / "src",
             dict(os.environ, GOFLAGS="-buildvcs=false"))
    bench = Bench(args.gate, work, args.weight, standard, args.one_pass)
    bench.breach = args.breach
    sides = [s for s in args.sides.split(",") if s]
    bench.with_kache = "kache" in sides
    bench.make()
    if bench.with_kache:
        import chain
        try:
            bench.kache_env = bench.kache()
        except (chain.Skip, SystemExit) as why:  # no release for this system, or no way to fetch it: said, not failed
            print("kache behind the gate: not run: %s" % " ".join(str(why).split())[-300:], flush=True)
            sides.remove("kache")
    print("the qualification app, weight %d, %d cores, %s" % (args.weight, os.cpu_count() or 1,
          must(["cargo", "-V"], bench.repo / "app", bench.env()).strip()), flush=True)
    table = bench.race(sides)
    print("\nbudget %d of %d cores. Seconds for each request:\n" % (bench.budget, os.cpu_count() or 1))
    print("  %-7s" % "" + "".join("%10s" % s for s in sides))
    for name in REQUESTS:
        print("  %-7s" % name + "".join("%10.2f" % table[name][s]["seconds"] for s in sides))
    print("  %-7s" % "all" + "".join("%10.2f" % sum(table[n][s]["seconds"] for n in REQUESTS) for s in sides))
    if args.report:
        pathlib.Path(args.report).write_text(json.dumps({"cores": os.cpu_count(), "budget": bench.budget, "weight": args.weight,
                                                         "sides": sides, "requests": table}, indent=1))
    if not args.keep and not args.work:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
