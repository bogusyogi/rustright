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


class TheFiveTests(Base):
    """One test per requirement."""

    def test_1_broker_refuses_a_job_whose_class_a_has_not_passed(self):
        self.make_toy()
        self.start_services()
        digest = self.steps_digest()                                      # the same step list, at a commit that passed
        self.write("ws1/src.txt", "BAD\n")
        sha = self.commit_all()
        forged = {"repo": self.repo, "commit": sha, "workspace": "ws1",
                  "to": "build", "repo_key": "x",
                  "steps_digest": digest,
                  "cmd": "echo this field is ignored"}
        util.write_json(util.p("queue", "0000-forged.json"), forged)
        code, out = self.gate("wait", "0000-forged", "--timeout", "60")
        result = util.read_json(util.p("jobs", "0000-forged", "result.json"))
        self.assertEqual(result["status"], "refused")
        self.assertIn("class-a-not-passed", result["reason"])
        self.assertEqual(self.labels(), ["ws1-b"])                        # only the real request's step ran

    def test_1b_a_forged_job_runs_only_what_the_commit_declares(self):
        sha = self.make_toy()
        self.start_services()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        forged = {"repo": self.repo, "commit": sha, "workspace": "ws1",
                  "to": "b", "cmd": "echo injected", "steps": ["echo injected"],
                  "steps_digest": self.steps_digest("ws2")}
        util.write_json(util.p("queue", "0000-forged.json"), forged)
        self.gate("wait", "0000-forged", "--timeout", "60")
        result = util.read_json(util.p("jobs", "0000-forged", "result.json"))
        self.assertEqual(result["status"], "pass")
        self.assertEqual([s["name"] for s in result["steps"]], ["b:1"])
        self.assertEqual(self.labels(), ["ws2-b", "ws1-b"])               # the real request, then the forged job

    def test_1c_nothing_runs_when_the_gate_service_is_down(self):
        self.make_toy()
        code, out = self.gate("run", self.repo, "--to", "build")
        self.assertEqual(code, 3)
        self.assertIn("not running", out)
        self.assertEqual(self.ledger_lines(), [])

    def test_2_class_a_first_and_every_failure_reported(self):
        self.make_toy()
        self.write("ws1/src.txt", "BAD\n")
        self.write("docs/readme.txt", "BAD\n")
        sha = self.commit_all()
        self.start_services()
        code, reply = self.run_json("build")
        self.assertEqual(code, 1)
        self.assertEqual(reply["status"], "class-a-failed")
        failed = sorted(c["id"] for c in reply["class_a"]["checks"]
                        if c["status"] == "fail")
        self.assertEqual(failed, ["docs", "ws1-clean"])
        self.assertEqual(reply["jobs"], [])
        self.assertEqual(os.listdir(util.p("queue")), [])
        self.assertEqual(self.labels(), [])
        self.assertIn("seconds", reply["class_a"])
        verdict = util.read_json(util.p("verdicts", commit.repo_key(self.repo),
                                        sha + ".json"))
        self.assertEqual(verdict["status"], "fail")
        self.assertEqual(verdict["commit"], sha)
        self.assertEqual({s["id"]: s["status"] for s in verdict["scans"]},
                         {"ws1-clean": "fail", "ws2-clean": "pass",
                          "docs": "fail"})

    def test_2b_a_passing_check_is_not_rerun_after_another_is_fixed(self):
        self.make_toy()
        self.write("ws1/src.txt", "BAD\n")
        self.commit_all()
        self.start_services()
        self.run_json("check")
        self.assertEqual(self.checks_run(), ["docs", "ws1-clean", "ws2-clean"])
        self.write("ws1/src.txt", "fixed\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(self.checks_run(),
                         ["docs", "ws1-clean", "ws1-clean", "ws2-clean"])

    def test_3_class_b_before_the_heavy_compile(self):
        self.make_toy()
        self.write("ws1/src.txt", "FAILB\n")
        self.commit_all()
        self.start_services()
        code, reply = self.run_json("build", "--workspace", "ws1")
        self.assertEqual(reply["status"], "queued")
        code, results = self.wait(reply)
        self.assertEqual(code, 1)
        steps = {s["name"]: s["status"] for s in results[0]["steps"]}
        self.assertEqual(steps, {"b:1": "fail", "build:1": "not-run"})
        self.assertEqual(self.labels(), ["ws1-b"])

    def test_4_same_commit_twice_reruns_no_check(self):
        self.make_toy()
        self.start_services()
        self.full_pass("b")
        before = self.ledger_lines()
        code, reply = self.run_json("b")
        self.assertEqual(code, 0)
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(reply["jobs"], [])
        self.assertEqual(sorted(reply["cached"]), ["ws1", "ws2"])
        self.assertEqual(reply["class_a"]["counts"]["ran"], 0)
        self.assertEqual(self.ledger_lines(), before)

    def test_4b_editing_one_workspace_reruns_only_its_checks(self):
        self.make_toy()
        self.start_services()
        self.full_pass("b")
        open(self.ledger, "w").close()
        self.write("ws1/src.txt", "one, edited\n")
        self.commit_all()
        code, reply = self.run_json("b")
        self.assertEqual([j["workspace"] for j in reply["jobs"]], ["ws1"])
        self.assertEqual(reply["cached"], ["ws2"])
        code, results = self.wait(reply)
        self.assertEqual(self.checks_run(), ["ws1-clean"])
        self.assertEqual(self.labels(), ["ws1-b"])
        self.assertEqual(results[0]["steps"][0]["why"], "changed: ws1")
        ran = [c for c in reply["class_a"]["checks"] if c["status"] == "pass"]
        self.assertEqual([c["why"] for c in ran], ["changed: ws1"])

    def test_4c_a_commit_that_touches_no_declared_file_reruns_nothing(self):
        self.make_toy()
        self.start_services()
        self.full_pass("b")
        open(self.ledger, "w").close()
        self.write("NOTES.md", "not read by any step\n")
        self.commit_all()
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(self.ledger_lines(), [])

    def test_4d_changing_the_gate_invalidates_nothing(self):
        self.make_toy()
        self.start_services()
        self.full_pass("b")
        self.stop_services()
        open(self.ledger, "w").close()
        # another build of the gate: a different program file and version
        self.binary = GATE_ALT
        self.start_services()
        code, out = self.gate("doctor")
        self.assertIn("9.9.9", out)
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 0)
        self.assertEqual(self.ledger_lines(), [])

    def test_5_workspaces_build_together_from_one_pool_and_a_workspace_never_overlaps(self):
        # CHANGED, by Adrian's ruling of 5 December: "why would we run them
        # one after the other? ... It should be token based". 0.4.0 ran one
        # workspace at a time. Now different workspaces build side by side,
        # every compiler drawing from one shared pool of tokens, and one
        # workspace still never has two jobs at once.
        if int((os.cpu_count() or 1) * 0.8) < 2:
            self.skipTest("a budget of two needs three cores at 80%")
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "1.0"
        self.env["GATE_CORE_SHARE"] = str(2.01 / (os.cpu_count() or 1))    # a budget of two
        self.start_services()
        code, one = self.run_json("build", "--workspace", "ws1")
        code, later = self.run_json("package", "--workspace", "ws1")   # the same workspace again
        code, two = self.run_json("build", "--workspace", "ws2")       # asked last, must not wait for it
        self.assertEqual([r["status"] for r in (one, later, two)], ["queued"] * 3)
        reply = {"jobs": one["jobs"] + two["jobs"]}
        code, results = self.wait(reply)
        self.assertEqual(code, 0)
        code, after = self.wait(later)
        self.assertEqual(code, 0)
        steps = self.ledger_lines("step")
        first = [s for s in steps if s["label"] in ("ws1-b", "ws1-build")][:2]
        second = [s for s in steps if s["label"].startswith("ws2")]
        self.assertEqual((len(first), len(second)), (2, 2))
        span = lambda group: (min(s["start"] for s in group), max(s["end"] for s in group))
        (a_start, a_end), (b_start, b_end) = span(first), span(second)
        self.assertTrue(a_start < b_end and b_start < a_end,
                        "the two workspaces did not build at the same time")
        # the same workspace's second job waited for its first, and reused
        # what the first had passed
        self.assertGreaterEqual(after[0]["started"], results[0]["ended"])
        self.assertEqual(len([s for s in steps if s["label"] == "ws1-b"]), 1)
        self.assertEqual(len([s for s in steps if s["label"] == "ws1-pack"]), 1)
        # each job has a pool of its own, which the broker fills from the one
        # budget, and a job alone may be given all of it
        self.assertTrue(results[0]["budget"]["shared_pool"])
        pools = {s["tokens"] for s in steps}
        self.assertGreaterEqual(len(pools), 2)
        self.assertTrue(all(pool and pool.startswith("--jobserver-auth=") for pool in pools), pools)
        self.assertEqual({s["jobs"] for s in steps}, {"2"})
        self.assertNotEqual(first[0]["target"], second[0]["target"])


