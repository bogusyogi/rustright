"""Acceptance tests for the gate and broker. They drive the real program.

This is simple-gate 0.4.0's test suite, pointed at the Go program instead of
the Python package. Every test starts the real gate and broker services and
uses the real `gate` command; nothing here imports the gate's code. Steps
are small scripts that write a ledger line each time they run, so a test
can count exactly what ran and when. The tests that use real cargo are
skipped where cargo is not installed.

Which program is tested:
  GATE_BIN       the gate program (default: built from ../src with `go build`)
  GATE_BIN_ALT   the same source built as version 9.9.9 (default: built too)

Run:  python3 acceptance/test_gate.py -v
"""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

import hashlib

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
EXE = ".exe" if os.name == "nt" else ""


def _build(name, *flags):
    out = os.path.join(tempfile.mkdtemp(prefix="gate-bin-"), name + EXE)
    env = dict(os.environ, GOFLAGS="-buildvcs=false")
    subprocess.run(["go", "build"] + list(flags) + ["-o", out, "."],
                   cwd=os.path.join(ROOT, "src"), check=True, env=env)
    return out


GATE = os.environ.get("GATE_BIN") or _build("gate")
GATE_ALT = os.environ.get("GATE_BIN_ALT") or _build(
    "gate-alt", "-ldflags", "-X main.version=9.9.9")


class util:
    """What the tests need to look into the gate's home. Written here, not
    imported from the gate, so the tests check the files the gate leaves."""

    @staticmethod
    def home():
        return os.path.abspath(os.environ["GATE_HOME"])

    @staticmethod
    def p(*parts):
        return os.path.join(util.home(), *parts)

    @staticmethod
    def ensure_home():
        for name in ("requests", "queue", "jobs", "cache", "builds", "verdicts",
                     "artifacts", "logs", "state", "leases", "bin"):
            os.makedirs(util.p(name), exist_ok=True)

    @staticmethod
    def read_json(path, default=None):
        try:
            with open(path, encoding="utf-8") as fh:
                return json.load(fh)
        except (OSError, ValueError):
            return default

    @staticmethod
    def write_json(path, obj):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        tmp = "%s.tmp.%d" % (path, os.getpid())
        with open(tmp, "w", encoding="utf-8") as fh:
            json.dump(obj, fh, indent=1, sort_keys=True)
        os.replace(tmp, path)

    @staticmethod
    def remove(path):
        try:
            os.remove(path)
            return True
        except OSError:
            return False

    @staticmethod
    def lock_held(path):
        """True when some live process holds that OS lock."""
        try:
            fh = open(path, "a+")
        except PermissionError:
            return True
        except OSError:
            return False
        try:
            if os.name == "nt":
                return False
            import fcntl
            try:
                fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError:
                return True
            return False
        finally:
            fh.close()

    @staticmethod
    def jobs_for():
        return max(1, int((os.cpu_count() or 1) * 0.8))

    @staticmethod
    def lines(*parts):
        try:
            with open(util.p(*parts), encoding="utf-8", errors="replace") as fh:
                return fh.read().splitlines()
        except OSError:
            return []


class commit:
    """Git questions, asked independently of the gate."""

    @staticmethod
    def head(repo):
        return sh(repo, "git", "rev-parse", "HEAD").strip()

    @staticmethod
    def dirty(repo):
        return [l for l in sh(repo, "git", "status", "--porcelain").splitlines()
                if l.strip()]

    @staticmethod
    def repo_key(repo):
        """Legion's rule (contract C05), worked out here on its own."""
        common = sh(repo, "git", "rev-parse", "--git-common-dir").strip()
        if not os.path.isabs(common):
            common = os.path.join(repo, common)
        path = os.path.realpath(common).replace("\\", "/").rstrip("/")
        if len(path) > 1 and path[1] == ":":
            path = path[0].lower() + path[1:]
        return hashlib.sha256(path.encode("utf-8")).hexdigest()[:16]

PY = '"%s"' % sys.executable


def declared(cfg):
    """A step list with the tests' ledger named under "env". A step is given
    only the machine's own variables and the ones its step list declares, and
    the tests' steps write to the ledger."""
    if isinstance(cfg, dict) and "GATE_TEST_LEDGER" not in cfg.get("env", []):
        cfg = dict(cfg, env=list(cfg.get("env", [])) + ["GATE_TEST_LEDGER"])
    return cfg


class TestEnv(dict):
    """The tests' environment. How long a toy step sleeps is not a variable a
    step list declares (its value would be part of every key): setting it here
    writes it to a file beside the ledger, which the toy step reads."""

    def __setitem__(self, name, value):
        if name == "GATE_TEST_SLEEP":
            with open(self["GATE_TEST_LEDGER"] + ".sleep", "w") as fh:
                fh.write(value)
        super().__setitem__(name, value)

