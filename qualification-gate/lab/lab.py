#!/usr/bin/env python3
"""The referee: the gate against plain Cargo, on random repositories.

For one seed the lab makes a random repository (world.py) and a random list
of events: edits, a documents-only commit, an empty commit, a tag, a return
to an earlier commit, stray files in the build folder, a lost or damaged
program, a changed variable, a commit that fails Class A, a new build of the
gate. Each event is done twice:

  the referee   plain Cargo, in an ordinary checkout that is moved from
                commit to commit and keeps its build folder;
  the gate      the same commit asked of the gate.

Nothing is expected by hand. After each event the gate must have

  1. had the compiler write exactly what plain Cargo wrote: no more (work
     repeated), no less (something stale kept);
  2. handed on programs that print what the referee's print;
  3. started no compiler for a commit whose Class A fails, and none in the
     test lane;
  4. never had more compiles running at once than its budget;
  5. answered the same request again with nothing run and nothing written.

Compiles are counted by a program named rustc that the lab puts in front of
the real compiler (shim.rs), and by reading the build folders from the disk.
Neither is the gate's own report.

A seed that fails prints itself. `lab.py --gate <gate> --seed N` replays it.

Usage: lab.py --gate <gate binary> [--seed N | --seeds A-B] [--events K]
              [--event NAME] [--work DIR] [--keep] [--report FILE]
Exit 0: every seed held. Exit 1: findings, listed. Exit 2: the lab itself broke.
"""
import argparse
import json
import os
import pathlib
import random
import re
import shutil
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from world import World  # noqa: E402

HERE = pathlib.Path(__file__).resolve().parent
EXE = ".exe" if os.name == "nt" else ""
HASHED = re.compile(r"^(?:lib)?(?P<n>[A-Za-z0-9_]+)-[0-9a-f]{16}(?P<ext>\..+)?$")
RAN = {"out", "output", "stderr", "invoked.timestamp", "root-output"}
FINAL = {"", ".rlib", ".rmeta", ".d", ".so", ".dylib", ".dll", ".exe", ".pdb", ".lib", ".a", ".dll.lib", ".dll.exp"}
# What a caller's shell may hold that must not change a build (the referee never has them).
CLEAN = ("RUSTFLAGS", "RUSTDOCFLAGS", "RUSTC", "RUSTC_WRAPPER", "RUSTC_WORKSPACE_WRAPPER", "CARGO_TARGET_DIR",
         "CARGO_BUILD_JOBS", "CARGO_ENCODED_RUSTFLAGS", "MAKEFLAGS", "CARGO_MAKEFLAGS", "GATE_HOME", "GATE_CORE_SHARE")


class LabBroke(Exception):
    """The lab could not do its own part: not a finding about the gate."""


def run(cmd, cwd=None, env=None, shell=False):
    return subprocess.run(cmd, cwd=cwd, env=env, shell=shell, capture_output=True, text=True, errors="replace")


def must(cmd, cwd=None, env=None, shell=False):
    done = run(cmd, cwd, env, shell)
    if done.returncode != 0:
        raise LabBroke("%s (in %s): %s%s" % (cmd, cwd, done.stdout[-2000:], done.stderr[-2000:]))
    return done.stdout