class MoreBehaviour(Base):

    def test_the_working_tree_is_never_read(self):
        self.make_toy()
        self.start_services(broker=False)
        self.write("ws1/src.txt", "BAD but not committed\n")
        self.write("stray.txt", "untracked\n")
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (0, "pass"))
        self.assertEqual(reply["uncommitted"], 2)
        code, out = self.gate("run", self.repo)
        self.assertIn("2 uncommitted change(s)", out)
        os.remove(os.path.join(self.repo, "stray.txt"))
        self.commit_all("commit the bad line")
        self.write("ws1/src.txt", "fixed, but only in the working tree\n")
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))

    def test_an_older_commit_can_be_run_by_name(self):
        good = self.make_toy()
        self.write("ws1/src.txt", "BAD\n")
        bad = self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check", "--commit", good)
        self.assertEqual((reply["status"], reply["commit"]), ("pass", good))
        self.assertNotIn("uncommitted", reply)
        code, reply = self.run_json("check")
        self.assertEqual((reply["status"], reply["commit"]),
                         ("class-a-failed", bad))
        code, reply = self.run_json("check", "--commit", "no-such-thing")
        self.assertEqual(reply["status"], "error")

    def test_checks_never_write_the_developers_repository(self):
        cfg = {"checks": [{"id": "messy", "cmd":
                           '%s -c "open(\'left-behind.txt\', \'w\').write(\'x\')"'
                           % PY}]}
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertFalse(os.path.exists(os.path.join(self.repo, "left-behind.txt")))
        self.assertEqual(commit.dirty(self.repo), [])
        copy = util.p("builds", commit.repo_key(self.repo), "check-src")
        self.assertTrue(os.path.exists(os.path.join(copy, "left-behind.txt")))

    def test_a_missing_or_broken_step_list_is_refused(self):
        self.write("a.txt", "x\n")
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "no-config")
        self.assertIn("gate.json", reply["error"])
        self.write("gate.json", '{"checks": [{"id": "a", "cmd": "true", '
                   '"reads": ["../outside"]}], "extra": 1}')
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "bad-config")
        self.assertEqual(len(reply["problems"]), 2)

    def test_package_reruns_the_build_it_needs_and_stores_its_output(self):
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        open(self.ledger, "w").close()
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual(reply["jobs"][0]["steps"], ["package:1"])     # the build just made is not made again
        code, results = self.wait(reply)
        self.assertEqual(code, 0)
        steps = {s["name"]: s["status"] for s in results[0]["steps"]}
        self.assertEqual(steps, {"b:1": "cached", "build:1": "cached",
                                 "package:1": "pass"})
        stored = [os.path.join(dp, f) for dp, _, fs in
                  os.walk(util.p("artifacts")) for f in fs
                  if not f.endswith(".sums.json")]      # the record of what was stored
        self.assertEqual([os.path.basename(s) for s in stored], ["ws1-pack.out"])
        # CHANGED FROM 0.4.0, which ran the package step again here. Its
        # output is in the gate's store for these inputs, so it is reused.
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))
        # the stored output is deleted: it cannot be reused, so it is made again
        os.remove(stored[0])
        code, reply = self.run_json("package", "--workspace", "ws1")
        self.assertEqual(reply["jobs"][0]["steps"], ["package:1"])
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(results[0]["steps"][-1]["why"],
                         "its stored output is missing or no longer what was stored")
        self.assertTrue(os.path.isfile(stored[0]))

    def test_a_second_job_for_a_busy_workspace_queues_and_runs_after_the_first(self):
        # 9 December 2026, G12: one job at a time per workspace, and a second
        # job for it enters the queue. It was refused as "busy" before.
        self.make_toy()
        self.start_services(broker=False)
        code, first = self.run_json("build", "--workspace", "ws1")
        self.assertEqual(first["status"], "queued", first)
        self.write("ws1/src.txt", "one, edited\n")
        self.commit_all("second")
        code, second = self.run_json("build", "--workspace", "ws1")
        self.assertEqual((code, second["status"]), (0, "queued"), second)
        self.assertEqual(len(os.listdir(util.p("queue"))), 2)
        self.start_services(gate=False)
        code, results = self.wait({"jobs": first["jobs"] + second["jobs"]})
        self.assertEqual([r["status"] for r in results], ["pass", "pass"])
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one, edited\n")

    def test_a_second_overlapping_run_is_refused_and_names_the_first(self):
        # CHANGED FROM 0.4.0, which answered with the job already queued.
        # Adrian, 5 Dec: a second run of the same thing is rejected, so the
        # agent can decide to cancel and run again. Contract line AA11.
        self.make_toy()
        self.start_services(broker=False)
        code, first = self.run_json("build", "--workspace", "ws1")
        job = first["jobs"][0]["job"]
        code, second = self.run_json("build", "--workspace", "ws1")
        self.assertEqual((code, second["status"]), (2, "busy"))
        self.assertEqual(second["jobs"], [])
        self.assertEqual([(b["workspace"], b["job"], b["state"]) for b in second["busy"]],
                         [("ws1", job, "queued")])
        self.assertEqual(len(os.listdir(util.p("queue"))), 1)
        code, out = self.gate("run", self.repo, "--to", "build", "--workspace", "ws1")
        self.assertIn("already has job %s queued" % job, out)
        # a different stage of the same workspace, and another workspace, are not held
        code, other = self.run_json("b", "--workspace", "ws1")
        self.assertEqual(other["status"], "queued")
        code, other = self.run_json("build", "--workspace", "ws2")
        self.assertEqual(other["status"], "queued")
        # one busy workspace refuses the whole request: nothing more is queued
        code, both = self.run_json("build")
        self.assertEqual((both["status"], both["jobs"]), ("busy", []))
        self.assertEqual(len(os.listdir(util.p("queue"))), 3)
        code, out = self.gate("cancel", job)
        self.assertEqual(code, 0)
        code, again = self.run_json("build", "--workspace", "ws1")
        self.assertEqual(again["status"], "queued")
        self.assertNotEqual(again["jobs"][0]["job"], job)

    def test_only_the_time_cap_stops_a_check(self):
        cfg = {"checks": [{"id": "slow", "timeout_s": 1,
                           "cmd": '%s -c "import time; time.sleep(30)"' % PY}]}
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        self.start_services(broker=False)
        started = time.time()
        code, reply = self.run_json("check")
        self.assertLess(time.time() - started, 15)
        check = reply["class_a"]["checks"][0]
        self.assertEqual(check["status"], "fail")
        self.assertTrue(check["timed_out"])

    def test_a_request_waiting_when_the_service_restarts_is_still_answered(self):
        # coderight job 01796761994642236000-61ee92 (orthic#17): a `--to check`
        # got no answer for its whole 3,600 s and `gate status` said unknown,
        # while the Mac's service ran under a loop that restarts it. A started
        # service deleted every request it found, a waiting one included.
        cfg = {"checks": [{"id": "slow", "cmd": '%s -c "import time; time.sleep(4)"' % PY}]}
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        self.start_services(broker=False)
        started = time.time()
        asker = subprocess.Popen([self.binary, "run", self.repo, "--to", "check", "--json",
                                  "--timeout", "60"], env=self.env, cwd=self.repo,
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.wait_for(lambda: [n for n in os.listdir(util.p("requests")) if n.endswith(".req.json")])
        time.sleep(1)  # the check is running
        self.procs.pop("serve").kill()
        self.start_services(broker=False)
        out, _ = asker.communicate(timeout=90)
        self.assertEqual((asker.returncode, json.loads(out)["status"]), (0, "pass"), out)
        self.assertLess(time.time() - started, 40, "the asker waited for its time-out")

    def test_a_broker_restart_reports_the_interrupted_job_and_keeps_the_queue(self):
        self.make_toy()
        self.start_services(broker=False)
        code, reply = self.run_json("b")
        waiting = sorted(os.listdir(util.p("queue")))
        self.assertEqual(len(waiting), 2)
        os.makedirs(util.p("state", "running"), exist_ok=True)
        util.write_json(util.p("state", "running", "0000-was-running.json"),
                        {"id": "0000-was-running", "workspace": "ws1"})
        self.start_services(gate=False)
        code, results = self.wait(reply)
        self.assertEqual(code, 0)
        old = util.read_json(util.p("jobs", "0000-was-running", "result.json"))
        self.assertEqual(old["status"], "interrupted")


class ReportedDefects(Base):
    """Each defect found in review of 0.2.0, kept as a test."""

    def test_asking_for_an_older_commit_rebuilds_its_output(self):
        first = self.make_toy()
        self.start_services()
        self.full_pass("build")
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one\n")
        self.write("ws1/src.txt", "two\n")
        self.commit_all()
        self.full_pass("build")
        self.assertEqual(self.artifact("ws1", "ws1-build"), "two\n")
        code, reply = self.run_json("build", "--commit", first, "--workspace", "ws1")
        # Class B runs again too: the second commit rebuilt the target since
        # it last passed for this commit, so its old pass proves nothing now.
        self.assertEqual(reply["jobs"][0]["steps"], ["b:1", "build:1"])
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one\n")

    def test_an_identical_request_runs_nothing(self):
        # CHANGED on 5 December (review P0; the frozen assertion A05). This
        # was test_deleted_output_is_built_again: 0.4.0 ran the build step on
        # every request, so a file deleted from the target came back. Now an
        # identical request starts no process. What the gate vouches for is
        # a step's DECLARED outputs, which it keeps and checks by content
        # (test_a_stored_output_that_was_changed_is_rebuilt_not_served).
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        open(self.ledger, "w").close()
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []))
        self.assertEqual(self.ledger_lines("step"), [])
        self.assertEqual(os.listdir(util.p("queue")), [])

    def test_changing_where_a_check_runs_reruns_it(self):
        self.write("chk.py", 'import sys\nsys.exit(0 if open("code.txt").read()'
                   '.strip() == "ok" else 1)\n')
        self.write("good/code.txt", "ok\n")
        self.write("bad/code.txt", "broken\n")
        cfg = {"checks": [{"id": "c", "cmd": "%s ../chk.py" % PY, "dir": "good",
                           "reads": ["chk.py"]}]}
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        cfg["checks"][0]["dir"] = "bad"          # what the check reads is the same
        self.write("gate.json", json.dumps(cfg))
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))

    def test_a_step_list_with_no_checks_is_refused(self):
        self.write("ws/src.txt", "x\n")
        self.write("gate.json", json.dumps({"checks": [], "workspaces": [
            {"id": "w", "dir": "ws", "build": ["echo build"]}]}))
        self.commit_all()
        self.start_services()
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"]), (2, "bad-config"))
        self.assertEqual(len(reply["problems"]), 2)
        self.assertEqual(os.listdir(util.p("queue")), [])

    def test_a_job_is_refused_if_the_step_list_changed_after_it_was_queued(self):
        # a commit's gate.json cannot change; the machine's standard check can
        cfg = toy_config()
        cfg["checks"].append({"id": "standard", "standard": True})
        self.make_toy(cfg)
        floor = os.path.join(self.tmp, "floor.py")
        self.write_floor(floor, "--all")
        self.start_services(broker=False)
        code, reply = self.run_json("b", "--workspace", "ws1")
        self.assertEqual(reply["status"], "queued")
        self.write_floor(floor, "--more")
        self.start_services(gate=False)
        code, results = self.wait(reply)
        self.assertEqual(results[0]["status"], "refused")
        self.assertIn("step-list-changed", results[0]["reason"])
        self.assertEqual(self.labels(), [])

    def test_a_job_file_the_gate_did_not_write_is_refused(self):
        sha = self.make_toy()
        self.start_services()
        self.run_json("check")
        util.write_json(util.p("queue", "0000-forged.json"),
                        {"repo": self.repo, "commit": sha, "workspace": "ws1",
                         "to": "b"})
        self.gate("wait", "0000-forged", "--timeout", "60")
        result = util.read_json(util.p("jobs", "0000-forged", "result.json"))
        self.assertEqual(result["status"], "refused")
        self.assertEqual(self.labels(), [])

    def test_declared_toolchain_and_environment_are_in_the_key(self):
        cfg = toy_config()
        marker = os.path.join(self.tmp, "toolchain-version.txt")
        with open(marker, "w") as fh:
            fh.write("1.80\n")
        cfg["fingerprints"] = ['%s -c "print(open(r\'%s\').read())"' % (PY, marker)]
        cfg["env"] = ["GATE_TEST_FLAGS"]
        self.make_toy(cfg)
        self.env["GATE_TEST_FLAGS"] = "a"
        self.start_services()
        self.full_pass("b")
        open(self.ledger, "w").close()
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "pass")
        self.stop_services()
        with open(marker, "w") as fh:
            fh.write("1.81\n")
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 3)
        self.assertEqual(len(reply["jobs"]), 2)
        code, results = self.wait(reply)
        self.assertIn("toolchain, environment",
                      results[0]["steps"][0]["why"])
        self.stop_services()
        open(self.ledger, "w").close()
        self.env["GATE_TEST_FLAGS"] = "b"
        self.start_services()
        code, reply = self.run_json("check")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 3)