# The ledger is the independent concurrent-execution witness. Windows append
# streams do not guarantee atomic records across processes.
LEDGER_PY = """import json, os, sys, time
def append_event(event):
    ledger = os.environ["GATE_TEST_LEDGER"]
    with open(ledger + ".lock", "a+b") as lock:
        if os.name == "nt":
            import msvcrt
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_LOCK, 1)
        else:
            import fcntl
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
        with open(ledger, "a") as fh:
            fh.write(json.dumps(event) + "\\n")
"""
CHECK_PY = LEDGER_PY + """name, files = sys.argv[1], sys.argv[2:]
append_event({"kind": "check", "name": name, "at": time.time()})
bad = [f for f in files if "BAD" in open(f).read()]
if bad:
    print("BAD found in", ", ".join(bad))
    sys.exit(1)
"""

STEP_PY = LEDGER_PY + """label, src = sys.argv[1], sys.argv[2]
start = time.time()
text = open(src).read()
asked = os.environ["GATE_TEST_LEDGER"] + ".sleep"
time.sleep(float(open(asked).read() if os.path.exists(asked) else "0.4"))
target = os.environ["CARGO_TARGET_DIR"]
os.makedirs(target, exist_ok=True)
open(os.path.join(target, label + ".out"), "w").write(text)
append_event({"kind": "step", "label": label, "start": start,
                         "end": time.time(),
                         "jobs": os.environ.get("CARGO_BUILD_JOBS"),
                         "tokens": os.environ.get("CARGO_MAKEFLAGS"),
                         "target": target})
if label.endswith("-b") and "FAILB" in text:
    print("clippy says no")
    sys.exit(1)
"""


def sh(cwd, *args, env=None):
    proc = subprocess.run(list(args), cwd=cwd, capture_output=True, text=True,
                          env=env)
    if proc.returncode != 0:
        raise AssertionError("%s failed: %s%s" % (args, proc.stdout, proc.stderr))
    return proc.stdout


def toy_config():
    def ws(name):
        return {"id": name, "dir": name, "reads": [name, "shared", "tools"],
                "b": ["%s ../tools/step.py %s-b src.txt" % (PY, name)],
                "build": ["%s ../tools/step.py %s-build src.txt" % (PY, name)],
                "package": [{"cmd": "%s ../tools/step.py %s-pack src.txt"
                             % (PY, name), "outputs": ["%s-pack.out" % name]}]}
    return {"checks": [
        {"id": "ws1-clean", "cmd": "%s tools/check.py ws1-clean ws1/src.txt" % PY,
         "reads": ["ws1", "tools"]},
        {"id": "ws2-clean", "cmd": "%s tools/check.py ws2-clean ws2/src.txt" % PY,
         "reads": ["ws2", "tools"]},
        {"id": "docs", "cmd": "%s tools/check.py docs docs/readme.txt" % PY,
         "reads": ["docs", "tools"]}],
        "workspaces": [ws("ws1"), ws("ws2")]}


