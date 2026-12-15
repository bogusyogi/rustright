"""Small real-process acceptance harness; standard library only."""
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import signal
import subprocess
import sys
import threading
import time


class Blocked(Exception):
    pass


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def require(condition, reason):
    if not condition:
        raise AssertionError(reason)


def quoted(words):
    # gate's command parser accepts double quoted Windows and Unix paths. The
    # runner itself always uses argv arrays, never shell=True.
    return " ".join('"' + str(x).replace('"', '\\"') + '"' for x in words)


def utcnow():
    return datetime.now(timezone.utc).isoformat()


@dataclass
class Answer:
    code: int
    stdout: str
    stderr: str
    value: dict
    log: str

    @property
    def text(self):
        return self.stdout + self.stderr


class Run:
    def __init__(self, args):
        self.args = args
        self.root = Path(args.out).resolve()
        self.root.mkdir(parents=True, exist_ok=False)
        self.gate = Path(args.gate).resolve()
        self.workload = Path(__file__).with_name("workload.py").resolve()
        self.go = str(Path(args.go).resolve()) if args.go else None
        self.rows = []
        self.lock = threading.Lock()
        self.started = time.monotonic()
        self.initial_digest = sha256(self.gate)
        self.native = args.native
        self.pack_root = Path(__file__).resolve().parent.parent
        sys.path.insert(0, str(self.pack_root))
        from tools.packlib import suite_digest
        self.digest_function = suite_digest
        self.initial_suite_digest = suite_digest(self.pack_root)
        if args.suite_digest and args.suite_digest != self.initial_suite_digest:
            raise ValueError("Supplied suite digest does not match these actual test sources")
        self.go_version = ""
        self.go_env = {}
        if self.go:
            result = subprocess.run([self.go, "env", "-json", "GOVERSION", "GOCACHE", "GOMODCACHE"], capture_output=True, text=True, timeout=15)
            if result.returncode:
                raise ValueError("--go must name the real Go toolchain: " + result.stderr)
            self.go_env = json.loads(result.stdout)
            self.go_version = self.go_env["GOVERSION"]
        self.metadata = {
            "schema": "rustright.acceptance-results/1",
            "run_id": "runtime-" + datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + self.initial_digest[:12],
            "candidate": {"commit": args.candidate_commit, "binary_sha256": self.initial_digest, "binary_path": str(self.gate),
                          "source_binding": "caller-asserted commit; binary bytes measured independently"},
            "platform": {"os": platform.system().lower(), "arch": platform.machine()},
            "started_at": utcnow(), "suite_digest": self.initial_suite_digest, "results": self.rows,
            "scope": "Real current engine CLI with independent process fixtures; exact packaged consolidated entry and hosted qualification are separate requirements.",
            "go_toolchain": {"path": self.go, **self.go_env},
        }

    def add(self, case_id, group, polarity, status, reason, observed="", evidence=None, scope="engine-process", details=None):
        row = dict(case_id=case_id, group_id=group, polarity=polarity, status=status, reason=reason,
                   observed=observed, evidence=evidence or [], scope=scope, real_process=True,
                   gate_mocked=False, finished_at=utcnow(), details=details or {})
        with self.lock:
            self.rows.append(row)
            print(case_id + " " + status + " " + reason, flush=True)
        return row

    def finish(self):
        if self.digest_function(self.pack_root) != self.initial_suite_digest:
            self.add("R-SUITE-IDENTITY", "A03", "negative", "fail", "Suite or catalogue changed during the test run; this run cannot qualify the changed suite")
        if sha256(self.gate) != self.initial_digest:
            self.add("R-BINARY-IDENTITY", "I04", "negative", "fail", "Candidate binary changed during the test run")
        from registry import case_definitions
        seen = {row["case_id"] for row in self.rows}
        for case in case_definitions():
            if case["id"] not in seen:
                self.add(case["id"], case["group_id"], case["polarity"], "blocked",
                         "Journey setup or an earlier phase did not reach this assertion",
                         evidence=[], scope=case["scope"])
        self.metadata["finished_at"] = utcnow()
        self.metadata["duration_seconds"] = round(time.monotonic() - self.started, 3)
        self.rows.sort(key=lambda x: x["case_id"])
        self.metadata["counts"] = {status: sum(r["status"] == status for r in self.rows) for status in ("pass", "fail", "blocked", "not_run")}
        self.metadata["full_qualification"] = False
        self.metadata["status"] = "fail" if any(r["status"] == "fail" for r in self.rows) else "incomplete" if any(r["status"] in ("blocked", "not_run") for r in self.rows) else "pass"
        (self.root / "results.json").write_text(json.dumps(self.metadata, indent=2) + "\n")
        return self.metadata