class PerFileChecks(Base):

    def make(self):
        self.write("tools/each.py", """import json, os, sys, time
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "each", "files": sys.argv[1:], "at": time.time()}) + "\\n")
sys.exit(1 if any("BAD" in open(f).read() for f in sys.argv[1:]) else 0)
""")
        for i in range(5):
            self.write("src/f%d.rs" % i, "fn f%d() {}\n" % i)
        self.write("src/notes.md", "not a source file\n")
        self.write("gate.json", json.dumps({"checks": [
            {"id": "each", "cmd": "%s tools/each.py" % PY, "reads": ["src"],
             "files": ["*.rs"]}]}))
        return self.commit_all()

    def seen(self):
        return [sorted(l["files"]) for l in self.ledger_lines("each")]

    def test_only_new_and_changed_files_are_checked_again(self):
        self.make()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(self.seen(), [["src/f%d.rs" % i for i in range(5)]])
        self.assertEqual(reply["class_a"]["checks"][0]["files"], "5 of 5")

        self.write("src/f3.rs", "fn f3() { let _ = 1; }\n")
        self.write("src/new.rs", "fn new() {}\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(self.seen()[-1], ["src/f3.rs", "src/new.rs"])
        self.assertEqual(reply["class_a"]["checks"][0]["files"], "2 of 6")

        code, reply = self.run_json("check")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 0)
        self.assertEqual(len(self.seen()), 2)

    def test_another_file_the_check_reads_rechecks_every_file(self):
        # CHANGED FROM 0.4.0, which checked nothing again here. A file under
        # `reads` that the patterns do not match is an input to every file's
        # result (a lint configuration, say), so changing it rechecks them all.
        self.make()
        self.start_services(broker=False)
        self.run_json("check")
        self.write("src/notes.md", "still not a source file\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(reply["class_a"]["checks"][0]["files"], "5 of 5")
        self.assertEqual(reply["class_a"]["checks"][0]["why"], "changed: src/notes.md")
        self.assertEqual(len(self.seen()), 2)

    def test_a_failing_file_is_checked_again_until_it_passes(self):
        sha = self.make()
        self.write("src/f1.rs", "BAD\n")
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        code, reply = self.run_json("check")                              # no pass was stored: it fails again
        self.assertEqual(reply["status"], "class-a-failed")
        self.write("src/f1.rs", "fn f1() {}\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")


class TheCommitsStepList(Base):
    """Rev 5: each repository owns its committed gate.json; there are no
    owner-held lists."""

    def test_the_commits_list_is_in_force_and_a_commit_without_one_is_refused(self):
        self.make_toy()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"], reply["steps_from"]), (0, "pass", "commit: gate.json"))
        sh(self.repo, "git", "rm", "-q", "gate.json")
        self.commit_all("no step list")
        open(self.ledger, "w").close()
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (2, "no-config"))
        self.assertIn("no gate.json in the commit", reply["error"])
        self.assertEqual(self.ledger_lines(), [])


SETUP_PY = """import json, os, sys, time
name = sys.argv[1]
with open(os.environ["GATE_TEST_LEDGER"], "a") as fh:
    fh.write(json.dumps({"kind": "setup", "name": name, "at": time.time()}) + "\\n")
open(name + "-installed.txt", "w").write(open(sys.argv[2]).read())
"""

NEEDS_PY = """import sys
open(sys.argv[1]).read()
"""