class Base(unittest.TestCase):
    """A temp home, a toy repository, and helpers. Services start on demand."""

    def setUp(self):
        self.tmp = os.path.realpath(tempfile.mkdtemp(prefix="gate-test-"))
        self.home = os.path.join(self.tmp, "home")
        self.ledger = os.path.join(self.tmp, "ledger.jsonl")
        open(self.ledger, "w").close()
        self.env = TestEnv(os.environ, GATE_HOME=self.home,
                           GATE_TEST_LEDGER=self.ledger, CARGO_NET_OFFLINE="true")
        self.procs = {}
        self.binary = GATE
        os.environ["GATE_HOME"] = self.home
        util.ensure_home()
        self.repo = os.path.join(self.tmp, "repo")
        os.makedirs(self.repo)
        sh(self.repo, "git", "init", "-q")
        sh(self.repo, "git", "config", "user.email", "t@example.com")
        sh(self.repo, "git", "config", "user.name", "test")
        sh(self.repo, "git", "config", "core.autocrlf", "false")

    def tearDown(self):
        self.stop_services()
        shutil.rmtree(self.tmp, ignore_errors=True)

    # -- repository -------------------------------------------------------
    @staticmethod
    def read(*parts):
        with open(os.path.join(*parts)) as fh:
            return fh.read()

    def write(self, rel, text):
        if rel == "gate.json":
            try:
                text = json.dumps(declared(json.loads(text)), indent=1)
            except ValueError:
                pass  # a list broken on purpose is written as it is
        path = os.path.join(self.repo, rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", newline="\n") as fh:
            fh.write(text)

    def write_floor(self, script, *args):
        """Pins `script` as this machine's standard check, run with `args`."""
        if not os.path.exists(script):
            with open(script, "w") as fh:
                fh.write(FLOOR_PY)
        def sha(path):
            with open(path, "rb") as fh:
                return hashlib.sha256(fh.read()).hexdigest()
        util.write_json(util.p("floor.json"), {"cmd": [sys.executable, script] + list(args),
                                               "sha256": [sha(sys.executable), sha(script)]})

    def commit_all(self, message="change"):
        sh(self.repo, "git", "add", "-A")
        sh(self.repo, "git", "commit", "-q", "-m", message)
        return sh(self.repo, "git", "rev-parse", "HEAD").strip()

    def make_toy(self, cfg=None):
        self.write("tools/check.py", CHECK_PY)
        self.write("tools/step.py", STEP_PY)
        self.write("ws1/src.txt", "one\n")
        self.write("ws2/src.txt", "two\n")
        self.write("shared/lib.txt", "shared\n")
        self.write("docs/readme.txt", "docs\n")
        self.write("gate.json", json.dumps(cfg or toy_config(), indent=1))
        return self.commit_all("first")

    # -- services ---------------------------------------------------------
    def start_services(self, gate=True, broker=True):
        for name, wanted in (("serve", gate), ("broker", broker)):
            if wanted:
                self.procs[name] = subprocess.Popen(
                    [self.binary, name], env=self.env, cwd=self.tmp,
                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        deadline = time.time() + 10
        names = [n for n, w in (("gate", gate), ("broker", broker)) if w]
        while time.time() < deadline:
            if all(os.path.exists(util.p("state", n + ".alive")) for n in names):
                return
            time.sleep(0.05)
        self.fail("services did not start")

    def stop_services(self):
        for proc in self.procs.values():
            proc.terminate()
        for proc in self.procs.values():
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
        self.procs = {}
        deadline = time.time() + 20
        def a_runner_is_alive():
            folder = util.p("state", "running")
            names = os.listdir(folder) if os.path.isdir(folder) else []
            return any(util.lock_held(util.p("jobs", n[:-5], "run.lock")) for n in names)
        while a_runner_is_alive() and time.time() < deadline:
            time.sleep(0.1)
        for name in ("gate", "broker"):
            util.remove(util.p("state", name + ".alive"))

    def running(self, job=None):
        """The state of one running job: the one named, or the only one."""
        folder = util.p("state", "running")
        names = sorted(os.listdir(folder)) if os.path.isdir(folder) else []
        if job:
            names = [n for n in names if n == job + ".json"]
        return (util.read_json(os.path.join(folder, names[0])) or {}) if names else {}

    def wait_for(self, what, seconds=20):
        deadline = time.time() + seconds
        while time.time() < deadline:
            value = what()
            if value:
                return value
            time.sleep(0.05)
        self.fail("timed out waiting")

    # -- the command ------------------------------------------------------
    def gate(self, *args):
        proc = subprocess.run([self.binary] + list(args),
                              env=self.env, cwd=self.repo, capture_output=True,
                              text=True)
        return proc.returncode, proc.stdout + proc.stderr

    def run_json(self, to="check", *extra):
        code, out = self.gate("run", self.repo, "--to", to, "--json", *extra)
        try:
            return code, json.loads(out)
        except ValueError:
            self.fail("not JSON (exit %s): %s" % (code, out))

    def wait(self, reply):
        ids = [job["job"] for job in reply["jobs"]]
        code, out = self.gate("wait", *ids, "--timeout", "120")
        results = [util.read_json(util.p("jobs", j, "result.json")) for j in ids]
        if any(r is None for r in results):
            self.fail("missing terminal result: %s; jobs=%s; wait exit=%s" % (out, ids, code))
        return code, results

    def steps_digest(self, ws="ws1"):
        """The step list's id, as a real request carries it to the broker: taken
        from the job a passing request queued, not from the gate's reporting (D20)."""
        code, reply = self.run_json("b", "--workspace", ws)
        self.wait(reply)
        return util.read_json(util.p("jobs", reply["jobs"][0]["job"], "job.json"))["steps_digest"]

    def artifact(self, ws, label):
        return self.read(util.p("builds", commit.repo_key(self.repo), "target",
                                ws, label + ".out"))

    def ledger_lines(self, kind=None):
        with open(self.ledger) as fh:
            lines = [json.loads(line) for line in fh if line.strip()]
        return [l for l in lines if kind is None or l["kind"] == kind]

    def labels(self):
        return [l["label"] for l in self.ledger_lines("step")]

    def checks_run(self):
        return sorted(l["name"] for l in self.ledger_lines("check"))

    def full_pass(self, to="build"):
        code, reply = self.run_json(to)
        self.assertEqual(reply["status"], "queued", reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        return reply


SETUP_PY = """import json, os, sys, time
name = sys.argv[1]
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "setup", "name": name, "at": time.time()}) + "\\n")
open(name + "-installed.txt", "w").write(open(sys.argv[2]).read())
"""

NEEDS_PY = """import sys
open(sys.argv[1]).read()
"""


STRAY_PY = """import os, subprocess, sys
child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(120)"])
open(os.environ["GATE_TEST_LEDGER"] + ".stray", "w").write(str(child.pid))
"""


def pid_alive(pid):
    """False when the process is gone or is only an unreaped zombie."""
    if os.name == "nt":
        import ctypes
        kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        kernel.OpenProcess.restype = ctypes.c_void_p
        kernel.OpenProcess.argtypes = [ctypes.c_uint32, ctypes.c_int, ctypes.c_uint32]
        kernel.GetExitCodeProcess.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_uint32)]
        kernel.CloseHandle.argtypes = [ctypes.c_void_p]
        handle = kernel.OpenProcess(0x1000, False, pid)
        if not handle:
            if ctypes.get_last_error() == 87:
                return False
            raise ctypes.WinError(ctypes.get_last_error())
        try:
            code = ctypes.c_uint32()
            if not kernel.GetExitCodeProcess(handle, ctypes.byref(code)):
                raise ctypes.WinError(ctypes.get_last_error())
            return code.value == 259
        finally:
            kernel.CloseHandle(handle)
    if not os.path.isdir("/proc"):
        result = subprocess.run(["ps", "-p", str(pid), "-o", "stat="], capture_output=True, text=True)
        return result.returncode == 0 and bool(result.stdout.strip()) and not result.stdout.strip().startswith("Z")
    try:
        with open("/proc/%d/stat" % pid) as fh:
            return fh.read().rsplit(")", 1)[1].split()[0] != "Z"
    except OSError:
        return False


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class RealCargo(Base):
    """A two-crate workspace built by real cargo through the gate."""

    def make_workspace(self):
        self.write("Cargo.toml", '[workspace]\nmembers = ["core", "app"]\n'
                   'resolver = "2"\n')
        self.write("core/Cargo.toml", '[package]\nname = "core_lib"\n'
                   'version = "0.1.0"\nedition = "2021"\n')
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
        self.write("app/Cargo.toml", '[package]\nname = "app"\nversion = "0.1.0"\n'
                   'edition = "2021"\n\n[dependencies]\n'
                   'core_lib = { path = "../core" }\n')
        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two());\n}\n')
        self.write(".gitignore", "target/\n")
        sh(self.repo, "cargo", "generate-lockfile", "--offline", env=self.env)
        checks = [{"id": "manifest", "reads": ["Cargo.toml"],
                   "cmd": '%s -c "open(\'Cargo.toml\').read()"' % PY}]
        if subprocess.run(["cargo", "fmt", "--version"],
                          capture_output=True).returncode == 0:
            checks.append({"id": "fmt", "cmd": "cargo fmt --all -- --check",
                           "reads": ["core", "app", "Cargo.toml"]})
        self.write("gate.json", json.dumps({"checks": checks, "workspaces": [
            {"id": "main", "dir": ".",
             "reads": ["core", "app", "Cargo.toml", "Cargo.lock"],
             "b": ["cargo check --workspace --locked --release"],
             "build": ["cargo build --workspace --locked --release"]}]}, indent=1))
        return self.commit_all("workspace")

    def build_log(self, result):
        step = [s for s in result["steps"] if s["name"] == "build:1"][0]
        return self.read(step["log"])