class Rig:
    def __init__(self, run, name, admitted=True, cache_root=None):
        self.run = run
        self.name = name
        self.root = run.root / "fixtures" / name
        self.repo = self.root / "repo"
        self.home = self.root / "gate"
        self.cache_root = Path(cache_root) if cache_root else self.root / "cache"
        self.ledger = self.root / "workload.jsonl"
        self.workload = self.root / "pinned-workload.py"
        self.logs = self.root / "calls"
        self.call_number = 0
        self.current_evidence = []
        self.services = []
        for path in (self.repo, self.home, self.logs, self.cache_root):
            path.mkdir(parents=True, exist_ok=True)
        self.ledger.touch(exist_ok=False)
        shutil.copyfile(run.workload, self.workload)
        self.env = dict(os.environ)
        for key in list(self.env):
            if key.startswith(("GATE_", "CARGO_PROFILE_")) or key in ("RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"):
                self.env.pop(key)
        original_home = self.env.get("HOME", "")
        self.env.update({
            "GATE_HOME": str(self.home), "HOME": str(self.root / "user"), "USERPROFILE": str(self.root / "user"),
            "XDG_CACHE_HOME": str(self.cache_root), "LOCALAPPDATA": str(self.cache_root),
            "CARGO_HOME": str(self.root / "cargo"), "CARGO_NET_OFFLINE": "true",
            "GATE_DISK_FLOOR_MB": "128", "GATE_UNKNOWN_MEMORY_SHARE": "0.01", "GATE_CORE_SHARE": str(1.01 / (os.cpu_count() or 1)),
            "ACCEPTANCE_LEDGER": str(self.ledger), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": str(self.root / "gitconfig"),
            "GIT_AUTHOR_NAME": "Gate acceptance", "GIT_COMMITTER_NAME": "Gate acceptance",
            "GIT_AUTHOR_EMAIL": "acceptance@invalid.example", "GIT_COMMITTER_EMAIL": "acceptance@invalid.example",
            "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOWORK": "off", "GOFLAGS": "-p=2",
        })
        if original_home and not self.env.get("RUSTUP_HOME"):
            self.env["RUSTUP_HOME"] = str(Path(original_home) / ".rustup")
        for key in ("HOME", "CARGO_HOME"):
            Path(self.env[key]).mkdir(parents=True, exist_ok=True)
        if run.go:
            self.env["PATH"] = str(Path(run.go).parent) + os.pathsep + self.env.get("PATH", "")
            for key in ("GOCACHE", "GOMODCACHE"):
                self.env[key] = run.go_env[key]
        Path(self.env["GIT_CONFIG_GLOBAL"]).write_text("[commit]\n\tgpgsign = false\n[tag]\n\tgpgsign = false\n[core]\n\tautocrlf = false\n")
        self.git("init", "-q")
        if admitted:
            self.install_floor()

    def install_floor(self):
        pin = {"cmd": [sys.executable, str(self.workload), "standard", "standard"],
               "sha256": [sha256(sys.executable), sha256(self.workload)]}
        (self.home / "floor.json").write_text(json.dumps(pin))

    def write(self, rel, text):
        path = self.repo / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def config(self, workspaces=(), checks=(), **extra):
        cfg = {"env": ["ACCEPTANCE_LEDGER", "GOCACHE", "GOMODCACHE", "ACCEPTANCE_QA_WITNESS"],
               "checks": [{"id": "standard", "standard": True}, *checks], "workspaces": list(workspaces), **extra}
        self.write("gate.json", json.dumps(cfg, indent=2) + "\n")
        return cfg

    def command(self, op, label, *args):
        return quoted([sys.executable, str(self.workload), op, label, *args])

    def check(self, label, input):
        return {"id": label, "kind": "node", "cmd": self.command("check", label, input), "reads": [input]}

    def producer(self, label, input, output, reads=None, op="build", products=()):
        return {"cmd": self.command(op, label, input, output, *products), "reads": reads or [input], "outputs": [output]}

    def git(self, *args):
        p = subprocess.run(["git", *args], cwd=self.repo, env=self.env, capture_output=True, text=True, timeout=20)
        require(p.returncode == 0, "Git fixture setup failed: " + p.stderr)
        return p.stdout.strip()

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "--allow-empty", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def call(self, *args, timeout=45):
        self.call_number += 1
        stem = self.logs / (str(self.call_number).zfill(3) + "-" + args[0])
        argv = [str(self.run.gate), *map(str, args)]
        started = time.monotonic()
        p = subprocess.run(argv, cwd=self.repo, env=self.env, capture_output=True, text=True, timeout=timeout)
        Path(str(stem) + ".stdout").write_text(p.stdout)
        Path(str(stem) + ".stderr").write_text(p.stderr)
        Path(str(stem) + ".json").write_text(json.dumps({"argv": argv, "exit_code": p.returncode, "duration_seconds": time.monotonic() - started}, indent=2))
        self.current_evidence += [str(Path(str(stem) + suffix).relative_to(self.run.root)) for suffix in (".json", ".stdout", ".stderr")]
        try:
            value = json.loads(p.stdout)
        except json.JSONDecodeError:
            value = {}
        def collect_logs(item):
            if isinstance(item, dict):
                for key, val in item.items():
                    if key == "log" and isinstance(val, str):
                        path = Path(val)
                        if path.is_file() and path.is_relative_to(self.run.root):
                            self.current_evidence.append(str(path.relative_to(self.run.root)))
                    collect_logs(val)
            elif isinstance(item, list):
                for val in item:
                    collect_logs(val)
        collect_logs(value)
        return Answer(p.returncode, p.stdout, p.stderr, value, str(stem))

    def ci(self, to="compile", *args, timeout=60):
        return self.call("ci", self.repo, "--to", to, "--json", "--timeout", str(max(1, timeout - 5)), *args, timeout=timeout)

    def stored(self, to="compile", *args):
        return self.call("stored", self.repo, "--to", to, *args)

    def events(self, label=None, kind=None):
        if not self.ledger.exists():
            return []
        rows = [json.loads(x) for x in self.ledger.read_text().splitlines() if x]
        return [r for r in rows if (label is None or r["label"] == label) and (kind is None or r["kind"] == kind)]

    def count(self, label):
        return len(self.events(label, "start"))

    def pass_reply(self, answer):
        require(answer.code == 0 and answer.value.get("final") == "pass", "Expected real gate pass; got " + answer.text)

    def no_work(self, before, labels):
        require([self.count(label) for label in labels] == before, "Refused request executed a forbidden workload")

    @contextmanager
    def case(self, group, polarity, expected, suffix="", scope="engine-process"):
        self.current_evidence = []
        started = time.monotonic()
        cid = "RUN-" + group + "-" + ("P" if polarity == "positive" else "N") + suffix
        details = {"expected": expected, "fixture": self.name}
        try:
            yield details
        except Blocked as exc:
            status, observed = "blocked", str(exc)
        except Exception as exc:
            status, observed = "fail", type(exc).__name__ + ": " + str(exc)
        else:
            status, observed = "pass", details.pop("observed", "All explicit assertions completed")
        if polarity == "negative" and status != "blocked":
            positive_id = "RUN-" + group + "-P" + suffix
            with self.run.lock:
                positives = [row for row in self.run.rows if row["case_id"] == positive_id]
                if not positives and suffix in ("-blank", "-unknown"):
                    positives = [row for row in self.run.rows if row["case_id"] == "RUN-" + group + "-P"]
            if not positives or positives[-1]["status"] != "pass":
                details["unqualified_negative_observation"] = observed
                status, observed = "blocked", "Matched positive control did not pass; this negative cannot establish the intended rejection boundary"
        details["duration_seconds"] = round(time.monotonic() - started, 3)
        evidence = list(dict.fromkeys(self.current_evidence + ([str(self.ledger.relative_to(self.run.root))] if self.ledger.exists() else [])))
        self.run.add(cid, group, polarity, status, expected, observed, evidence, scope, details)

    def start_services(self):
        self.call("standin", "install")
        for service in ("serve", "broker"):
            stream = (self.root / (service + ".log")).open("w")
            proc = subprocess.Popen([str(self.run.gate), service], cwd=self.repo, env=self.env, stdout=stream, stderr=subprocess.STDOUT)
            self.services.append((proc, stream))
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            ans = self.call("status", "--json")
            if ans.code == 0 and ans.value.get("gate") is True and ans.value.get("broker") is True:
                return
            time.sleep(.05)
        raise AssertionError("Owned gate services did not become ready")

    def wait_file(self, path, timeout=15):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if Path(path).exists():
                return
            time.sleep(.025)
        raise AssertionError("Expected fixture barrier missing: " + str(path))

    def close(self):
        # Cancel via the candidate's ownership checks, then stop only Popen
        # handles this exact fixture created. Never kill a saved or guessed PID.
        ids = set()
        errors = []
        for folder in ("queue", "state/running", "state/testing"):
            ids.update(p.stem for p in (self.home / folder).glob("*.json"))
        for job in ids:
            try:
                answer = self.call("cancel", job, timeout=15)
                if answer.code != 0:
                    status = self.call("status", job, "--json").value.get("status")
                    if status not in ("pass", "fail", "cancelled", "interrupted", "timeout"):
                        errors.append("Owned job cancellation did not settle " + job + ": " + answer.text)
            except Exception as exc:
                errors.append("Owned job cleanup " + job + ": " + str(exc))
        for proc, stream in reversed(self.services):
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)
            stream.close()
        if errors:
            raise RuntimeError("; ".join(errors))