class SetupSteps(Base):

    def make(self):
        self.write("tools/check.py", CHECK_PY)
        self.write("tools/step.py", STEP_PY)
        self.write("tools/setup.py", SETUP_PY)
        self.write("tools/needs.py", NEEDS_PY)
        self.write("lock.txt", "v1\n")
        self.write("ws1/src.txt", "one\n")
        cfg = {
            "setup": [{"cmd": "%s tools/setup.py deps lock.txt" % PY,
                       "reads": ["lock.txt", "tools"]}],
            "checks": [{"id": "needs-deps", "reads": ["ws1", "tools"],
                        "cmd": "%s tools/needs.py deps-installed.txt" % PY}],
            "workspaces": [{
                "id": "ws1", "dir": "ws1", "reads": ["ws1", "tools", "lock.txt"],
                "setup": [{"cmd": "%s ../tools/setup.py ws ../lock.txt" % PY,
                           "reads": ["lock.txt", "tools"]}],
                "b": ["%s ../tools/needs.py ws-installed.txt" % PY,
                      "%s ../tools/step.py ws1-b src.txt" % PY]}]}
        self.write("gate.json", json.dumps(cfg, indent=1))
        return self.commit_all("first")

    def setups(self):
        return [l["name"] for l in self.ledger_lines("setup")]

    def test_setup_reruns_only_when_what_it_reads_changes(self):
        self.make()
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(reply["status"], "queued", reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.setups(), ["deps", "ws"])
        self.assertEqual([s["name"] for s in results[0]["steps"]],
                         ["setup:1", "b:1", "b:2"])

        self.write("ws1/src.txt", "one, edited\n")
        self.commit_all()
        code, reply = self.run_json("b")
        self.wait(reply)
        self.assertEqual(self.setups(), ["deps", "ws"])

        self.write("lock.txt", "v2\n")
        self.commit_all()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        # The lock file changed, so both setups run again, and so does
        # the check that runs in the copy the first setup prepared.
        self.assertEqual(self.setups(), ["deps", "ws", "deps", "ws"])
        self.assertEqual(reply["class_a"]["counts"]["ran"], 1)
        self.write("ws1/src.txt", "one, edited again\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(reply["class_a"]["counts"]["ran"], 1)
        self.assertEqual(self.setups(), ["deps", "ws", "deps", "ws"])

    def test_setup_runs_again_after_the_copy_is_deleted(self):
        self.make()
        self.start_services(broker=False)
        self.run_json("check")
        self.assertEqual(self.setups(), ["deps"])
        shutil.rmtree(util.p("builds", commit.repo_key(self.repo)))
        self.write("ws1/src.txt", "changed\n")
        self.commit_all()
        code, reply = self.run_json("check")
        self.assertEqual(reply["status"], "pass")
        self.assertEqual(self.setups(), ["deps", "deps"])

    def test_a_failing_setup_fails_class_a_and_runs_no_check(self):
        self.make()
        self.write("gate.json", json.dumps({
            "setup": ["%s -c \"import sys; sys.exit(3)\"" % PY],
            "checks": [{"id": "never", "cmd": "%s tools/check.py never lock.txt" % PY}]}))
        self.commit_all()
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        self.assertEqual(reply["class_a"]["checks"][0]["status"], "not-run")
        self.assertEqual(reply["class_a"]["setup"][0]["status"], "fail")
        self.assertEqual(self.checks_run(), [])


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


class OwnershipAndRecovery(Base):
    """Runs on Linux, macOS and Windows. What owns a step's processes differs:
    a process group on POSIX, a Job Object on Windows."""

    def test_a_build_outlives_a_broker_that_is_killed_and_nothing_runs_twice(self):
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "2.5"
        self.start_services()
        code, reply = self.run_json("b")
        self.assertEqual(len(reply["jobs"]), 2)
        self.wait_for(lambda: self.running().get("step_pid"))
        self.procs["broker"].kill()
        self.procs["broker"].wait()
        del self.procs["broker"]
        util.remove(util.p("state", "broker.alive"))
        self.start_services(gate=False)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual([r["status"] for r in results], ["pass", "pass"])
        steps = self.ledger_lines("step")
        self.assertEqual(sorted(s["label"] for s in steps), ["ws1-b", "ws2-b"])

    def test_a_killed_runner_is_cleaned_up_and_the_next_job_runs(self):
        self.make_toy()
        self.env["GATE_TEST_SLEEP"] = "4"
        self.start_services()
        code, reply = self.run_json("b")
        state = self.wait_for(lambda: self.running().get("step_pid")
                              and self.running())
        os.kill(state["runner_pid"], 9)
        first, second = [j["job"] for j in reply["jobs"]]
        result = self.wait_for(lambda: util.read_json(
            util.p("jobs", first, "result.json")))
        self.assertEqual(result["status"], "interrupted")
        if os.name == "nt":
            # Windows ends the step with its runner: the Job Object closes when
            # the runner dies, so the broker finds nothing left to end. The
            # gate must be using one, and say exactly that the runner stopped.
            self.assertEqual(result["reason"], "the runner stopped while this job was running")
            self.assertIn("process ownership: job object", self.gate("doctor")[1])
        else:
            self.assertIn("left running was ended", result["reason"])
        # SIGKILL is delivered asynchronously: allow it a second, far less
        # than the step's own sleep, so a step that was not ended still fails.
        self.wait_for(lambda: not pid_alive(state["step_pid"]), seconds=1)
        code, out = self.gate("wait", second, "--timeout", "60")
        self.assertEqual(code, 0, out)
        self.assertEqual(self.labels(), ["ws2-b"])

    def test_nothing_a_step_starts_outlives_the_step(self):
        self.write("tools/check.py", CHECK_PY)
        self.write("tools/stray.py", STRAY_PY)
        self.write("ws/src.txt", "x\n")
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s tools/check.py ok ws/src.txt" % PY}],
            "workspaces": [
                {"id": "ws", "dir": "ws", "b": ["%s ../tools/stray.py" % PY]}]}))
        self.commit_all()
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        with open(self.ledger + ".stray") as fh:
            stray = int(fh.read())
        self.assertFalse(pid_alive(stray))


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

    def test_cargo_rebuilds_only_the_crate_that_changed(self):
        self.make_workspace()
        self.start_services()
        code, reply = self.run_json("build")
        self.assertEqual(reply["status"], "queued", reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        log = self.build_log(results[0])
        self.assertIn("Compiling core_lib", log)
        self.assertIn("Compiling app", log)
        binary = os.path.join(results[0]["target"], "release", "app" + EXE)
        self.assertEqual(sh(self.repo, binary).strip(), "2")

        # CHANGED on 5 December (review P0, and the frozen assertion A05):
        # the identical request runs nothing at all, not even cargo.
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []))

        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two() + 1);\n}\n')
        self.commit_all("change the app only")
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        log = self.build_log(results[0])
        self.assertIn("Compiling app", log)
        self.assertNotIn("Compiling core_lib", log)
        self.assertEqual(sh(self.repo, binary).strip(), "3")
        self.assertFalse(os.path.exists(os.path.join(self.repo, "target")))

        first = sh(self.repo, "git", "rev-list", "--max-parents=0", "HEAD").strip()
        code, reply = self.run_json("build", "--commit", first)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(sh(self.repo, binary).strip(), "2")



    def test_without_the_stand_in_an_unexpected_rebuild_still_fails_the_step(self):
        if type(self) is not RealCargo:
            self.skipTest("this is the case with no stand-in installed")
        self.make_workspace()
        self.start_services()
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertFalse(results[0]["standin"])
        deps = os.path.join(results[0]["target"], "release", "deps")
        for name in [n for n in os.listdir(deps) if n.startswith("libcore_lib-")]:
            os.remove(os.path.join(deps, name))
        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two() + 4);\n}\n')
        self.commit_all("app only")
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        step = [s for s in results[0]["steps"] if s["status"] == "fail"][0]
        self.assertEqual((code, results[0]["outcome"], step["status"], step["reason"]),
                         (1, "infrastructure", "fail", "unexpected-rebuild"))
        self.assertEqual([u["crate"] for u in step["cache"]["unexpected"]], ["core_lib v0.1.0"])
        self.assertIn("already happened", step["tail"])
        self.assertNotIn("stopped", step["cache"])
        # The next run is let through for every step that shares the target,
        # so the damage costs one failed run, not one per step.
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual([s["status"] for s in results[0]["steps"]], ["pass", "pass"])
        code, reply = self.run_json("build")           # identical: nothing runs
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class StandInWithRealCargo(RealCargo):
    """The compiler stand-in and the cache audit, with real cargo."""

    def setUp(self):
        super().setUp()
        code, out = self.gate("standin", "install")
        self.assertEqual(code, 0, out)
        self.wrapper = util.p("bin", "gate-rustc" + EXE)
        self.assertTrue(os.path.isfile(self.wrapper))
        self.cargo_home = os.path.join(self.tmp, "cargo-home")
        os.makedirs(self.cargo_home)

    def cargo(self, *args, **extra):
        env = dict(self.env, CARGO_TARGET_DIR=os.path.join(self.tmp, "direct"))
        env.update(extra)
        return subprocess.run(["cargo"] + list(args), cwd=self.repo, env=env,
                              capture_output=True, text=True)

    def test_direct_compiles_are_refused_and_questions_still_work(self):
        self.make_workspace()
        refused = self.cargo("build", "--offline", RUSTC_WRAPPER=self.wrapper)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("only allowed inside the gate", refused.stderr)
        lines = util.lines("logs", "refused.log")
        self.assertGreaterEqual(len(lines), 1)
        self.assertIn("crate=core_lib", " ".join(lines))
        for args in (["metadata", "--format-version", "1", "--offline"],
                     ["tree", "--offline"]):
            ok = self.cargo(*args, RUSTC_WRAPPER=self.wrapper)
            self.assertEqual(ok.returncode, 0, ok.stderr)
        # a lease nobody issued does not help
        forged = self.cargo("build", "--offline", RUSTC_WRAPPER=self.wrapper,
                            GATE_LEASE="ab" * 16)
        self.assertNotEqual(forged.returncode, 0)

    def test_blocking_works_through_cargo_config_alone_and_can_be_undone(self):
        self.make_workspace()
        self.env["CARGO_HOME"] = self.cargo_home
        self.env["RUSTUP_HOME"] = os.environ.get("RUSTUP_HOME") or os.path.join(
            os.path.expanduser("~"), ".rustup")
        self.env.pop("RUSTC_WRAPPER", None)
        allowed = self.cargo("build", "--offline")
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        code, out = self.gate("standin", "block")
        self.assertEqual(code, 0, out)
        self.assertIn("old gate and broker", out)
        config_text = self.read(self.cargo_home, "config.toml")
        self.assertIn("rustc-wrapper", config_text)
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
        refused = self.cargo("build", "--offline")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("only allowed inside the gate", refused.stderr)
        code, out = self.gate("standin", "unblock")
        self.assertEqual(code, 0, out)
        self.assertNotIn("rustc-wrapper", self.read(self.cargo_home, "config.toml"))
        again = self.cargo("build", "--offline")
        self.assertEqual(again.returncode, 0, again.stderr)

    def test_a_class_a_check_that_compiles_is_refused(self):
        self.make_workspace()
        cfg = json.loads(self.read(self.repo, "gate.json"))
        cfg["checks"].append({"id": "sneaky", "cmd": "cargo check --workspace --offline"})
        self.write("gate.json", json.dumps(cfg))
        self.commit_all("a check that compiles")
        self.start_services(broker=False)
        code, reply = self.run_json("check")
        self.assertEqual((code, reply["status"]), (1, "class-a-failed"))
        failed = [c for c in reply["class_a"]["checks"] if c["status"] == "fail"]
        self.assertEqual([c["id"] for c in failed], ["sneaky"])
        self.assertIn("must not compile", failed[0]["tail"])

    def step(self, result, name="build:1"):
        return [s for s in result["steps"] if s["name"] == name][0]

    def build(self, *extra):
        code, reply = self.run_json("build", *extra)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertTrue(results[0]["standin"])
        self.assertEqual(os.listdir(util.p("leases")), [])
        return results[0]

    def attempt(self, *extra):
        code, reply = self.run_json("build", *extra)
        code, results = self.wait(reply)
        self.assertEqual(os.listdir(util.p("leases")), [])
        return code, results[0]

    def deps(self):
        return os.path.join(util.p("builds", commit.repo_key(self.repo),
                                   "target", "main"), "release", "deps")

    def test_a_rebuild_nothing_accounts_for_is_stopped_before_it_compiles(self):
        # Adrian, 5 Dec: unexpected rebuilds fail, so no time goes on the
        # compile. Contract line AA17.
        first = self.make_workspace()
        self.start_services()
        cache_of = lambda result: self.step(result)["cache"]

        found = cache_of(self.build())
        self.assertEqual((found["compiled"], found["reused"]), (2, 0))
        self.assertIn("first pass", found["note"])

        code, reply = self.run_json("build")           # identical: nothing runs
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))

        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two() + 1);\n}\n')
        self.commit_all("app only")
        found = cache_of(self.build())
        self.assertEqual(found, {"compiled": 1, "reused": 1})

        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
        second = self.commit_all("core, which app depends on")
        found = cache_of(self.build())
        self.assertEqual(found, {"compiled": 2, "reused": 0})

        # going back to the first commit rewrites files: expected, no alert
        found = cache_of(self.build("--commit", first))
        self.assertEqual(found, {"compiled": 2, "reused": 0})
        found = cache_of(self.build("--commit", second))
        self.assertNotIn("unexpected", found)
        self.assertEqual(util.lines("logs", "cache-alerts.log"), [])

        # damage the target folder: one crate's output goes missing
        gone = [n for n in os.listdir(self.deps()) if n.startswith("libcore_lib-")]
        self.assertTrue(gone)
        for name in gone:
            os.remove(os.path.join(self.deps(), name))
        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two() + 6);\n}\n')
        self.commit_all("app only, after the damage")
        code, result = self.attempt()
        self.assertEqual((code, result["status"], result["outcome"]),
                         (1, "fail", "infrastructure"))
        # The type check is the first step to need the crate, so it is the
        # one stopped: it last passed here at this very commit (it no longer
        # borrows a pass from another commit), so nothing it knows of
        # rewrote core. The build behind it does not run.
        step = self.step(result, "b:1")
        self.assertEqual((step["status"], step["reason"]), ("fail", "unexpected-rebuild"))
        # and it is noted in the gate's own log, for the owner to see (and on GitHub, where the repository is)
        noted = [json.loads(line) for line in self.read(util.p("logs", "cache-misses.jsonl")).splitlines()]
        self.assertEqual([(n["workspace"], n["step"], n["commit"]) for n in noted], [("main", "b:1", result["commit"])])
        self.assertEqual(self.step(result)["status"], "not-run")
        self.assertEqual([u["crate"] for u in step["cache"]["unexpected"]],
                         ["core_lib v0.1.0"])
        self.assertEqual(step["cache"]["stopped"], "before compiling")
        self.assertIn("stopped before compiling", step["tail"])
        # nothing compiled it: its library is still missing
        self.assertEqual([n for n in os.listdir(self.deps())
                          if n.startswith("libcore_lib-") and n.endswith(".rlib")], [])
        lines = util.lines("logs", "cache-alerts.log")
        self.assertEqual(len(lines), 1)
        self.assertIn("crate=core_lib v0.1.0", lines[0])
        code, out = self.gate("status", result["job"])
        self.assertIn("unexpected rebuild: core_lib v0.1.0", out)
        self.assertIn("not an error in the code", out)
        code, out = self.gate("status")
        self.assertIn("unexpected rebuilds recorded: 1", out)

        # the next run is let through, once, and rebuilds
        found = cache_of(self.build())
        self.assertEqual((found["compiled"], found["reused"]), (2, 0))
        code, reply = self.run_json("build")
        self.assertEqual((reply["status"], reply["jobs"]), ("pass", []))
        self.assertEqual(len(util.lines("logs", "cache-alerts.log")), 1)

    def test_a_changed_machine_setting_is_stopped_at_the_first_crate(self):
        # A flag changed outside the repository makes every crate rebuild.
        # That is the cold cache the owner wants caught cheaply.
        self.env["CARGO_HOME"] = self.cargo_home
        self.make_workspace()
        self.start_services()
        self.build()
        with open(os.path.join(self.cargo_home, "config.toml"), "w") as fh:
            fh.write('[build]\nrustflags = ["--cfg", "colder"]\n')
        self.write("app/src/main.rs", 'fn main() {\n    println!("{}", '
                   'core_lib::two() + 5);\n}\n')
        self.commit_all("app only")
        code, reply = self.run_json("build")
        code, results = self.wait(reply)
        failed = [s for s in results[0]["steps"] if s["status"] == "fail"][0]
        self.assertEqual((code, failed["name"], failed["reason"]),
                         (1, "b:1", "unexpected-rebuild"))
        self.assertEqual([u["crate"] for u in failed["cache"]["unexpected"]],
                         ["core_lib v0.1.0"])
        self.assertIn("never built here", failed["cache"]["unexpected"][0]["reason"])
        self.assertEqual(failed["cache"]["compiled"], 1)      # cargo got no further than the first crate
        self.assertEqual(results[0]["steps"][-1]["status"], "not-run")
        # the next run is let through, for b:1 and build:1 alike
        code, result = self.attempt()
        self.assertEqual((code, result["status"]), (0, "pass"))
        self.assertEqual(self.step(result)["cache"]["compiled"], 2)

    def test_a_comment_in_a_dependency_rebuilds_its_dependents_in_an_incremental_build(self):
        # Found on the real RustRight workspace. In an incremental build the
        # compiler leaves a crate's metadata file untouched when a recompile
        # gives the same bytes, so the crates that depend on it looked
        # unaccounted for. The release profile is incremental only when the
        # workspace says so, as here.
        self.make_workspace()
        self.write("Cargo.toml", '[workspace]\nmembers = ["core", "app", "mid"]\nresolver = "2"\n\n'
                   '[profile.release]\nincremental = true\n')
        self.write("mid/Cargo.toml", '[package]\nname = "mid"\nversion = "0.1.0"\nedition = "2021"\n\n'
                   '[dependencies]\ncore_lib = { path = "../core" }\n')
        self.write("mid/src/lib.rs", "pub fn three() -> u32 {\n    core_lib::two() + 1\n}\n")
        sh(self.repo, "cargo", "generate-lockfile", "--offline", env=self.env)
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["reads"].append("mid")
        cfg["workspaces"][0]["b"] = ["cargo build --workspace --locked --release"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("an incremental build")
        self.start_services()
        self.build()
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n// a comment\n")
        self.commit_all("a comment only")
        found = self.step(self.build(), "b:1")["cache"]
        self.assertEqual((found["compiled"], found["reused"]), (3, 0))
        self.assertNotIn("unexpected", found)
        self.assertEqual(util.lines("logs", "cache-alerts.log"), [])

    def test_a_script_cannot_build_another_profile(self):
        # The review's P0: the release-only rule on the real compiler call.
        self.make_workspace()
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["b"] = ['%s -c "import subprocess, sys; sys.exit(subprocess.call('
                                     '[\'cargo\', \'check\', \'--workspace\', \'--locked\']))"' % PY]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a script that builds the dev profile")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (1, "fail"))
        self.assertIn("only the release profile is built", results[0]["steps"][-1]["tail"])
        deps = os.path.join(results[0]["target"], "debug", "deps")
        self.assertFalse(os.path.isdir(deps) and [n for n in os.listdir(deps) if n.endswith(".rmeta")])

    def test_a_test_step_that_compiles_rust_is_refused(self):
        # Contract: test binaries are compiled under the allowance; the test
        # lane runs without compile capacity. The b step only checks, so a
        # test step's `cargo build` must compile, and is refused.
        self.make_workspace()
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["tests"] = ["cargo build --workspace --locked --release"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a test step that compiles")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (1, "fail"))
        last = results[0]["steps"][-1]
        self.assertEqual((last["name"], last["status"]), ("test:1", "fail"))
        self.assertIn("this test step tried to compile Rust", last["tail"])
        self.assertIn("lane=test", " ".join(util.lines("logs", "refused.log")))
        self.assertFalse(os.path.exists(os.path.join(results[0]["target"], "release", "app" + EXE)))

    def test_a_doctest_compiles_only_where_compiling_is_allowed(self):
        # `cargo test --no-run` builds no doctest, and rustdoc compiles one
        # itself: no compiler is started for it. Under the stand-in, a test
        # step that reaches a doctest is refused; a 'b' step runs it.
        self.make_workspace()
        self.write("core/src/lib.rs", "/// ```\n/// assert_eq!(core_lib::two(), 2);\n/// ```\n"
                   "pub fn two() -> u32 {\n    2\n}\n")
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["b"] = ["cargo test --workspace --locked --release --no-run"]
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a doctest left to the test step")
        self.start_services()
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual((code, results[0]["status"]), (1, "fail"))
        last = results[0]["steps"][-1]
        self.assertEqual((last["name"], last["status"]), ("test:1", "fail"))
        self.assertIn("this test step tried to compile Rust", last["tail"])
        self.assertIn("crate=core_lib  package=core_lib  lane=test", " ".join(util.lines("logs", "refused.log")))
        cfg["workspaces"][0]["b"].append("cargo test --workspace --locked --release --doc")
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release --lib --bins --tests"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("the doctest runs where compiling is allowed")
        code, reply = self.run_json("b")
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        doc = [s for s in results[0]["steps"] if s["name"] == "b:2"][0]
        self.assertIn("1 passed", self.read(doc["log"]))
        # and the gate's own check of the docs still answers: probes pass
        self.assertNotIn("lane=build", " ".join(util.lines("logs", "refused.log")))

    def test_a_build_for_a_named_target_goes_through_and_rebuilds_only_what_changed(self):
        # Release profile only: `--target <triple>` puts it under
        # <target>/<triple>/release, which is still the release profile.
        triple = [l.split()[1] for l in subprocess.run(["rustc", "-vV"], capture_output=True,
                                                         text=True).stdout.splitlines() if l.startswith("host:")][0]
        self.make_workspace()
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["build"] = ["cargo build --workspace --locked --release --target " + triple]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a build for a named target")
        self.start_services()
        result = self.build()
        self.assertTrue(os.path.isfile(os.path.join(result["target"], triple, "release", "app" + EXE)))
        self.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
        self.commit_all("an edit")
        log = self.build_log(self.build())
        self.assertIn("core_lib", log)
        self.assertEqual(util.lines("logs", "refused.log"), [])

    def test_a_warm_repeat_compiles_nothing_after_cargo_copies_an_example_again(self):
        # rustright#5, 9 December 2026 (RightKit run 48146691818): Cargo copies
        # each example from deps to release/examples, and any later cargo
        # command, a fresh one in the test lane included, copies its own
        # variant there again. The gate had stamped that copy, so the warm
        # repeat found the target changed and ran every step again.
        if os.name == "nt":
            # For MSVC, Cargo names a path package's executables without its
            # hash, so deps holds one variant of an example, not two: another
            # variant is compiled (and the test lane refused), never just copied.
            self.skipTest("on Windows Cargo keeps one variant of an example")
        self.make_workspace()
        self.write("app/Cargo.toml", '[package]\nname = "app"\nversion = "0.1.0"\n'
                   'edition = "2021"\n\n[features]\nextra = []\n\n[dependencies]\n'
                   'core_lib = { path = "../core" }\n')
        # a library with no doctests says so: rustdoc is then not run in the test lane
        self.write("core/Cargo.toml", '[package]\nname = "core_lib"\nversion = "0.1.0"\n'
                   'edition = "2021"\n\n[lib]\ndoctest = false\n')
        self.write("app/examples/demo.rs", 'fn main() {\n    println!("{}", '
                   'cfg!(feature = "extra"));\n}\n')
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["build"] = ["cargo test --workspace --locked --release --no-run",
                                         "cargo build --workspace --locked --release --examples --features app/extra"]
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("an example built two ways")
        self.start_services()
        first = self.build()
        self.assertEqual(first["status"], "pass", first)
        demo = os.path.join(first["target"], "release", "examples", "demo" + EXE)
        self.assertEqual(subprocess.run([demo], capture_output=True, text=True).stdout.strip(),
                         "false", "the test lane did not copy its own variant over the example")
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []), reply)
        self.assertEqual(reply["cached"], ["main"])

    def test_a_timings_report_written_by_the_tests_does_not_rerun_the_build(self):
        # `--timings` writes Cargo's report into the target at the end of each
        # cargo command, the test step's too, after the build was recorded. It
        # is Cargo's report, not a product: the same request runs nothing again.
        self.make_workspace()
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["b"] = ["cargo test --workspace --locked --release --no-run --timings"]
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release --lib --bins --tests --timings"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("timings in the b step and the tests")
        self.start_services()
        first = self.build()
        self.assertEqual(first["status"], "pass", first)
        self.assertTrue(os.path.isdir(os.path.join(first["target"], "cargo-timings")))
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []), reply)

    def test_clippy_as_the_last_compile_step_does_not_rerun_the_build(self):
        # Cargo notes the compiler it was last run with in .rustc_info.json:
        # clippy, then the test step's plain cargo, each write it again.
        self.make_workspace()
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["build"] = ["cargo test --workspace --locked --release --no-run",
                                         "cargo clippy --workspace --all-targets --locked --release -- -D warnings"]
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release --lib --bins --tests"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("clippy last")
        self.start_services()
        first = self.build()
        self.assertEqual(first["status"], "pass", first)
        self.assertTrue(os.path.isfile(os.path.join(first["target"], ".rustc_info.json")))
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []), reply)

    def test_debug_info_split_out_of_the_binaries_does_not_rerun_the_build(self):
        # A release profile that keeps debug info beside the binaries: .dSYM
        # bundles on macOS, .dwp files elsewhere. The same request runs nothing.
        self.make_workspace()
        self.write("Cargo.toml", self.read(self.repo, "Cargo.toml") +
                   '\n[profile.release]\ndebug = true\nsplit-debuginfo = "packed"\n')
        cfg = json.loads(self.read(os.path.join(self.repo, "gate.json")))
        cfg["workspaces"][0]["build"] = ["cargo build --workspace --locked --release --all-targets",
                                         "cargo test --workspace --locked --release --no-run"]
        cfg["workspaces"][0]["tests"] = ["cargo test --workspace --locked --release --lib --bins --tests"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("debug info split out")
        self.start_services()
        first = self.build()
        self.assertEqual(first["status"], "pass", first)
        release = os.path.join(first["target"], "release")
        split = [n for n in os.listdir(release) if n.endswith((".dSYM", ".dwp", ".pdb"))]
        self.assertTrue(split, sorted(os.listdir(release)))
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"], reply["jobs"]), (0, "pass", []), reply)

    def test_a_changed_feature_list_is_not_called_unexpected(self):
        # One crate's manifest can make another rebuild under new settings
        # with no source change. That is expected, so nothing is checked.
        self.make_workspace()
        self.write("core/Cargo.toml", '[package]\nname = "core_lib"\nversion = "0.1.0"\n'
                   'edition = "2021"\n\n[features]\nextra = []\n')
        self.commit_all("a feature nobody turns on yet")
        self.start_services()
        self.build()
        self.write("app/Cargo.toml", '[package]\nname = "app"\nversion = "0.1.0"\n'
                   'edition = "2021"\n\n[dependencies]\n'
                   'core_lib = { path = "../core", features = ["extra"] }\n')
        self.commit_all("app turns the feature on")
        found = self.step(self.build())["cache"]
        self.assertEqual((found["compiled"], found["reused"]), (2, 0))
        self.assertIn("not checked", found["note"])
        self.assertEqual(util.lines("logs", "cache-alerts.log"), [])

    def test_what_should_rebuild_does_and_is_never_refused(self):
        # Adrian's rule: two crates changed that others depend on, those
        # rebuild; that is right and must never be flagged.
        self.write("Cargo.toml", '[workspace]\nmembers = ["base", "mid", "top", "lone", "gen"]\n'
                   'resolver = "2"\n')
        def crate(name, body, deps="", extra=""):
            self.write(name + "/Cargo.toml", '[package]\nname = "%s"\nversion = "0.1.0"\n'
                       'edition = "2021"\n%s\n[dependencies]\n%s' % (name, extra, deps))
            self.write(name + "/src/lib.rs", body)
        crate("base", "pub fn one() -> u32 {\n    1\n}\n")
        crate("mid", "pub fn two() -> u32 {\n    base::one() + 1\n}\n", 'base = { path = "../base" }\n')
        crate("top", "pub fn three() -> u32 {\n    mid::two() + 1\n}\n", 'mid = { path = "../mid" }\n')
        crate("lone", "pub fn zero() -> u32 {\n    0\n}\n")
        crate("gen", 'pub const DATA: &str = include_str!("../../shared/data.txt");\n',
              extra='build = "build.rs"\n')
        self.write("gen/build.rs", 'fn main() {\n    println!("cargo:rerun-if-changed=../shared/data.txt");\n}\n')
        self.write("shared/data.txt", "one\n")
        self.write("README.md", "read me\n")
        self.write(".gitignore", "target/\n")
        sh(self.repo, "cargo", "generate-lockfile", "--offline", env=self.env)
        self.write("gate.json", json.dumps({"checks": [
            {"id": "manifest", "reads": ["Cargo.toml"],
             "cmd": '%s -c "open(\'Cargo.toml\').read()"' % PY}], "workspaces": [
            {"id": "main", "dir": ".",
             "reads": ["base", "mid", "top", "lone", "gen", "shared", "README.md",
                       "Cargo.toml", "Cargo.lock"],
             "b": ["cargo check --workspace --locked --release",
                   "cargo test --workspace --locked --release --no-run"],
             "build": ["cargo build --workspace --locked --release"]}]}, indent=1))
        first = self.commit_all("workspace")
        self.start_services()

        def built(*extra):
            result = self.build(*extra)
            return {s["name"]: (s["cache"]["compiled"], s["cache"]["reused"])
                    for s in result["steps"] if "cache" in s}

        seen = [built()]
        self.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n")
        self.commit_all("base: mid and top depend on it")
        seen.append(built())
        # found on the real RustRight workspace: an edit that changes no
        # compiled output still rebuilds the crates that depend on it
        self.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n// a comment\n")
        self.commit_all("base again: a comment only")
        seen.append(built())
        self.write("shared/data.txt", "two\n")
        self.commit_all("a file one crate includes from outside its folder")
        seen.append(built())
        self.write("README.md", "read me again\n")
        self.commit_all("no crate reads this")
        seen.append(built())
        self.write("lone/tests/new.rs", "#[test]\nfn zero() {\n    assert_eq!(lone::zero(), 0);\n}\n")
        self.write("mid/src/lib.rs", "pub fn two() -> u32 {\n    base::one() + 2 - 1\n}\n")
        last = self.commit_all("a new test target, and mid")
        seen.append(built())
        seen.append(built("--commit", first))
        seen.append(built("--commit", last))
        # build:1 is the same release build the test build (b:2) has just
        # made, so it finds everything fresh. Going back to a commit reruns
        # Class B as well: another commit has rebuilt the target since its
        # pass was stored. On the way back to the last commit b:2 also
        # rebuilds lone's test, which the first commit does not have.
        self.assertEqual(seen, [
            {"b:1": (5, 0), "b:2": (5, 0), "build:1": (0, 5)},   # cold
            {"b:1": (3, 2), "b:2": (3, 2), "build:1": (0, 5)},   # base, and the two that depend on it
            {"b:1": (3, 2), "b:2": (3, 2), "build:1": (0, 5)},   # the same three for a comment
            {"b:1": (1, 4), "b:2": (1, 4), "build:1": (0, 5)},   # the one crate that includes the file
            {"b:1": (0, 5), "b:2": (0, 5), "build:1": (0, 5)},   # a file no crate reads
            {"b:1": (2, 3), "b:2": (3, 2), "build:1": (0, 5)},   # mid and top; the test build also has lone's new test
            {"b:1": (4, 1), "b:2": (4, 1), "build:1": (0, 5)},   # back to the first commit
            {"b:1": (4, 1), "b:2": (5, 0), "build:1": (0, 5)}])  # and to the last
        self.assertEqual(util.lines("logs", "cache-alerts.log"), [])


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


class TheStandardCheckFloor(Base):
    """Rev 5, F3: with a floor pinned on the machine, every step list runs the
    shared standard check, as pinned. A list without it, or one that names it
    with its own command or scope, is refused before anything runs."""

    def setUp(self):
        super().setUp()
        self.floor = os.path.join(self.tmp, "shared", "floor.py")   # outside the repository
        os.makedirs(os.path.dirname(self.floor))
        with open(self.floor, "w") as fh:
            fh.write(FLOOR_PY)

    def pin(self):
        self.write_floor(self.floor, "--all")

    def refused(self, cfg, words):
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a list")
        code, out = self.gate("ci", self.repo, "--to", "build")
        self.assertNotEqual(code, 0, out)
        self.assertIn(words, out)
        # refused before anything ran: no check, no floor, no step
        self.assertEqual((self.checks_run(), self.ledger_lines("floor"), self.labels()), ([], [], []), out)

    def test_a_list_without_the_floor_is_refused_before_anything_runs(self):
        self.make_toy()
        self.pin()
        cfg = toy_config()
        cfg["checks"] += [{"id": "extra%d" % n, "cmd": cfg["checks"][0]["cmd"]} for n in range(5)]   # eight checks
        self.refused(cfg, "no standard check")
        # the standard check's own program, named as an ordinary check, is not the floor
        renamed = toy_config()
        renamed["checks"].append({"id": "standard", "cmd": '"%s" "%s" --all' % (sys.executable, self.floor)})
        self.refused(renamed, "no standard check")

    def test_the_list_cannot_give_the_floor_its_own_command_or_scope(self):
        self.make_toy()
        self.pin()
        for changed in ({"cmd": PY + " -c pass"}, {"dir": "ws1"}, {"reads": ["ws1"]}, {"files": ["*.txt"]}):
            cfg = toy_config()
            cfg["checks"].append(dict({"id": "standard", "standard": True}, **changed))
            self.refused(cfg, "the standard check is")
        cfg = toy_config()
        cfg["checks"] += [{"id": "standard", "standard": True}, {"id": "again", "standard": True}]
        self.refused(cfg, "one standard check")

    def test_the_floor_runs_as_pinned_and_a_changed_program_fails(self):
        cfg = toy_config()
        cfg["checks"].append({"id": "standard", "standard": True})
        self.make_toy(cfg)
        # named, and no floor on this machine: refused
        code, out = self.gate("ci", self.repo, "--to", "build")
        self.assertNotEqual(code, 0, out)
        self.assertIn("pins none", out)
        self.pin()
        code, out = self.gate("ci", self.repo, "--to", "build")
        self.assertEqual(code, 0, out)
        ran = self.ledger_lines("floor")
        self.assertEqual([r["argv"] for r in ran], [["--all"]])
        self.assertEqual(os.path.basename(ran[0]["cwd"]), "check-src")    # the commit's root
        self.assertTrue(self.labels())
        # a new floor pinned: the same commit's check is not taken from the old one's pass
        with open(self.floor, "a") as fh:
            fh.write("# a new version\n")
        self.pin()
        code, out = self.gate("ci", self.repo, "--to", "build")
        self.assertEqual((code, len(self.ledger_lines("floor"))), (0, 2), out)
        # the floor's program changed on the machine: Class A fails, nothing is built
        with open(self.floor, "a") as fh:
            fh.write("# changed\n")
        self.write("ws1/src.txt", "changed\n")
        self.commit_all("next")
        before = len(self.labels())
        code, out = self.gate("ci", self.repo, "--to", "build")
        self.assertNotEqual(code, 0, out)
        log = out.split("FAIL standard (exit 126)  log: ")[1].split("\n")[0]
        self.assertIn("not the standard check", self.read(log))
        self.assertEqual((len(self.ledger_lines("floor")), len(self.labels())), (2, before))


class TheThirdCommand(Base):
    """`gate ci --to ci`: Class A, then every local step, then the repository's
    CI for the same commit, in one run. Red at any stage starts nothing after it."""

    def setUp(self):
        super().setUp()
        self.bin = os.path.join(self.tmp, "ghbin")
        os.makedirs(self.bin)
        with open(os.path.join(self.bin, "gh.py"), "w") as fh:
            fh.write(GH_PY)
        if os.name == "nt":
            with open(os.path.join(self.bin, "gh.bat"), "w") as fh:
                fh.write('@"%s" "%s" %%*\r\n' % (sys.executable, os.path.join(self.bin, "gh.py")))
        else:
            with open(os.path.join(self.bin, "gh"), "w") as fh:
                fh.write("#!%s\n" % sys.executable + GH_PY)
            os.chmod(os.path.join(self.bin, "gh"), 0o755)
        self.env["PATH"] = self.bin + os.pathsep + self.env.get("PATH", os.environ["PATH"])

    def dispatched(self):
        asked = os.path.join(self.bin, "asked")
        return [l for l in self.read(asked).splitlines() if l.startswith("workflow run")] if os.path.exists(asked) else []

    def test_ci_is_started_only_after_class_a_and_the_local_build_pass(self):
        cfg = toy_config()
        cfg["ci"] = {"workflow": "qualify.yml"}
        self.make_toy(cfg)
        sh(self.repo, "git", "remote", "add", "origin", "https://github.com/acme/thing.git")
        # Class A red: nothing is built and CI is not started
        self.write("ws1/src.txt", "BAD\n")
        self.commit_all("bad")
        code, out = self.gate("ci", self.repo, "--to", "ci")
        self.assertEqual(code, 1, out)
        self.assertEqual((self.ledger_lines("step"), self.dispatched()), ([], []))
        # a local step red: CI is not started
        self.write("ws1/src.txt", "one\n")
        cfg["workspaces"][0]["build"] = ["%s -c \"import sys; sys.exit(3)\"" % PY]
        self.write("gate.json", json.dumps(cfg, indent=1))
        self.commit_all("a build that fails")
        code, out = self.gate("ci", self.repo, "--to", "ci")
        self.assertEqual(code, 1, out)
        self.assertEqual(self.dispatched(), [])
        # all green: CI is started once, for this commit
        cfg["workspaces"][0]["build"] = toy_config()["workspaces"][0]["build"]
        self.write("gate.json", json.dumps(cfg, indent=1))
        sha = self.commit_all("green")
        code, out = self.gate("ci", self.repo, "--to", "ci")
        self.assertEqual(code, 0, out)
        self.assertEqual(self.dispatched(), ["workflow run qualify.yml --repo acme/thing --ref main -f commit=" + sha])
        # asked again: everything is answered from what is stored, and CI is not started twice
        code, out = self.gate("ci", self.repo, "--to", "ci")
        self.assertEqual((code, len(self.dispatched())), (0, 1), out)
        self.assertIn("not sent again", out)
        # --to ci is for the whole commit
        code, out = self.gate("ci", self.repo, "--to", "ci", "--workspace", "ws1")
        self.assertEqual(code, 2, out)


@unittest.skipUnless(shutil.which("cargo"), "cargo is not installed here")
class HundredCrates(StandInWithRealCargo):
    """Adrian's own example, as GPT's native cache witness has it: 100
    crates, two changed that twenty depend on. Twenty rebuild. Real cargo,
    with the rebuild stop switched on."""

    for _name in dir(StandInWithRealCargo):
        if _name.startswith("test_"):
            locals()[_name] = None
    del _name

    def test_100_crates_two_roots_changed_twenty_rebuild(self):
        names = ["c%03d" % n for n in range(100)]
        roots = {"c000": names[2:11], "c001": names[11:20]}     # each root has nine dependents
        parent = {child: root for root, children in roots.items() for child in children}
        self.write("Cargo.toml", '[workspace]\nmembers = [%s]\nresolver = "2"\n'
                   % ", ".join('"%s"' % n for n in names))
        for name in names:
            dep = '%s = { path = "../%s" }\n' % (parent[name], parent[name]) if name in parent else ""
            self.write(name + "/Cargo.toml", '[package]\nname = "%s"\nversion = "0.1.0"\n'
                       'edition = "2021"\n\n[dependencies]\n%s' % (name, dep))
            body = "%s::f() + 1" % parent[name] if name in parent else "1"
            self.write(name + "/src/lib.rs", "pub fn f() -> u32 {\n    %s\n}\n" % body)
        self.write("README.md", "one hundred crates\n")
        self.write(".gitignore", "target/\n")
        sh(self.repo, "cargo", "generate-lockfile", "--offline", env=self.env)
        reads = names + ["Cargo.toml", "Cargo.lock", "README.md"]
        self.write("gate.json", json.dumps({
            "checks": [{"id": "ok", "cmd": "%s -c pass" % PY}],
            "workspaces": [{"id": "main", "dir": ".", "reads": reads,
                            "b": ["cargo check --workspace --locked --release --offline"]}]}))
        self.commit_all("100 crates")
        self.start_services()

        def built():
            code, reply = self.run_json("b")
            if not reply["jobs"]:
                return "nothing ran"
            code, results = self.wait(reply)
            self.assertEqual(code, 0, results)
            found = self.step(results[0], "b:1")["cache"]
            self.assertNotIn("unexpected", found)
            return (found["compiled"], found["reused"])

        self.assertEqual(built(), (100, 0))                     # cold
        self.assertEqual(built(), "nothing ran")                # identical
        self.write("README.md", "a documentation change\n")
        self.commit_all("docs")
        self.assertEqual(built(), (0, 100))
        for root in roots:
            self.write(root + "/src/lib.rs", "pub fn f() -> u32 {\n    2\n}\n")
        self.commit_all("two roots")
        self.assertEqual(built(), (20, 80))                     # the two, and the eighteen that depend on them
        self.assertEqual(util.lines("logs", "cache-alerts.log"), [])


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