@unittest.skipUnless(shutil.which("cargo") and (os.cpu_count() or 1) >= 2,
                     "needs cargo and two cores")
class SharedTokenPool(Base):
    """Adrian, 5 December: jobs of different workspaces run together, "token
    based". Real cargo, two workspaces, one pool."""

    WRAP = """#!/bin/sh
case "$*" in *"--crate-name k"*)
  echo "start $(date +%s.%N)" >> "$WRAPLOG"; sleep 1; "$@"; rc=$?
  echo "end $(date +%s.%N)" >> "$WRAPLOG"; exit $rc;;
esac
exec "$@"
"""
    # The same wrapper for Windows, where cargo starts a program and not a
    # script. Each record is one write, so two compilers never mix a line.
    WRAP_RS = """use std::io::Write;
fn stamp(kind: &str) {
    let at = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap();
    let line = format!("{} {}.{:09}\\n", kind, at.as_secs(), at.subsec_nanos());
    let log = std::env::var("WRAPLOG").unwrap();
    let mut file = std::fs::OpenOptions::new().create(true).append(true).open(log).unwrap();
    file.write_all(line.as_bytes()).unwrap();
}
fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let timed = args.windows(2).any(|pair| pair[0] == "--crate-name" && pair[1].starts_with('k'));
    if timed {
        stamp("start");
        std::thread::sleep(std::time::Duration::from_secs(1));
    }
    let status = std::process::Command::new(&args[0]).args(&args[1..]).status().unwrap();
    if timed {
        stamp("end");
    }
    std::process::exit(status.code().unwrap_or(1));
}
"""

    def make_wrapper(self):
        if os.name != "nt":
            wrapper = os.path.join(self.tmp, "wrap.sh")
            with open(wrapper, "w") as fh:
                fh.write(self.WRAP)
            os.chmod(wrapper, 0o755)
            return wrapper
        source = os.path.join(self.tmp, "wrap.rs")
        with open(source, "w") as fh:
            fh.write(self.WRAP_RS)
        wrapper = os.path.join(self.tmp, "wrap.exe")
        sh(self.tmp, "rustc", "--edition", "2021", "-O", "-o", wrapper, source)
        return wrapper

    def test_two_real_builds_share_one_pool_of_compile_tokens(self):
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        for ws in ("wa", "wb"):
            names = ["k%s%d" % (ws, n) for n in range(6)]
            self.write(ws + "/Cargo.toml", '[workspace]\nmembers = [%s]\nresolver = "2"\n'
                       % ", ".join('"%s"' % n for n in names))
            # One crate first and the other five on it. While a build has one
            # crate ready it uses its own place only, so the second job has a
            # place whenever it arrives in that second. (Cargo keeps a token
            # for as long as it has a crate ready for it: a job that arrives
            # while a wide build holds every place starts when it narrows.)
            for name in names:
                needs = "" if name == names[0] else '\n[dependencies]\n%s = { path = "../%s" }\n' % (names[0], names[0])
                self.write("%s/%s/Cargo.toml" % (ws, name),
                           '[package]\nname = "%s"\nversion = "0.1.0"\nedition = "2021"\n%s' % (name, needs))
                self.write("%s/%s/src/lib.rs" % (ws, name), "pub fn f() -> u32 {\n    1\n}\n")
        wrapper = self.make_wrapper()
        log = os.path.join(self.tmp, "wrap.log")
        self.write("gate.json", json.dumps({
            "env": ["RUSTC_WRAPPER", "WRAPLOG"],
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": ws, "dir": ws, "reads": [ws],
                            "b": ["cargo check --workspace --offline --release"]} for ws in ("wa", "wb")]}))
        self.commit_all("two workspaces of six crates each")
        # a budget of two and two jobs: one compiler of its own for each, and no token to spare
        self.env.update(RUSTC_WRAPPER=wrapper, WRAPLOG=log,
                        GATE_CORE_SHARE=str(2.01 / os.cpu_count()))
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(len(reply["jobs"]), 2)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual([r["budget"]["jobs"] for r in results], [2, 2])
        events = []
        with open(log) as fh:
            for line in fh:
                kind, at = line.split()
                events.append((float(at), 1 if kind == "start" else -1))
        now = peak = 0
        for at, change in sorted(events):
            now += change
            peak = max(peak, now)
        self.assertEqual(len(events), 24)                 # twelve crates, each compiled once
        # Without the pools each job would run two compilers: four at once.
        # With them: one each while both jobs run, two for the one that is
        # left when the other has ended. Never more than the budget (D41).
        self.assertEqual(peak, 2)
        # They build side by side for most of the time either of them takes.
        spans = [(r["started"], r["ended"]) for r in results]
        both = min(end for _, end in spans) - max(start for start, _ in spans)
        self.assertGreater(both, 0.5 * min(end - start for start, end in spans),
                           "the two jobs did not build side by side: %s" % spans)