class Lab:
    def __init__(self, seed, gate, work, events, only=None):
        self.seed, self.gate, self.count, self.only = seed, str(pathlib.Path(gate).resolve()), events, only
        self.rng = random.Random(seed)
        self.dir = pathlib.Path(work, "seed-%d" % seed)
        shutil.rmtree(self.dir, ignore_errors=True)
        self.repo, self.ref = self.dir / ("w%d" % seed), self.dir / "ref"
        self.home, self.ref_target = self.dir / "home", self.dir / "ref-target"
        self.log = self.dir / "compiles.log"
        self.findings, self.rows, self.targets = [], [], {}
        self.flavour, self.noise, self.swaps, self.tags = "a", None, 0, 0
        self.peak, self.budget, self.gate_s, self.ref_s, self.at_peak = 0, 0, 0.0, 0.0, []
        self.shas, self.step, self.what = [], 0, "start"
        self.packages, self.procs, self.held, self.bad = {}, {}, None, set()
        self.resident = self.rng.random() < 0.4  # the resident services, or one process per request

    # -- setting up ----------------------------------------------------------

    def env(self, **more):
        env = {k: v for k, v in os.environ.items() if k.upper() not in CLEAN and not k.upper().startswith("CARGO_PROFILE_")}
        env["PATH"] = os.pathsep.join([str(self.dir / "shim"), self.bin, env.get("PATH", "")])
        # An empty RUSTC_WRAPPER is Cargo's own way to say "no wrapper", over its config: on a machine where
        # `gate standin block` wrote one into ~/.cargo/config.toml, plain Cargo here is still plain (the Dell, 11 December).
        env.update(RUSTC_WRAPPER="", LAB_FLAVOUR=self.flavour, CARGO_NET_OFFLINE="true", GIT_AUTHOR_NAME="lab", GIT_AUTHOR_EMAIL="lab@example.invalid",
                   GIT_COMMITTER_NAME="lab", GIT_COMMITTER_EMAIL="lab@example.invalid", GIT_CONFIG_NOSYSTEM="1")
        env.update(more)
        return env

    def setup(self):
        self.dir.mkdir(parents=True)
        sysroot = must(["rustc", "--print", "sysroot"]).strip()
        self.bin = str(pathlib.Path(sysroot, "bin"))
        shim = self.dir / "shim"
        shim.mkdir()
        must([str(pathlib.Path(self.bin, "rustc" + EXE)), "-O", str(HERE / "shim.rs"), "-o", str(shim / ("rustc" + EXE))])
        (shim / "lab.conf").write_text("%s\n%s\n" % (pathlib.Path(self.bin, "rustc" + EXE), self.log))
        self.world = World(self.rng, self.repo)
        self.world.write()
        (self.dir / "world.json").write_text(self.world.dump())
        self.spaces = self.world.steps()["workspaces"]
        for space in self.spaces:
            must(["cargo", "generate-lockfile", "--offline"], self.repo / space["dir"], self.env())
            must(["cargo", "fmt", "--all"], self.repo / space["dir"], self.env())
        (self.repo / "gate.json").write_text(json.dumps(self.world.steps(), indent=1) + "\n", newline="\n")
        must(["git", "init", "-q", "-b", "main", str(self.repo)])
        must(["git", "config", "core.autocrlf", "false"], self.repo)
        self.commit("the world")
        self.home.mkdir(parents=True)
        must([self.gate, "standin", "install"], env=self.env(GATE_HOME=str(self.home)))
        if self.resident:
            self.services(True)

    def commit(self, message, empty=False):
        must(["git", "add", "-A"], self.repo, self.env())
        must(["git", "commit", "-q", "-m", message] + (["--allow-empty"] if empty else []), self.repo, self.env())
        sha = must(["git", "rev-parse", "HEAD"], self.repo).strip()
        self.shas.append(sha)
        return sha

    # -- observing -----------------------------------------------------------

    def found(self, kind, detail):
        self.findings.append({"seed": self.seed, "step": self.step, "event": self.what, "kind": kind, "detail": detail})
        print("    FINDING %s: %s" % (kind, detail), flush=True)

    @staticmethod
    def snap(target):
        seen, release = {}, pathlib.Path(target, "release")
        for area in ("deps", "build", "examples"):
            base = release / area
            for f in (base.rglob("*") if base.is_dir() else ()):
                if f.is_file():
                    st = f.stat()
                    seen[f.relative_to(release).as_posix()] = (st.st_size, st.st_mtime_ns)
        return seen

    @staticmethod
    def wrote(before, after):
        """What the compiler and the build scripts wrote, as (place, crate, kind)."""
        units = set()
        for rel, stamp in after.items():
            if before.get(rel) == stamp:
                continue
            parts = rel.split("/")
            named = HASHED.match(parts[1])
            if named and parts[0] == "build":
                units.add(("build", named.group("n"), "ran" if len(parts) > 2 and parts[2] in RAN else "script"))
            elif named and len(parts) == 2 and (named.group("ext") or "") in FINAL:
                units.add((parts[0], named.group("n"), (named.group("ext") or ".program")[1:]))
        return units

    def compiles(self, since):
        """The compiles the shim saw from byte `since` of its log: (rows, the most at once)."""
        if not self.log.exists():
            return [], 0
        with open(self.log, "rb") as f:
            f.seek(since)
            lines = f.read().decode(errors="replace").splitlines()
        starts, marks = [], []
        for line in lines:
            part = line.split()
            if part and part[0] == "S" and len(part) >= 6:
                starts.append({"crate": part[3], "kind": part[4], "lane": part[5], "unit": part[6] if len(part) > 6 else "-"})
                marks.append((float(part[2]), 1, part[1], "%s(%s)" % (part[3], part[5])))
            elif part and part[0] == "E" and len(part) >= 3:
                marks.append((float(part[2]), -1, part[1], ""))
        ended = {m[2] for m in marks if m[1] < 0}
        # A compile that was killed has no end in the log: it is not counted as running on.
        marks = [m for m in marks if m[1] < 0 or m[2] in ended or self.there(m[2])]
        running, most, self.at_peak = {}, 0, []
        for _, change, pid, name in sorted(marks):
            if change > 0:
                running[pid] = name
            else:
                running.pop(pid, None)
            if len(running) > most:
                most, self.at_peak = len(running), sorted(running.values())
        return starts, most

    @staticmethod
    def there(pid):
        """Is that process still running? One that has ended and waits to be collected is not."""
        try:
            if os.name == "nt":
                return str(pid) in run(["tasklist", "/FI", "PID eq %s" % pid, "/NH"]).stdout
            stat = pathlib.Path("/proc/%s/stat" % pid)
            if stat.exists():
                return stat.read_text().rsplit(")", 1)[1].split()[0] != "Z"
            if pathlib.Path("/proc/self/stat").exists():
                return False
            os.kill(int(pid), 0)
            return True
        except (OSError, IndexError):
            return False

    def mark(self):
        return self.log.stat().st_size if self.log.exists() else 0

    def printed(self, program):
        program = pathlib.Path(str(program) + EXE)
        if not program.is_file():
            return "(no program)"
        done = run([str(program)])
        return done.stdout.strip() if done.returncode == 0 else "(exit %d)" % done.returncode

    # -- the two sides -------------------------------------------------------

    def referee(self, sha):
        """Plain Cargo on the commit. Returns what was written, by workspace.

        Each workspace has an ordinary checkout of its own, with its own build
        folder. A checkout is moved only when the commit differs in something
        the workspace reads: a workspace is not asked to build for a change
        elsewhere. Moving rewrites only the files that differ, as git does.
        """
        started, wrote = time.time(), {}
        for space in self.spaces:
            ref = self.ref / space["id"]
            if not ref.is_dir():
                must(["git", "clone", "-q", str(self.repo), str(ref)], env=self.env())
                must(["git", "checkout", "-q", "--detach", self.shas[0]], ref, self.env())
            must(["git", "fetch", "-q", "--tags", "origin"], ref, self.env())
            at = must(["git", "rev-parse", "HEAD"], ref).strip()
            if at != sha and run(["git", "diff", "--quiet", at, sha, "--"] + space["reads"], ref).returncode != 0:
                must(["git", "checkout", "-q", "--detach", sha], ref, self.env())
            target = self.ref_target / space["id"]
            before = self.snap(target)
            env = self.env(CARGO_TARGET_DIR=str(target))
            for kind in ("setup", "b", "build", "package", "tests"):
                for step in space.get(kind, []):
                    cmd = step if isinstance(step, str) else step["cmd"]
                    done = run(cmd, ref / space["dir"], env, shell=True)
                    if done.returncode != 0:
                        raise LabBroke("the referee's own step failed: %s\n%s%s" % (cmd, done.stdout[-3000:], done.stderr[-3000:]))
            wrote[space["id"]] = self.wrote(before, self.snap(target))
        self.ref_s += time.time() - started
        return wrote

    def jobs(self):
        return {p.parent.name for p in (self.home / "jobs").glob("*/result.json")}

    def services(self, up):
        """Start or stop the gate service and the broker (resident seeds only)."""
        if up:
            self.held = (self.flavour, self.noise)
            for name in ("serve", "broker"):
                self.procs[name] = subprocess.Popen([self.gate, name], env=self.genv(), cwd=str(self.dir),
                                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            deadline = time.time() + 20
            while time.time() < deadline and not all((self.home / "state" / (n + ".alive")).exists() for n in ("gate", "broker")):
                time.sleep(0.05)
            return
        for proc in self.procs.values():
            proc.terminate()
        for proc in self.procs.values():
            try:
                proc.wait(timeout=20)
            except subprocess.TimeoutExpired:
                proc.kill()
        self.procs = {}
        deadline = time.time() + 60  # jobs in hand finish in their own runners
        while time.time() < deadline and (list((self.home / "state" / "running").glob("*.json")) or list((self.home / "state" / "testing").glob("*.json"))):
            time.sleep(0.2)
        for name in ("gate", "broker"):
            (self.home / "state" / (name + ".alive")).unlink(missing_ok=True)

    def genv(self, **more):
        env = self.env(GATE_HOME=str(self.home), **more)
        if self.noise:
            env.update(self.noise)
        return env

    def submit(self, sha, to="package", workspace=None):
        """A request to the resident gate: the reply, without waiting for its jobs."""
        done = run([self.gate, "run", str(self.repo), "--to", to, "--commit", sha, "--json"] + (["--workspace", workspace] if workspace else []), env=self.genv())
        try:
            return done, json.loads(done.stdout[done.stdout.index("{"):])
        except ValueError:
            return done, {}

    def result(self, job, seconds=900):
        path = self.home / "jobs" / job / "result.json"
        deadline = time.time() + seconds
        while time.time() < deadline:
            if path.is_file() and not list((self.home / "state" / "running").glob(job + ".json")) and not list((self.home / "state" / "testing").glob(job + ".json")):
                try:
                    return json.loads(path.read_text())
                except ValueError:
                    pass
            time.sleep(0.1)
        return {"status": "no result after %d s" % seconds, "workspace": "?", "job": job}

    def ask(self, sha, **more):
        """One request of the gate for the commit, and everything it started, to the end."""
        since, started = self.mark(), time.time()
        before = {ws: self.snap(target) for ws, target in self.targets.items()}
        if self.resident:
            if self.held != (self.flavour, self.noise):  # the services hold the environment they were started in
                self.services(False)
                self.services(True)
            done, reply = self.submit(sha)
            jobs = [self.result(j["job"]) for j in reply.get("jobs", [])]
        else:
            known = self.jobs()
            done = run([self.gate, "ci", str(self.repo), "--to", "package", "--commit", sha, "--json"], env=self.genv(**more))
            try:
                reply = json.loads(done.stdout[done.stdout.index("{"):])
            except ValueError:
                reply = {}
            jobs = [json.loads((self.home / "jobs" / name / "result.json").read_text()) for name in sorted(self.jobs() - known)]
        return self.seen(done, reply, jobs, before, since, started)

    def seen(self, done, reply, jobs, before, since, started):
        seconds = time.time() - started
        self.gate_s += seconds
        for job in jobs:
            if job.get("target"):
                self.targets[job["workspace"]] = job["target"]
            self.budget = max(self.budget, (job.get("budget") or {}).get("budget", 0))
        after = {ws: self.snap(target) for ws, target in self.targets.items()}
        wrote = {ws: self.wrote(before.get(ws, {}), after[ws]) for ws in after}
        # What the gate gave a build folder that had compiled nothing: a file another build folder
        # held before the request, there now with the same size and time. A copy, not a compile.
        given = {ws: self.wrote({}, {rel: stamp for rel, stamp in files.items() if rel not in before.get(ws, {})
                                     and any(o != ws and held.get(rel) == stamp for o, held in before.items())}) for ws, files in after.items()}
        starts, most = self.compiles(since)
        held = {rel for files in before.values() for rel in files}
        cold = [ws for ws in after if not before.get(ws)]
        seen = set()
        for start in starts:
            if not start["crate"].startswith("vend_"):
                continue
            unit = (start["crate"], start["kind"], start["unit"])
            if unit in seen:
                self.found("compiled-twice", "a registry crate was compiled twice in one request: %s" % (unit,))
            elif cold and before and any(rel.startswith("deps/lib%s%s." % (start["crate"], start["unit"])) for rel in held):
                self.found("compiled-what-was-there", "%s was compiled for a build folder that had compiled nothing (%s), while another held it" % (unit, cold))
            seen.add(unit)
        self.peak = max(self.peak, most)
        for job in jobs:  # what each workspace last handed on
            for step in job.get("steps", []):
                if step.get("artifacts") and step.get("status") in ("pass", "cached"):
                    self.packages[job.get("workspace")] = pathlib.Path(step["artifacts"], "package")
        ok = done.returncode == 0 and reply.get("status") in ("pass", "queued") and all(j.get("status") == "pass" for j in jobs)
        return {"ok": ok, "code": done.returncode, "reply": reply, "jobs": jobs, "wrote": wrote, "given": given, "starts": starts, "most": most,
                "peak": list(self.at_peak), "seconds": seconds, "out": done.stdout[-3000:] + done.stderr[-3000:]}

    def alive(self, since):
        """Compiles the shim saw start and not end, whose process is still there."""
        if not self.log.exists():
            return []
        open_, lines = {}, self.log.read_bytes()[since:].decode(errors="replace").splitlines()
        for line in lines:
            part = line.split()
            if part and part[0] == "S" and len(part) >= 4:
                open_[part[1]] = part[3]
            elif part and part[0] == "E" and len(part) >= 2:
                open_.pop(part[1], None)
        left = ["%s (pid %s)" % (crate, pid) for pid, crate in open_.items() if self.there(pid)]
        return left

    def why(self, got):
        """The gate's own words for a request that did not pass."""
        said = []
        for job in got["jobs"]:
            for step in job.get("steps", []):
                if step.get("status") == "fail":
                    said.append("%s %s: %s %s" % (job.get("workspace"), step.get("name"), step.get("reason", ""), (step.get("tail") or "")[-600:]))
            if job.get("reason"):
                said.append("%s: %s" % (job.get("workspace"), job["reason"]))
        klass = got["reply"].get("class_a") or {}
        for check in klass.get("checks", []) if klass.get("status") not in (None, "pass") else []:
            if check.get("status") not in ("pass", "cached"):
                said.append("check %s: %s" % (check.get("id"), (check.get("tail") or "")[-300:]))
        return "; ".join(said) or "status %r, exit %s: %s" % (got["reply"].get("status"), got["code"], got["out"][-600:])

    # -- judging -------------------------------------------------------------

    def judge(self, sha, want, got, programs=True, quiet=False):
        if quiet and got["ok"]:
            ran = ["%s %s" % (j.get("workspace"), s.get("name")) for j in got["jobs"] for s in j.get("steps", []) if s.get("status") == "pass"]
            if ran:
                self.found("reran-unchanged", "nothing any step reads changed, and these ran again: %s" % ran)
        if not got["ok"]:
            self.found("gate-failed", self.why(got))
            again = self.ask(sha)
            if not again["ok"]:
                self.found("gate-failed-twice", self.why(again))
                return False
            got = {**again, "wrote": {ws: got["wrote"].get(ws, set()) | again["wrote"].get(ws, set()) for ws in again["wrote"]},
                   "given": {ws: got["given"].get(ws, set()) | again["given"].get(ws, set()) for ws in again["given"]},
                   "starts": got["starts"] + again["starts"]}
        self.compare(want, got["wrote"], got["given"])
        self.common(got)
        if programs:
            self.programs(got)
        return True

    def compare(self, want, wrote, given={}):
        """What the gate had written against what plain Cargo wrote, workspace by workspace."""
        theirs = set()
        if self.world.watches_commit:
            # A crate whose build script watches the commit, and what is built from it, rebuilds
            # whenever the gate's copy moves to another commit. That is the app's doing (G14): a
            # commit no step reads still moves what such a script watches. Not counted as the gate's.
            theirs = self.world.users("stamp") | {"it", "show", "build_script_build"}
        for ws in sorted(want):
            ours = wrote.get(ws, set())
            extra = {u for u in ours - want[ws] - given.get(ws, set()) if u[1] not in theirs}
            if extra:
                self.found("extra-compile", "%s: the gate had these written and plain Cargo did not: %s" % (ws, sorted(extra)))
            if want[ws] - ours:
                self.found("stale-kept", "%s: plain Cargo wrote these and the gate did not: %s" % (ws, sorted(want[ws] - ours)))

    def common(self, got):
        in_tests = sorted({s["crate"] for s in got["starts"] if s["lane"] == "test"})
        if in_tests:
            self.found("compile-in-test-lane", "compiled while the tests ran: %s" % in_tests)
        if self.budget and got["most"] > self.budget:
            self.found("over-allowance", "%d compiles at once on a budget of %d: %s" % (got["most"], self.budget, got["peak"]))

    def programs(self, got):
        """Every program the gate holds or hands on prints what the referee's prints."""
        for space in self.spaces:
            ws, name = space["id"], ("app" if space["id"] == "app" else "t_bin")
            if ws not in self.targets:
                continue
            right = self.printed(self.ref_target / ws / "release" / name)
            held = self.printed(pathlib.Path(self.targets[ws], "release", name))
            if held != right:
                self.found("wrong-program", "%s: the gate answered pass and its build folder's %s prints %s; the commit's prints %s" % (ws, name, held, right))
            # Answered from what is stored, or built just now: either way this is what the gate hands on.
            if ws in self.packages and (ws in got["reply"].get("cached", []) or any(j.get("workspace") == ws for j in got["jobs"])):
                folder = self.packages[ws]
                handed = self.printed(folder / name)
                said = (folder / "weight.txt").read_text().strip() if (folder / "weight.txt").is_file() else "(no weight.txt)"
                if handed != right or said != right:
                    self.found("wrong-program", "%s: the package handed on prints %s and says %s; the commit's prints %s" % (ws, handed, said, right))

    def again(self, sha):
        """The same request again: nothing runs, nothing is written."""
        got = self.ask(sha)
        if not got["ok"]:
            self.found("repeat-failed", self.why(got))
        elif got["jobs"] or got["reply"].get("jobs"):
            ran = ["%s %s" % (j.get("workspace"), s.get("name")) for j in got["jobs"] for s in j.get("steps", []) if s.get("status") == "pass"]
            self.found("reran-unchanged", "the same request again ran: %s" % (ran or got["reply"].get("jobs")))
        if got["starts"]:
            self.found("extra-compile", "the same request again compiled: %s" % sorted({s["crate"] for s in got["starts"]}))
        elif any(got["wrote"].values()):
            self.found("wrote-on-repeat", "the same request again wrote: %s" % {ws: sorted(w) for ws, w in got["wrote"].items() if w})
        return got

    # -- the events ----------------------------------------------------------

    def both(self, sha, quiet=False):
        """The referee, then the gate, then the gate again. quiet: nothing a step
        reads has changed, so no step may run at all."""
        want = self.referee(sha)
        got = self.ask(sha)
        if self.judge(sha, want, got, quiet=quiet):
            self.again(sha)
        return got

    def ev_edit(self):
        name = self.rng.choice(sorted(self.world.crates))
        self.what = "edit " + name
        self.world.bump(name)
        self.both(self.commit(self.what))

    def ev_docs(self):
        self.what = "a commit that changes only documents"
        with open(self.repo / "docs" / "notes.md", "a", newline="\n") as f:
            f.write("line %d\n" % self.rng.randint(0, 10 ** 6))
        self.both(self.commit(self.what), quiet=True)

    def ev_empty(self):
        self.what = "an empty commit"
        self.both(self.commit(self.what, empty=True), quiet=True)

    def ev_tag(self):
        self.tags += 1
        self.what = "a tag on the commit already built"
        must(["git", "tag", "lab-%d" % self.tags, self.shas[-1]], self.repo, self.env())
        self.both(self.shas[-1], quiet=True)

    def ev_back(self):
        earlier = [s for s in self.shas if s != self.shas[-1] and s not in self.bad]
        if not earlier:
            return self.ev_edit()
        sha = self.rng.choice(earlier[-3:])
        self.what = "back to an earlier commit, then forward again"
        latest = self.shas[-1]
        self.both(sha)
        self.both(latest)

    def ev_stray(self):
        self.what = "stray files in the build folder"
        for ws, target in list(self.targets.items()):
            for base in (pathlib.Path(target), self.ref_target / ws):
                for rel, text in (("stray.txt", "x"), ("release/stray.bin", "y"), ("cargo-timings/cargo-timing.html", "<html>"),
                                  ("release/deps/leftover.tmp", "z"), ("release/build/note.txt", "n")):
                    (base / rel).parent.mkdir(parents=True, exist_ok=True)
                    (base / rel).write_text(text + str(self.rng.random()))
                for rel in (".rustc_info.json", "CACHEDIR.TAG"):
                    if (base / rel).is_file():
                        os.utime(base / rel)
                # What a tool left earlier is rewritten or taken away, as tools do with their own files.
                for old in sorted((base / "release").glob("scratch-*")):
                    if self.rng.random() < 0.5:
                        old.unlink()
                    else:
                        old.write_text("again" + str(self.rng.random()))
                (base / "release" / ("scratch-%d.txt" % self.rng.randint(0, 10 ** 6))).write_text("s")
        self.both(self.shas[-1], quiet=True)

    def ev_lost(self):
        self.what = "the built program is deleted from the build folder"
        for ws, target in list(self.targets.items()):
            name = ("app" if ws == "app" else "t_bin") + EXE
            for base in (pathlib.Path(target), self.ref_target / ws):
                if (base / "release" / name).is_file():
                    (base / "release" / name).unlink()
        self.both(self.shas[-1])

    def ev_cold(self):
        """One workspace was not asked for in three weeks and gate trim removed it; the other
        was. Its next build starts with nothing compiled: the gate gives it what the other
        build folder holds, where plain Cargo compiles all of it."""
        ws = self.rng.choice(sorted(self.targets))
        name = self.rng.choice(sorted(self.world.crates))
        self.what = "gate trim removes %s after three weeks unused, then edit %s" % (ws, name)
        old = time.time() - 21 * 86400
        for path in list(self.home.glob("builds/*/ws/" + ws)) + list(self.home.glob("builds/*/target/%s/.gate-last-built.json" % ws)):
            os.utime(path, (old, old))
        if self.resident:
            self.services(False)
        done = run([self.gate, "trim"], env=self.genv())
        if self.resident:
            self.services(True)
        if done.returncode != 0 or pathlib.Path(self.targets[ws]).exists():
            self.found("gate-failed", "gate trim left %s: %s" % (ws, (done.stdout + done.stderr)[-300:]))
        shutil.rmtree(self.ref_target / ws, ignore_errors=True)
        self.world.bump(name)
        self.both(self.commit("edit " + name))

    def ev_damaged(self):
        self.what = "a stored package is damaged, same size"
        hit = False
        for sums in (self.home / "artifacts").glob("*.sums.json"):
            program = pathlib.Path(str(sums)[:-len(".sums.json")], "package", "app" + EXE)
            if program.is_file():
                size = program.stat().st_size
                stamp = program.stat().st_mtime_ns
                program.write_bytes(b"\0" * size)
                os.utime(program, ns=(stamp, stamp))
                hit = True
        if not hit:
            return self.ev_docs()
        want = self.referee(self.shas[-1])
        self.judge(self.shas[-1], want, self.ask(self.shas[-1]))

    def ev_cargo_damage(self):
        """Files go missing from Cargo's own working folder. Cargo owns that folder: the gate
        may go on answering from what it has stored, and when Cargo next runs there the gate
        stops the unexpected rebuild once, says why, and lets the next request through."""
        self.what = "files go missing from Cargo's working folder, then an edit"
        name = self.rng.choice(self.world.layers[0] + self.world.layers[1])
        for ws, target in list(self.targets.items()):
            for base in (pathlib.Path(target), self.ref_target / ws):
                for f in list((base / "release" / "deps").glob("lib%s-*" % name)) + list((base / "release" / "deps").glob("%s-*" % name)):
                    f.unlink()
        sha = self.shas[-1]
        self.referee(sha)
        got = self.ask(sha)
        if not got["ok"]:
            self.found("gate-failed", "the same commit, nothing a step reads changed: " + self.why(got))
        self.programs(got)
        self.world.bump("app")
        sha = self.commit("edit app")
        self.referee(sha)
        got = self.ask(sha)
        if not got["ok"]:
            if "unexpected-rebuild" not in self.why(got):
                self.found("gate-failed", self.why(got))
            got = self.ask(sha)
            if not got["ok"]:
                return self.found("gate-failed-twice", "after the stop for the damaged folder: " + self.why(got))
        self.common(got)
        self.programs(got)
        self.again(sha)

    def ev_trim(self):
        """Everything the gate holds was last written three weeks ago, but it is asked for
        today. gate trim removes what is old: not what is in use."""
        self.what = "three weeks pass with the same commit asked for, then gate trim"
        old = time.time() - 21 * 86400
        for pattern in ("cache/*/*", "artifacts/*", "jobs/*", "logs/*", "builds/*/ws/*", "builds/*/target/*/.gate-last-built.json"):
            for path in self.home.glob(pattern):
                os.utime(path, (old, old))
        sha = self.shas[-1]
        want = self.referee(sha)
        self.judge(sha, want, self.ask(sha), quiet=True)
        if self.resident:
            self.services(False)
        done = run([self.gate, "trim"], env=self.genv())
        if self.resident:
            self.services(True)
        if done.returncode != 0:
            self.found("gate-failed", "gate trim: " + (done.stdout + done.stderr)[-300:])
        self.both(sha, quiet=True)
        name = self.rng.choice(sorted(self.world.crates))
        self.world.bump(name)
        self.both(self.commit("edit " + name))

    def ev_flavour(self):
        self.flavour += "b"
        self.what = "a declared variable changes (LAB_FLAVOUR=%s)" % self.flavour
        self.both(self.shas[-1])

    def ev_noise(self):
        name = self.rng.choice(sorted(self.world.crates))
        self.what = "edit %s while the caller's shell holds variables no step declares" % name
        self.noise = {"CARGO_PROFILE_RELEASE_OPT_LEVEL": "1", "LAB_NOISE": str(self.rng.random()), "CARGO_INCREMENTAL": "1"}
        self.world.bump(name)
        self.both(self.commit("edit " + name))
        self.noise = None
        self.what = "the same commit after those variables are gone"
        self.both(self.shas[-1])

    def ev_class_a(self):
        self.what = "a commit that fails Class A"
        name = self.rng.choice([n for n, c in self.world.crates.items() if c["kind"] == "lib"])
        path = self.repo / self.world.folder(name) / "src" / "lib.rs"
        good = path.read_bytes()
        path.write_bytes(good + b"pub   fn   odd( )   {}\n")
        self.world.bump(name)  # a real change too, so there is something to compile if the gate let it through
        sha = self.commit(self.what)
        self.bad.add(sha)
        got = self.ask(sha)
        if got["ok"]:
            self.found("class-a-let-through", "a commit that fails the format check was answered pass")
        if got["starts"]:
            self.found("compile-before-class-a", "Class A failed and the compiler was started for: %s" % sorted({s["crate"] for s in got["starts"]}))
        if got["jobs"]:
            self.found("compile-before-class-a", "Class A failed and jobs ran: %s" % [j.get("workspace") for j in got["jobs"]])
        self.what = "the commit that repairs it"
        path.write_bytes(path.read_bytes().replace(b"pub   fn   odd( )   {}\n", b""))
        self.both(self.commit(self.what))

    def ev_swap(self):
        source = HERE.parent / "src"
        if not shutil.which("go") or not (source / "main.go").is_file():
            return self.ev_docs()
        self.swaps += 1
        self.what = "the gate is replaced by a new build of itself"
        new = self.dir / ("gate-%d%s" % (self.swaps, EXE))
        must(["go", "build", "-ldflags", "-X main.version=0.5.0-lab%d" % self.swaps, "-o", str(new), "."], source)
        if self.resident:
            self.services(False)
        self.gate = str(new)
        must([self.gate, "standin", "install"], env=self.env(GATE_HOME=str(self.home)))
        if self.resident:
            self.services(True)
        self.both(self.shas[-1], quiet=True)

    def ev_feature(self):
        self.what = "a default feature is switched"
        path = self.repo / "app" / "crates" / "app" / "Cargo.toml"
        text = path.read_text()
        path.write_text(text.replace("default = []", 'default = ["loud"]') if "default = []" in text else text.replace('default = ["loud"]', "default = []"), newline="\n")
        self.both(self.commit(self.what))

    def busy_edit(self):
        """An edit near the bottom of the graph, so there is plenty to compile."""
        name = self.rng.choice(["mac", "codegen"] + self.world.layers[0])
        self.world.bump(name)
        return name, self.commit("edit " + name)

    def ev_queue(self):
        """A second commit while the first is building, and a third request that only checks."""
        if not self.resident:
            return self.ev_edit()
        name1, first = self.busy_edit()
        name2, second = self.busy_edit()
        self.what = "edit %s, then edit %s asked while the first is building, then a check of a third commit" % (name1, name2)
        with open(self.repo / "docs" / "notes.md", "a", newline="\n") as f:
            f.write("third\n")
        third = self.commit("documents")
        want = self.referee(first)
        for ws, more in self.referee(second).items():
            want[ws] = want[ws] | more
        since, started = self.mark(), time.time()
        before = {ws: self.snap(target) for ws, target in self.targets.items()}
        done1, reply1 = self.submit(first)
        done2, reply2 = self.submit(second)
        done3, reply3 = self.submit(third, to="check")
        for label, reply in (("the second commit", reply2), ("the check of a third commit", reply3)):
            if reply.get("status") not in ("pass", "queued"):
                self.found("refused-not-queued", "%s was answered %r: %s" % (label, reply.get("status"), json.dumps(reply.get("busy") or reply.get("error") or "")[:300]))
        jobs = [self.result(j["job"]) for reply in (reply1, reply2) for j in reply.get("jobs", [])]
        got = self.seen(done1, {"status": reply1.get("status"), "cached": []}, jobs, before, since, started)
        self.shas.remove(third)
        self.shas.append(third)  # the latest commit stays the last in the list
        if self.judge(second, want, got, programs=False):
            self.both(third)

    def ev_late(self):
        """A wide build of one workspace is under way and holds every compile place when a job
        of the other workspace arrives. The late job must start before the wide one ends: the
        broker keeps for it the next place that comes back."""
        bottom = [c for c in ["mac", "codegen"] + self.world.layers[0] if "t_lib" not in self.world.users(c)]
        if not (self.resident and self.world.two and bottom and self.budget >= 2):
            return self.ev_edit()
        wide = self.rng.choice(bottom)
        self.world.bump(wide)
        first = self.commit("edit " + wide)
        self.world.bump("t_lib")
        second = self.commit("edit t_lib")
        self.what = "edit %s (app) builds wide, and edit t_lib (tools) arrives while it holds every place" % wide
        want = self.referee(first)
        for ws, more in self.referee(second).items():
            want[ws] = want[ws] | more
        since, started = self.mark(), time.time()
        before = {ws: self.snap(target) for ws, target in self.targets.items()}
        done1, reply1 = self.submit(first, workspace="app")
        deadline = time.time() + 120
        while time.time() < deadline and self.compiles(since)[1] < self.budget:
            time.sleep(0.02)
        asked = time.time()
        done2, reply2 = self.submit(second, workspace="tools")
        jobs = [self.result(j["job"]) for reply in (reply1, reply2) for j in reply.get("jobs", [])]
        wide_job = [j for j in jobs if j.get("workspace") == "app"]
        late_job = [j for j in jobs if j.get("workspace") == "tools"]
        if wide_job and late_job and late_job[0].get("started", 0) >= wide_job[0].get("ended", 0) and wide_job[0].get("ended", 0) - asked > 1:
            self.found("late-waited", "tools was asked %.1f s before app's wide build ended, and started only after it" % (wide_job[0]["ended"] - asked))
        got = self.seen(done1, {"status": reply1.get("status"), "cached": []}, jobs, before, since, started)
        if self.judge(second, want, got, programs=False):
            self.both(second)

    def stopped(self, how):
        """Stop a job in the middle of its compiles, then ask for the same commit again."""
        name, sha = self.busy_edit()
        self.what = "edit %s, %s in the middle of the build, then asked again" % (name, how)
        want = self.referee(sha)
        since, started = self.mark(), time.time()
        before = {ws: self.snap(target) for ws, target in self.targets.items()}
        done, reply = self.submit(sha)
        ids = [j["job"] for j in reply.get("jobs", [])]
        deadline = time.time() + 120
        while time.time() < deadline and not self.compiles(since)[0]:
            time.sleep(0.02)
        for job in ids:
            if how == "cancelled":
                run([self.gate, "cancel", job], env=self.genv())
            else:
                state = self.home / "state" / "running" / (job + ".json")
                try:
                    pid = json.loads(state.read_text()).get("runner_pid")
                    if pid and os.name != "nt":
                        os.kill(int(pid), 9)
                    elif pid:
                        run(["taskkill", "/F", "/PID", str(pid)])
                except (OSError, ValueError):
                    pass
        ended = [self.result(j, 120) for j in ids]
        time.sleep(1.5)
        left = self.alive(since)
        if left:
            self.found("process-left", "after the job was %s these compiles were still running: %s" % (how, left))
        # A job that ended before the stop reached it has passed: what it handed on counts.
        first = self.seen(done, {"status": "queued", "cached": []}, [e for e in ended if e.get("steps")], before, since, started)
        again = self.ask(sha)
        merged = {**again, "wrote": {ws: first["wrote"].get(ws, set()) | again["wrote"].get(ws, set()) for ws in again["wrote"]},
                  "starts": first["starts"] + again["starts"], "most": max(first["most"], again["most"]),
                  "peak": first["peak"] if first["most"] >= again["most"] else again["peak"]}
        if not again["ok"]:
            self.found("gate-failed", "asked again after the job was %s (%s): %s" % (how, [e.get("status") for e in ended], self.why(again)))
            again2 = self.ask(sha)
            if not again2["ok"]:
                self.found("gate-failed-twice", self.why(again2))
                return
            merged = {**again2, "wrote": {ws: merged["wrote"].get(ws, set()) | again2["wrote"].get(ws, set()) for ws in again2["wrote"]},
                      "starts": merged["starts"] + again2["starts"]}
        self.compare(want, merged["wrote"])
        self.common(merged)
        self.programs(merged)
        self.again(sha)

    def ev_cancel(self):
        return self.stopped("cancelled") if self.resident else self.ev_edit()

    def ev_kill(self):
        return self.stopped("its runner killed") if self.resident else self.ev_edit()

    EVENTS = (("edit", 6), ("docs", 2), ("empty", 1), ("tag", 1), ("back", 2), ("stray", 2), ("lost", 1), ("damaged", 1),
              ("flavour", 1), ("noise", 1), ("class_a", 1), ("swap", 1), ("feature", 1), ("queue", 2), ("cancel", 2), ("kill", 1), ("cargo_damage", 1), ("trim", 1), ("cold", 2), ("late", 2))

    def go(self):
        try:
            return self.events()
        finally:
            if self.procs:
                self.services(False)

    def events(self):
        self.setup()
        print("seed %d: %d crates, %s, %s, %s" % (self.seed, len(self.world.crates), "two workspaces" if self.world.two else "one workspace",
                                                  "a build script watches the commit" if self.world.watches_commit else "no crate watches the commit",
                                                  "resident services" if self.resident else "one process per request"), flush=True)
        self.step, self.what = 0, "the first build"
        self.both(self.shas[-1])
        if self.budget >= 2 and self.peak < 2:
            self.found("needless-serial", "a first build of %d crates never had two compiles at once on a budget of %d" % (len(self.world.crates), self.budget))
        names = [n for n, weight in self.EVENTS for _ in range(weight) if self.only in (None, n)]
        for self.step in range(1, self.count + 1):
            before = len(self.findings)
            started = (self.gate_s, self.ref_s)
            getattr(self, "ev_" + self.rng.choice(names))()
            print("  %2d %-70s gate %5.1f s  plain %5.1f s%s" % (self.step, self.what[:70], self.gate_s - started[0], self.ref_s - started[1],
                                                               "" if len(self.findings) == before else "   <-- %d finding(s)" % (len(self.findings) - before)), flush=True)
            if any(f["kind"] == "gate-failed-twice" for f in self.findings[before:]):
                print("  the gate failed twice on one request: this seed stops here")
                break
        return self.findings


def main():
    parser = argparse.ArgumentParser(description="The gate against plain Cargo on random repositories.")
    parser.add_argument("--gate", required=True)
    parser.add_argument("--seed", type=int)
    parser.add_argument("--seeds", default="1-3")
    parser.add_argument("--events", type=int, default=10)
    parser.add_argument("--event", help="only this event, every step: " + ", ".join(n for n, _ in Lab.EVENTS))
    parser.add_argument("--work")
    parser.add_argument("--keep", action="store_true")
    parser.add_argument("--report")
    args = parser.parse_args()
    first, _, last = args.seeds.partition("-")
    seeds = [args.seed] if args.seed is not None else list(range(int(first), int(last or first) + 1))
    work = args.work or tempfile.mkdtemp(prefix="gate-lab-")
    findings, table, broke = [], [], []
    for seed in seeds:
        lab = Lab(seed, args.gate, work, args.events, args.event)
        try:
            findings += lab.go()
        except LabBroke as e:
            broke.append("seed %d at step %d (%s): %s" % (seed, lab.step, lab.what, e))
            print("  THE LAB BROKE: %s" % broke[-1], flush=True)
        table.append({"seed": seed, "findings": len(lab.findings), "most_at_once": lab.peak, "budget": lab.budget,
                      "gate_seconds": round(lab.gate_s, 1), "plain_seconds": round(lab.ref_s, 1)})
        if not args.keep and not lab.findings:
            shutil.rmtree(lab.dir, ignore_errors=True)
    kinds = {}
    for f in findings:
        kinds[f["kind"]] = kinds.get(f["kind"], 0) + 1
    print("\nseeds %d, findings %d%s" % (len(seeds), len(findings), "".join("\n  %-24s %d" % kv for kv in sorted(kinds.items()))))
    for row in table:
        print("  seed %(seed)-5d findings %(findings)-3d most compiles at once %(most_at_once)d of %(budget)d   gate %(gate_seconds).0f s   plain Cargo %(plain_seconds).0f s" % row)
    for f in findings:
        print("seed %(seed)d step %(step)d [%(event)s] %(kind)s: %(detail)s" % f)
    if args.report:
        pathlib.Path(args.report).write_text(json.dumps({"seeds": table, "findings": findings, "broke": broke}, indent=1))
    if broke:
        return 2
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main())