class Consolidation(Base):
    """What was ported in on 5 December from GPT's RustRight 0.8.0 and
    Gemini's gate: a git folder for the copies, `gate ci`, and the Blueprint
    row with its refusals (GPT's nine bad answers, as recorded there)."""

    PROVIDER = r"""#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys
me = pathlib.Path(__file__)
root = sys.argv[sys.argv.index('--repo-root') + 1]
mode = me.with_suffix('.mode').read_text().strip()
with me.with_suffix('.calls').open('a') as f:
    f.write(sys.argv[2] + ' ' + root + '\n')
sha = subprocess.check_output(['git', '-C', root, 'rev-parse', 'HEAD'], text=True).strip()
paths = subprocess.check_output(['git', '-C', root, 'ls-files'], text=True).splitlines()
files = [p for p in paths if p.endswith('.ts')]
gen = 'xxh128:fixture'
if sys.argv[2] == 'status':
    print(json.dumps({'schema': 'membrane.blueprint.v1', 'operation': 'status', 'state': 'fresh', 'fresh': True,
        'complete': True, 'generationId': gen, 'sourceHash': 'xxh128:fixturehash', 'repoRoot': root,
        'sourceObservation': {'head': sha if mode != 'wrong' else 'bad', 'dirty': False},
        'truncationReasonCount': 0, 'truncationReasonsOmitted': 0,
        'freshnessReceipt': {'schema': 'BlueprintFreshnessReceiptV1',
            'freshness': 'stale' if mode == 'stale' else 'fresh', 'generationId': gen,
            'observationMode': 'live_observation', 'liveSourceObserved': mode != 'unobserved',
            'current': {'available': True, 'dirty': False, 'vcs_revision': sha},
            'generation': {'indexed_revision': sha}}}))
else:
    findings = [{'message': 'fixture unresolved reference'}] if mode == 'finding' else []
    omissions = [{'path': p, 'reason': 'unsupported_language'} for p in paths if p not in files]
    if mode == 'omission':
        omissions.append({'path': files[0], 'reason': 'unsupported_language'})
    report = {'schema': 'membrane.blueprint.v1', 'kind': 'findings.get', 'freshness': 'current',
        'generationId': gen if mode != 'different' else 'different', 'root': root,
        'coverage': {'filesParsed': len(files), 'filesScanned': len(paths), 'omissionCount': len(omissions)},
        'findings': findings, 'omissions': omissions, 'perFileContentHashes': {p: 'xxh128:fixture' for p in paths}}
    if mode == 'missing':
        report.pop('findings')
    if mode == 'partial':
        report['perFileContentHashes'].pop(files[0])
    if mode == 'garbage':
        print('not json'); sys.exit(0)
    print(json.dumps(report))
"""

    def blueprint_repo(self):
        self.provider = os.path.join(self.tmp, "membrane" + (".py" if os.name == "nt" else ""))
        with open(self.provider, "w") as fh:
            fh.write(self.PROVIDER)
        os.chmod(self.provider, 0o755)
        program, tool_files = self.provider, [self.provider]
        if os.name == "nt":
            # Windows starts a program, not a script with a first line naming
            # its interpreter. A one-line command file starts the same recorded
            # provider, and both files are what decides its answer.
            program = os.path.join(self.tmp, "membrane.cmd")
            with open(program, "w") as fh:
                fh.write('@"%s" "%s" %%*\n' % (sys.executable, self.provider))
            tool_files = [program, self.provider]
        self.mode = os.path.join(self.tmp, "membrane.mode")
        self.calls = os.path.join(self.tmp, "membrane.calls")
        self.set_mode("ok")
        self.write("app/a.ts", "export const a = 1;\n")
        self.write("README.md", "hello\n")
        self.write("gate.json", json.dumps({
            "blueprint": {"argv": [program, "blueprint"], "tool_files": tool_files,
                          "extensions": [".ts"], "timeout_s": 20},
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "ws", "dir": "app", "reads": ["app"],
                            "b": ['%s -c "open(\'../../../compiled\', \'a\').write(\'x\')"' % PY]}]}))
        return self.commit_all("blueprint fixture")

    def set_mode(self, mode):
        with open(self.mode, "w") as fh:
            fh.write(mode)

    def asked(self):
        return [l.split()[0] for l in self.read(self.calls).splitlines()] if os.path.exists(self.calls) else []

    def row(self, reply):
        return [c for c in reply["class_a"]["checks"] if c["id"] == "blueprint:structural"][0]

    def test_blueprint_passes_is_reused_and_is_asked_again_when_a_file_changes(self):
        sha = self.blueprint_repo()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, self.row(reply)["status"]), (0, "pass"), reply)
        self.assertEqual(self.asked(), ["status", "findings"])
        code, reply = self.run_json("check")
        self.assertEqual(self.row(reply)["status"], "cached")
        self.assertEqual(self.asked(), ["status", "findings"])          # not asked again
        code, out = self.gate("verdict-path", self.repo)
        scans = util.read_json(out.strip().replace("{commit}", sha))["scans"]
        self.assertIn({"id": "blueprint:structural", "status": "pass"}, scans)
        # The review's finding: a changed tsconfig.json changes Blueprint's
        # answer, so a stored pass must not outlive it. Any change to the
        # commit asks again, covered file or not.
        self.write("tsconfig.json", '{"compilerOptions": {"strict": true}}\n')
        self.commit_all("configuration")
        code, reply = self.run_json("check")
        self.assertEqual(self.row(reply)["status"], "pass")
        self.assertEqual(self.asked(), ["status", "findings"] * 2)
        self.write("app/a.ts", "export const a = 2;\n")
        self.commit_all("a covered file")
        code, reply = self.run_json("check")
        self.assertEqual(self.row(reply)["status"], "pass")
        self.assertEqual(self.asked(), ["status", "findings"] * 3)

    def test_blueprint_refuses_every_answer_it_cannot_trust_and_nothing_is_built(self):
        self.blueprint_repo()
        self.start_services()
        for mode in ("wrong", "stale", "unobserved", "different", "omission", "missing",
                     "partial", "garbage", "finding"):
            with self.subTest(mode=mode):
                self.set_mode(mode)
                self.write("app/a.ts", "export const a = '%s';\n" % mode)
                self.commit_all(mode)
                code, reply = self.run_json("b")
                self.assertEqual((code, reply["status"], reply["jobs"]), (1, "class-a-failed", []), mode)
                self.assertEqual(self.row(reply)["status"], "fail")
                self.assertIn("Blueprint:", self.row(reply)["tail"])
        self.assertFalse(os.path.exists(os.path.join(self.tmp, "compiled")))
        self.assertEqual(os.listdir(util.p("queue")), [])
        # a changed tool is a changed answer: the stored pass is not reused
        self.set_mode("ok")
        code, reply = self.run_json("check")
        self.assertEqual(self.row(reply)["status"], "pass")
        with open(self.provider, "a") as fh:
            fh.write("# a new version of the tool\n")
        code, reply = self.run_json("check")
        self.assertEqual(self.row(reply)["status"], "pass")              # asked again, not "cached"

    def test_blueprint_reads_the_gates_copy_when_the_folder_has_unsaved_edits(self):
        self.blueprint_repo()
        self.start_services(broker=False)
        with open(os.path.join(self.repo, "app", "a.ts"), "w") as fh:
            fh.write("an unsaved edit\n")
        code, reply = self.run_json("check")
        self.assertEqual((code, self.row(reply)["status"]), (0, "pass"), reply)
        roots = {l.split()[1] for l in self.read(self.calls).splitlines()}
        self.assertEqual(len(roots), 1)
        self.assertNotEqual(os.path.realpath(roots.pop()), os.path.realpath(self.repo))
        self.assertEqual(self.read(os.path.join(self.repo, "app", "a.ts")), "an unsaved edit\n")

    def test_the_gates_copy_answers_git_questions_about_the_commit(self):
        # Gemini's point: a build script that stamps a version asks git.
        ask = ('%s -c "import subprocess, os; o = lambda *a: subprocess.check_output(a, text=True).strip(); '
               'open(os.path.join(os.environ[\'CARGO_TARGET_DIR\'], \'git.txt\'), \'w\').write('
               'o(\'git\', \'rev-parse\', \'HEAD\') + \'|\' + o(\'git\', \'status\', \'--porcelain\') + \'|\' '
               '+ str(len(o(\'git\', \'ls-files\').splitlines())))"' % PY)
        self.write("ws/src.txt", "one\n")
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "ws", "dir": "ws", "reads": ["ws"], "b": [ask]}]}))
        sha = self.commit_all("asks git")
        before = sorted(os.listdir(os.path.join(self.repo, ".git", "refs", "heads")))
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        head, status, count = self.read(os.path.join(results[0]["target"], "git.txt")).split("|")
        self.assertEqual((head, status, int(count)), (sha, "", 1))   # one tracked file in this folder
        self.assertEqual(sorted(os.listdir(os.path.join(self.repo, ".git", "refs", "heads"))), before)
        self.assertEqual(sh(self.repo, "git", "status", "--porcelain"), "")

    def test_gate_ci_runs_one_request_to_its_end_with_a_gate_of_its_own(self):
        self.make_toy()
        code, out = self.gate("ci", self.repo, "--to", "build", "--workspace", "ws1")
        self.assertEqual(code, 0, out)
        self.assertIn("pass", out)
        self.assertEqual([l["label"] for l in self.ledger_lines("step")], ["ws1-b", "ws1-build"])
        self.assertFalse(util.lock_held(util.p("state", "gate.lock"))
                         or util.lock_held(util.p("state", "broker.lock")))   # both stopped again
        # a failing scan: exit 1, and nothing is built
        open(self.ledger, "w").close()
        self.write("ws1/src.txt", "BAD\n")
        self.commit_all("bad")
        code, out = self.gate("ci", self.repo, "--to", "build", "--workspace", "ws1")
        self.assertEqual(code, 1, out)
        self.assertEqual(self.ledger_lines("step"), [])
        # it will not start beside a gate that is already running there
        self.start_services()
        code, out = self.gate("ci", self.repo, "--to", "check")
        self.assertEqual(code, 3, out)
        self.assertIn("already running", out)


GH_PY = """import os, sys
here = os.path.dirname(os.path.abspath(__file__))
args = " ".join(sys.argv[1:])
with open(os.path.join(here, "asked"), "a") as fh:
    fh.write(args + "\\n")
if args == "api repos/acme/thing --jq .private":
    print("false")
elif args.startswith("api repos/acme/thing/commits/"):
    print(args.split("/")[-1].split()[0])
elif args.startswith("workflow run"):
    print("https://github.com/acme/thing/actions/runs/1")
"""


FLOOR_PY = LEDGER_PY + """append_event({"kind": "floor", "argv": sys.argv[1:], "cwd": os.getcwd()})
"""


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class TheSampleWorkspaces(Base):
    """The sample (sample-app/generate.py: two workspaces, 33 crates) with the
    stand-in, for what needs the services: the two workspaces at once, tests
    that hold up no other compile (G11), a second commit that queues (G12), and
    CodeRight's step list before 928dc407. sample-app/qualify.py takes the same
    workspaces through cold, identical and six edits."""

    SAMPLE = os.path.join(ROOT, "sample-app")

    def setUp(self):
        super().setUp()
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        for name in ("Cargo.toml", "Cargo.lock", "crates", "tools"):
            source = os.path.join(self.SAMPLE, name)
            target = os.path.join(self.repo, name)
            if os.path.isdir(source):
                shutil.copytree(source, target, ignore=shutil.ignore_patterns("target"))
            else:
                shutil.copy(source, target)
        cfg = json.loads(self.read(self.SAMPLE, "steps.json").replace("qualification-gate/sample-app/", "")
                         .replace('"qualification-gate/sample-app"', '"."'))
        cfg["env"] = cfg["env"] + ["SAMPLE_HOLD"]
        self.cfg = cfg
        self.hold = os.path.join(self.tmp, "hold")
        self.env["SAMPLE_HOLD"] = self.hold
        self.env["RUSTDOCFLAGS"] = "-D warnings"
        self.write(".gitignore", "target/\n")
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.first = self.commit_all("the sample")

    def ask(self, *extra):
        code, reply = self.run_json("build", *extra)
        self.assertIn(reply["status"], ("queued", "pass"), reply)
        return reply

    def result(self, job, seconds=600):
        return self.wait_for(lambda: util.read_json(util.p("jobs", job, "result.json")), seconds)

    def in_tests(self, job):
        return os.path.exists(util.p("state", "testing", job + ".json"))

    def compiled(self, result):
        """The crates cargo compiled in a job's steps, from their logs."""
        names = set()
        for step in result["steps"]:
            for line in self.read(step["log"]).splitlines():
                words = line.split()
                if len(words) > 2 and words[0] == "Compiling":
                    names.add(words[1])
        return names

    def test_tests_hold_up_no_other_compile_and_the_two_workspaces_build_at_once(self):
        open(self.hold, "w").close()
        self.start_services()
        (main,) = [j["job"] for j in self.ask("--workspace", "main")["jobs"]]
        self.wait_for(lambda: self.in_tests(main), 600)
        # main's tests now wait on the hold file. tools, asked for only now,
        # compiles from cold and finishes while they wait (G11).
        (tools,) = [j["job"] for j in self.ask("--workspace", "tools")["jobs"]]
        done = self.result(tools)
        self.assertEqual(done["status"], "pass", done)
        self.assertIn("tools_f", self.compiled(done))
        self.assertTrue(self.in_tests(main), "main's tests ended before tools compiled")
        self.assertIsNone(util.read_json(util.p("jobs", main, "result.json")))
        os.remove(self.hold)
        self.assertEqual(self.result(main)["status"], "pass")
        # The identical request for both: nothing runs.
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []), reply)
        self.assertEqual(sorted(reply["cached"]), ["main", "tools"])
        # An edit to a crate both use: both workspaces build at once and each
        # rebuilds it and what uses it there, and nothing else.
        path = os.path.join(self.repo, "crates", "l2_b", "src", "lib.rs")
        self.write("crates/l2_b/src/lib.rs", self.read(path).replace("const OWN: u64 = 6;", "const OWN: u64 = 66;"))
        self.commit_all("a crate both use")
        jobs = {j["workspace"]: j["job"] for j in self.ask()["jobs"]}
        self.assertEqual(sorted(jobs), ["main", "tools"])
        results = {ws: self.result(job) for ws, job in jobs.items()}
        self.assertEqual([r["status"] for r in results.values()], ["pass", "pass"], results)
        self.assertEqual(self.compiled(results["main"]),
                         {"l2_b", "l3_a", "l3_b", "l4_a", "l4_b", "app_cli", "app_tools"})
        self.assertEqual(self.compiled(results["tools"]),
                         {"l2_b", "tools_a", "tools_b", "tools_c", "tools_d", "tools_e", "tools_f",
                          "tools_g"})   # tools_g watches .git/HEAD, which the new commit moved
        code, reply = self.run_json("build")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []), reply)

    def test_a_second_commit_for_a_busy_workspace_queues_and_runs_after(self):
        open(self.hold, "w").close()
        self.start_services()
        (first,) = [j["job"] for j in self.ask("--workspace", "main")["jobs"]]
        self.wait_for(lambda: self.in_tests(first), 600)
        path = os.path.join(self.repo, "crates", "l2_c", "src", "lib.rs")
        self.write("crates/l2_c/src/lib.rs", self.read(path).replace("const OWN: u64 = 7;", "const OWN: u64 = 77;"))
        self.commit_all("a second commit")
        code, reply = self.run_json("build", "--workspace", "main")
        self.assertEqual(reply["status"], "queued", reply)  # G12: not refused
        (second,) = [j["job"] for j in reply["jobs"]]
        code, again = self.run_json("build", "--workspace", "main")
        self.assertEqual(again["status"], "busy", again)  # the identical request
        time.sleep(2)
        self.assertIsNone(util.read_json(util.p("jobs", second, "result.json")))
        os.remove(self.hold)
        one, two = self.result(first), self.result(second)
        self.assertEqual((one["status"], two["status"]), ("pass", "pass"))
        self.assertGreaterEqual(two["started"], one["ended"])
        self.assertEqual(self.compiled(two), {"l2_c", "l3_b", "l3_c", "l4_a", "l4_b", "l4_c", "app_cli", "app_server"})

    def test_coderights_step_list_before_928dc407_has_its_tests_refused(self):
        # A plain release build after `cargo test --no-run` rebuilds the cdylib
        # without its dev-dependency's feature, so the tests would compile it again.
        self.cfg["workspaces"][0]["build"] = ["cargo build --workspace --locked --release"]
        self.write("gate.json", json.dumps(self.cfg, indent=1))
        self.commit_all("the step list before coderight 928dc407")
        self.start_services()
        (job,) = [j["job"] for j in self.ask("--workspace", "main")["jobs"]]
        done = self.result(job)
        (test,) = [s for s in done["steps"] if s["name"] == "test:1"]
        self.assertEqual((done["status"], test["status"]), ("fail", "fail"), done)
        self.assertIn("this test step tried to compile Rust", test["tail"])
        self.assertIn("shell", test["tail"])


if __name__ == "__main__":
    unittest.main()
