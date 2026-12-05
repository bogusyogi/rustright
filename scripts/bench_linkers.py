#!/usr/bin/env python3
"""P0 benchmark harness for adaptive acceleration (docs/adaptive-acceleration.md, section 6).

Times one Cargo workspace through a fixed edit loop and writes one JSON file:

  rustright runner (default; Adrian's Mac and Dell): every command is `rustright cargo ...`, so the broker admits,
    schedules and records it. Peak memory, run time and the check-admission time come from the broker's own receipt
    (`rustright status <id>`). Only the `default` variant runs: the broker refuses RUSTFLAGS and `--config` from a
    request, and choosing a linker or backend is the broker's job (phase P1), not the client's.
  cargo runner (CI, servers, any host where plain cargo is allowed): plain `cargo` with one private target directory
    per variant under --scratch, so variants never share or disturb the workspace's own target. Variants change the
    linker through RUSTFLAGS; peak memory is the sampled sum of the build's process tree (Unix only).

It never changes RustRight's or Cargo's defaults and never writes outside --scratch and --out. It refuses a managed
workspace (a git checkout on a host where a RustRight broker is installed, and every `--runner rustright` run): the edit
loop would overwrite concurrent edits and the direct compile bypasses the commit gate, so it runs before any write or
spawn and measures nothing (audit GB-87; docs/BROKER-CONTRACT.md RR-04, RR-09). On any other workspace an edit is applied
only to the bytes the harness itself captured and restored only if the file is still what the harness wrote (a later edit
is kept byte for byte and stops the run); every command is bounded in time and retained output.

Usage:
  python3 scripts/bench_linkers.py --workspace PATH --out FILE.json [--runner rustright|cargo]
      [--scratch DIR] [--variants default,lld] [--variant NAME=RUSTFLAGS] [--repeat 3]
      [--edit-file REL] [--edit-mode touch|append-comment] [--package NAME] [--tests]
      [--allow-rustflags-override] [--label TEXT]
"""

from __future__ import annotations

import argparse
import datetime
import json
import os
import platform
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

SCHEMA = "rustright.bench-linkers.v2"
SCRATCH_MARKER = ".rustright-bench-scratch"
BUILTIN_VARIANTS = ("default", "lld")


class HarnessError(Exception):
    """A refusal: printed as one line, exit 2, nothing measured."""


# ---------------------------------------------------------------------------------------------------------------------
# Managed workspaces (GB-87)
# ---------------------------------------------------------------------------------------------------------------------

def find_git_root(path: Path) -> Path | None:
    """The nearest directory at or above `path` that holds a `.git` entry (a checkout), or None. Reads the file system only."""
    for directory in [path, *path.parents]:
        if (directory / ".git").exists():
            return directory
    return None


def broker_control_roots(system: str, env: dict, home: str) -> list[Path]:
    """Where a RustRight broker keeps its control root on this host (managed-roots.md): the environment's, else the platform default."""
    named = env.get("RUSTRIGHT_CONTROL_ROOT") or env.get("RIGHTKIT_CONTROL_ROOT")
    if named:
        return [Path(named)]
    if system == "Darwin":
        return [Path(home) / "Library" / "Application Support" / "RightKit" / "build-control"]
    if system == "Windows":
        local = env.get("LOCALAPPDATA") or str(Path(home) / "AppData" / "Local")
        return [Path(local) / "RightKit" / "build-control"]
    return []


def broker_installed(system: str, env: dict, home: str) -> bool:
    """Whether a RustRight broker is installed on this host: its control root, named or default, holds a config. File system only, no spawn."""
    return any((root / "config.json").is_file() for root in broker_control_roots(system, env, home))


def managed_workspace(workspace: Path, runner: str, system: str, env: dict, home: str) -> str | None:
    """Why `workspace` is a managed workspace (a refusal reason), or None. A checkout is managed when the broker runs on it (`--runner rustright`) or the host
    has a broker installed (plain cargo there is the gate's to route). Neither check starts a process or writes a file."""
    root = find_git_root(workspace)
    if root is None:
        return None
    if runner == "rustright":
        return f"{workspace} is in the git checkout {root}, which the broker manages: the rustright runner would edit it and run the broker on it, not on a selected commit"
    if broker_installed(system, env, home):
        return f"{workspace} is in the git checkout {root} on a host with a RustRight broker installed: plain cargo there would compile the live checkout around the commit gate"
    return None


# ---------------------------------------------------------------------------------------------------------------------
# Variants
# ---------------------------------------------------------------------------------------------------------------------

def lld_variant(system: str) -> dict:
    """The lld variant for this platform: its RUSTFLAGS and the program whose presence makes it available."""
    if system == "Linux":
        return {"rustflags": ["-C", "link-arg=-fuse-ld=lld"], "probe": "ld.lld"}
    if system == "Darwin":
        # Apple clang's -fuse-ld=lld runs ld64.lld (Homebrew `lld`); the harness records a failed link, it never guesses.
        return {"rustflags": ["-C", "link-arg=-fuse-ld=lld"], "probe": "ld64.lld"}
    if system == "Windows":
        # rust-lld ships in the toolchain's rustlib bin, which rustc puts on the linker's search path.
        return {"rustflags": ["-C", "linker=rust-lld"], "probe": "rust-lld"}
    raise HarnessError(f"no lld variant is defined for {system}")


def parse_variants(names: str, custom: list[str], system: str) -> list[dict]:
    """`--variants a,b` (built-ins) plus `--variant NAME=FLAGS` (custom), in that order, names unique."""
    variants: list[dict] = []
    for name in [n.strip() for n in names.split(",") if n.strip()]:
        if name == "default":
            variants.append({"name": "default", "rustflags": [], "probe": None})
        elif name == "lld":
            variants.append({"name": "lld", **lld_variant(system)})
        else:
            raise HarnessError(f"unknown variant {name!r}: built-ins are {', '.join(BUILTIN_VARIANTS)}; use --variant NAME=RUSTFLAGS")
    for spec in custom:
        name, sep, flags = spec.partition("=")
        name = name.strip()
        if not sep or not name or not flags.strip() or not name.replace("-", "").replace("_", "").isalnum():
            raise HarnessError(f"--variant must be NAME=RUSTFLAGS with a plain name, got {spec!r}")
        variants.append({"name": name, "rustflags": flags.split(), "probe": None})
    seen = set()
    for variant in variants:
        if variant["name"] in seen:
            raise HarnessError(f"variant {variant['name']!r} is named twice")
        seen.add(variant["name"])
    if not variants:
        raise HarnessError("no variants to run")
    return variants


def variant_environment(base: dict, variant: dict) -> dict:
    """The environment one variant's commands run with: RUSTFLAGS extended, never replaced, by the variant's flags."""
    env = dict(base)
    if variant["rustflags"]:
        existing = env.get("RUSTFLAGS", "").split()
        env["RUSTFLAGS"] = " ".join(existing + variant["rustflags"])
    return env


def config_sets_rustflags(workspace: Path) -> bool:
    """Whether the workspace's Cargo config sets rustflags, which an env RUSTFLAGS would silently replace."""
    for name in ("config.toml", "config"):
        path = workspace / ".cargo" / name
        try:
            if "rustflags" in path.read_text(encoding="utf-8", errors="replace"):
                return True
        except OSError:
            continue
    return False


def refuse_under_broker(runner: str, variants: list[dict]) -> None:
    if runner == "rustright":
        changed = [v["name"] for v in variants if v["rustflags"]]
        if changed:
            raise HarnessError(
                f"variant(s) {', '.join(changed)} change RUSTFLAGS, which the broker refuses from a request; "
                "under the rustright runner only `default` runs (a broker-selected linker is phase P1). "
                "Compare linkers with --runner cargo on a host where plain cargo is allowed"
            )


# ---------------------------------------------------------------------------------------------------------------------
# Measurement helpers
# ---------------------------------------------------------------------------------------------------------------------

def tree_rss_bytes(ps_output: str, root_pid: int) -> int:
    """Sum of resident set sizes (ps reports KiB) of `root_pid` and all its descendants, from `ps -o pid=,ppid=,rss=`."""
    children: dict[int, list[int]] = {}
    rss: dict[int, int] = {}
    for line in ps_output.splitlines():
        parts = line.split()
        if len(parts) != 3:
            continue
        try:
            pid, ppid, kib = int(parts[0]), int(parts[1]), int(parts[2])
        except ValueError:
            continue
        children.setdefault(ppid, []).append(pid)
        rss[pid] = kib
    total, stack, seen = 0, [root_pid], set()
    while stack:
        pid = stack.pop()
        if pid in seen:
            continue
        seen.add(pid)
        total += rss.get(pid, 0)
        stack.extend(children.get(pid, []))
    return total * 1024


class TreeSampler:
    """Samples a process tree's combined RSS until stopped (Unix; on Windows the peak is reported unavailable)."""

    def __init__(self, pid: int, interval: float):
        self.pid, self.interval = pid, interval
        self.peak = 0
        self.samples = 0
        self.available = os.name == "posix" and shutil.which("ps") is not None
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._run, daemon=True)

    def start(self) -> "TreeSampler":
        if self.available:
            self._thread.start()
        return self

    def _run(self) -> None:
        while not self._stop.is_set():
            try:
                out = subprocess.run(["ps", "-A", "-o", "pid=,ppid=,rss="], capture_output=True, text=True, timeout=5).stdout
                self.peak = max(self.peak, tree_rss_bytes(out, self.pid))
                self.samples += 1
            except (OSError, subprocess.SubprocessError):
                pass
            self._stop.wait(self.interval)

    def stop(self) -> dict:
        self._stop.set()
        if self._thread.is_alive():
            self._thread.join(timeout=10)
        if not self.available:
            return {"status": "unavailable", "reason": "no process-tree sampler on this platform"}
        return {"status": "ok", "peakTreeRssBytes": self.peak, "samples": self.samples, "sampledEverySeconds": self.interval}


def find_key(value, key: str):
    """The first value stored under `key` anywhere in a JSON document (depth first), or None."""
    if isinstance(value, dict):
        if key in value:
            return value[key]
        for item in value.values():
            found = find_key(item, key)
            if found is not None:
                return found
    elif isinstance(value, list):
        for item in value:
            found = find_key(item, key)
            if found is not None:
                return found
    return None


def receipt_metrics(status_output: str) -> dict:
    """What the harness keeps from `rustright status <id>`: the broker's own run time, peak RSS and check time."""
    document = None
    for line in reversed(status_output.strip().splitlines()):
        try:
            document = json.loads(line)
            break
        except ValueError:
            continue
    if document is None:
        return {"status": "unreadable"}
    check = find_key(document, "check")
    return {
        "status": "ok",
        "runMs": find_key(document, "runMs"),
        "peakRssBytes": find_key(document, "peakRssBytes"),
        "lockWaitMs": find_key(document, "lockWaitMs"),
        "checkStatus": check.get("status") if isinstance(check, dict) else None,
        "checkMs": check.get("durationMs") if isinstance(check, dict) else None,
        "checkCached": check.get("cached") if isinstance(check, dict) else None,
    }


def directory_bytes(path: Path) -> dict:
    """Logical and (Unix) allocated bytes of a directory tree, symlinks not followed."""
    logical = allocated = 0
    for root, _dirs, files in os.walk(path):
        for name in files:
            try:
                st = os.lstat(os.path.join(root, name))
            except OSError:
                continue
            logical += st.st_size
            allocated += getattr(st, "st_blocks", 0) * 512
    out = {"logicalBytes": logical}
    if os.name == "posix":
        out["allocatedBytes"] = allocated
    return out


def spread(samples: list[float]) -> dict:
    """Every sample and its spread (population standard deviation and max minus min), so a comparison reads counts and spread, not one number."""
    if not samples:
        return {"n": 0, "samples": []}
    return {"n": len(samples), "samples": samples, "stdev": round(statistics.pstdev(samples), 4), "range": round(max(samples) - min(samples), 4)}


def summarize(samples: list[float]) -> dict:
    return {"n": len(samples), "median": statistics.median(samples), "min": min(samples), "max": max(samples)} if samples else {"n": 0}


# ---------------------------------------------------------------------------------------------------------------------
# The edit
# ---------------------------------------------------------------------------------------------------------------------

def default_edit_file(workspace: Path) -> Path:
    for rel in ("src/lib.rs", "src/main.rs"):
        if (workspace / rel).is_file():
            return workspace / rel
    raise HarnessError("no src/lib.rs or src/main.rs at the workspace root; name the file to edit with --edit-file")


class Edit:
    """One reversible edit: `touch` (new mtime, same bytes) or `append-comment` (a trailing comment line). It writes only over the bytes it captured
    and restores only a file that still holds what it wrote: another writer's change is never overwritten (GB-87)."""

    def __init__(self, path: Path, mode: str):
        self.path, self.mode = path, mode
        self.original = path.read_bytes()
        self.written: bytes | None = None
        self.counter = 0

    def apply(self) -> None:
        current = self.path.read_bytes()
        if current != self.original:
            raise HarnessError(f"{self.path} changed since the harness read it; it is left as it is and nothing is edited over it")
        self.counter += 1
        self.written = self.original + f"\n// rustright-bench edit {self.counter}\n".encode() if self.mode == "append-comment" else self.original
        self.path.write_bytes(self.written)
        now = time.time()
        os.utime(self.path, (now, now))

    def restore(self) -> None:
        current = self.path.read_bytes()
        if current == self.original:
            return
        if self.written is not None and current == self.written:
            self.path.write_bytes(self.original)
            return
        raise HarnessError(f"{self.path} was edited while the harness ran; that edit is kept byte for byte and the run stops")


# ---------------------------------------------------------------------------------------------------------------------
# Runners
# ---------------------------------------------------------------------------------------------------------------------

def cargo_args(command: str, package: str | None) -> list[str]:
    args = ["test", "--no-run"] if command == "test" else [command]
    if package:
        args += ["-p", package]
    return args


OUTPUT_TAIL_BYTES = 64 * 1024
DEFAULT_STEP_TIMEOUT = 3600.0


def kill_tree(proc: subprocess.Popen) -> None:
    """Ends the command and everything it started: its own process group (Unix) or its tree (Windows)."""
    try:
        if os.name == "posix":
            os.killpg(proc.pid, 9)
        else:
            subprocess.run(["taskkill", "/F", "/T", "/PID", str(proc.pid)], capture_output=True, timeout=30)
    except (OSError, subprocess.SubprocessError):
        pass
    try:
        proc.kill()
    except OSError:
        pass


def run_step(argv: list[str], cwd: Path, env: dict, runner: str, sampler_interval: float, id_dir: Path, timeout: float = DEFAULT_STEP_TIMEOUT) -> dict:
    """Runs one command in its own process group, bounded in time and in retained output; wall time is the harness's own clock around it. A command that
    outlives `timeout` is killed with its tree and reaped, and the step is reported as timed out (GB-87)."""
    env = dict(env)
    ref = None
    if runner == "rustright":
        ref = id_dir / f"request-{time.time_ns()}.json"
        env["RUSTRIGHT_REQUEST_ID_FILE"] = str(ref)
    started = time.perf_counter()
    group = {"start_new_session": True} if os.name == "posix" else {"creationflags": getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)}
    proc = subprocess.Popen(argv, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, **group)
    tail = bytearray()

    def drain() -> None:
        # Keeps only the last OUTPUT_TAIL_BYTES: the stream is read to its end, never retained whole.
        for chunk in iter(lambda: proc.stdout.read(8192), b""):
            tail.extend(chunk)
            if len(tail) > 2 * OUTPUT_TAIL_BYTES:
                del tail[:-OUTPUT_TAIL_BYTES]

    reader = threading.Thread(target=drain, daemon=True)
    reader.start()
    sampler = TreeSampler(proc.pid, sampler_interval).start() if runner == "cargo" else None
    timed_out = False
    try:
        proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        timed_out = True
        kill_tree(proc)
        proc.wait()
    reader.join(timeout=10)
    proc.stdout.close()
    wall = time.perf_counter() - started
    result = {"argv": argv, "exitCode": proc.returncode, "wallSeconds": round(wall, 4)}
    if timed_out:
        result["timedOut"] = True
        result["timeoutSeconds"] = timeout
    if sampler is not None:
        result["memory"] = sampler.stop()
    if proc.returncode != 0 or timed_out:
        result["outputTail"] = bytes(tail[-4000:]).decode("utf-8", "replace")
    if ref is not None and not timed_out:
        result["broker"] = broker_receipt(ref, cwd, env)
    return result


def validate_receipt(status_output: str, request_id: str) -> dict:
    """The broker's answer for `request_id`, or why it cannot be a measurement: the output must parse, name this very request and, where it states a
    state, state a successful one. A wrong-id, malformed or failed receipt is `invalid` and never feeds a sample (GB-87)."""
    metrics = receipt_metrics(status_output)
    if metrics["status"] != "ok":
        return {"status": "invalid", "reason": "the status output is not a JSON document"}
    document = None
    for line in reversed(status_output.strip().splitlines()):
        try:
            document = json.loads(line)
            break
        except ValueError:
            continue
    named = {value for key in ("id", "jobId", "requestId") for value in [find_key(document, key)] if isinstance(value, str)}
    if request_id not in named:
        return {"status": "invalid", "reason": f"the receipt names {sorted(named) or 'no request'}, not {request_id}"}
    state = find_key(document, "state") or find_key(document, "status")
    if isinstance(state, str) and state not in ("SUCCEEDED", "ok"):
        return {"status": "invalid", "reason": f"the request ended {state}"}
    return metrics


def broker_receipt(ref: Path, cwd: Path, env: dict) -> dict:
    try:
        request_id = json.loads(ref.read_text(encoding="utf-8"))["requestId"]
        if not isinstance(request_id, str) or not request_id:
            raise ValueError("requestId is not a string")
    except (OSError, ValueError, KeyError) as error:
        return {"status": "no-request-id", "reason": str(error)}
    env = {k: v for k, v in env.items() if k != "RUSTRIGHT_REQUEST_ID_FILE"}
    status = subprocess.run(["rustright", "status", request_id], cwd=cwd, env=env, capture_output=True, text=True, timeout=120)
    return {"requestId": request_id, **validate_receipt(status.stdout, request_id)}


def prepare_scratch(scratch: Path, workspace: Path) -> None:
    scratch = scratch.resolve()
    if scratch == workspace or workspace in scratch.parents:
        raise HarnessError("--scratch must not be inside the workspace")
    if scratch.exists() and any(scratch.iterdir()) and not (scratch / SCRATCH_MARKER).is_file():
        raise HarnessError(f"--scratch {scratch} is not empty and is not a harness scratch directory")
    scratch.mkdir(parents=True, exist_ok=True)
    (scratch / SCRATCH_MARKER).write_text("rustright bench scratch; safe to delete\n", encoding="utf-8")


def run_variant(args, variant: dict, workspace: Path, edit: Edit, base_env: dict, id_dir: Path) -> dict:
    record: dict = {"name": variant["name"], "rustflags": variant["rustflags"], "steps": {}}
    if variant["probe"] and shutil.which(variant["probe"]) is None and not (variant["probe"] == "rust-lld" and os.name == "nt"):
        record["status"] = "unavailable"
        record["reason"] = f"{variant['probe']} is not on PATH"
        return record
    env = variant_environment(base_env, variant)
    if args.runner == "cargo":
        target = Path(args.scratch).resolve() / variant["name"] / "target"
        if target.exists():
            shutil.rmtree(target)
        target.parent.mkdir(parents=True, exist_ok=True)
        env["CARGO_TARGET_DIR"] = str(target)
        prefix = ["cargo"]
    else:
        target = None
        prefix = ["rustright", "cargo"]
    steps = record["steps"]

    def step(name: str, command: str, edited: bool, cache: str) -> None:
        try:
            if edited:
                edit.apply()
            result = run_step(prefix + cargo_args(command, args.package), workspace, env, args.runner, args.sample_interval, id_dir, args.step_timeout)
        finally:
            edit.restore()
        result["cache"] = cache
        steps.setdefault(name, []).append(result)
        if result.get("timedOut"):
            raise HarnessError(f"{variant['name']}/{name} did not finish within {args.step_timeout}s and was killed")
        if result["exitCode"] != 0:
            raise HarnessError(f"{variant['name']}/{name} exited {result['exitCode']}")
        if result.get("broker", {}).get("status") == "invalid":
            raise HarnessError(f"{variant['name']}/{name}: the broker's receipt is not a valid measurement: {result['broker']['reason']}")

    try:
        if args.runner == "cargo":
            step("cold-build", "build", False, "cold")
        step("noop-build", "build", False, "warm")
        for _ in range(args.repeat):
            step("edit-check", "check", True, "warm")
            step("edit-build", "build", True, "warm")
            if args.tests:
                step("edit-test-build", "test", True, "warm")
        record["status"] = "ok"
    except HarnessError as error:
        record["status"] = "failed"
        record["reason"] = str(error)
    record["summary"] = {name: summarize([r["wallSeconds"] for r in results if r["exitCode"] == 0]) for name, results in steps.items()}
    # Per-stage samples and their spread, over a matched population (the same variant, host, toolchain, argv and cache state).
    record["spread"] = {name: spread([r["wallSeconds"] for r in results if r["exitCode"] == 0]) for name, results in steps.items()}
    if target is not None and target.exists():
        record["disk"] = directory_bytes(target)
    return record


def host_facts(runner: str, workspace: Path, env: dict) -> dict:
    def capture(argv: list[str]) -> str | None:
        try:
            done = subprocess.run(argv, cwd=workspace, env=env, capture_output=True, text=True, timeout=120)
            return done.stdout.strip() if done.returncode == 0 else None
        except (OSError, subprocess.SubprocessError):
            return None

    facts = {
        "system": platform.system(),
        "machine": platform.machine(),
        "cpus": os.cpu_count(),
        "python": platform.python_version(),
        "gitHead": capture(["git", "rev-parse", "HEAD"]),
        "gitDirty": bool(capture(["git", "status", "--porcelain"])),
    }
    if runner == "cargo":
        facts["rustc"] = capture(["rustc", "-vV"])
        facts["cargo"] = capture(["cargo", "-V"])
    else:
        facts["rustrightStorageBefore"] = capture(["rustright", "storage", "report"])
    return facts


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--workspace", required=True)
    parser.add_argument("--out", required=True, help="JSON file to write (keep it under your scratch volume)")
    parser.add_argument("--runner", choices=("rustright", "cargo"), default="rustright")
    parser.add_argument("--scratch", help="cargo runner: directory for the per-variant target directories")
    parser.add_argument("--variants", default="default")
    parser.add_argument("--variant", action="append", default=[], help="custom NAME=RUSTFLAGS (cargo runner)")
    parser.add_argument("--repeat", type=int, default=3)
    parser.add_argument("--edit-file")
    parser.add_argument("--edit-mode", choices=("touch", "append-comment"), default="touch")
    parser.add_argument("--package")
    parser.add_argument("--tests", action="store_true", help="also time `cargo test --no-run` after an edit")
    parser.add_argument("--allow-rustflags-override", action="store_true")
    parser.add_argument("--sample-interval", type=float, default=0.2)
    parser.add_argument("--step-timeout", type=float, default=DEFAULT_STEP_TIMEOUT, help="seconds one command may run before it is killed with its tree")
    parser.add_argument("--label", default="")
    args = parser.parse_args(argv)
    try:
        workspace = Path(args.workspace).resolve()
        # GB-87: before anything is read, written or spawned.
        refusal = managed_workspace(workspace, args.runner, platform.system(), dict(os.environ), str(Path.home()))
        if refusal:
            raise HarnessError(f"refusing a managed workspace: {refusal}; nothing was written or run")
        if args.step_timeout <= 0:
            raise HarnessError("--step-timeout must be positive")
        if not (workspace / "Cargo.toml").is_file():
            raise HarnessError(f"{workspace} has no Cargo.toml")
        if args.repeat < 1:
            raise HarnessError("--repeat must be at least 1")
        variants = parse_variants(args.variants, args.variant, platform.system())
        refuse_under_broker(args.runner, variants)
        if any(v["rustflags"] for v in variants) and config_sets_rustflags(workspace) and not args.allow_rustflags_override:
            raise HarnessError("the workspace's .cargo config sets rustflags, which a variant's RUSTFLAGS would replace; "
                               "pass --allow-rustflags-override to measure anyway")
        if args.runner == "cargo":
            if not args.scratch:
                raise HarnessError("--runner cargo needs --scratch (the variants' target directories go there)")
            prepare_scratch(Path(args.scratch), workspace)
        edit_path = (workspace / args.edit_file) if args.edit_file else default_edit_file(workspace)
        edit = Edit(edit_path, args.edit_mode)
        base_env = dict(os.environ)
        started = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds")
        report = {
            "schema": SCHEMA,
            "label": args.label,
            "startedAt": started,
            "runner": args.runner,
            "workspace": str(workspace),
            "package": args.package,
            "edit": {"file": str(edit_path.relative_to(workspace)), "mode": args.edit_mode},
            "repeat": args.repeat,
            "host": host_facts(args.runner, workspace, base_env),
            "plan": {"argvPerStep": "each step records its argv and cache state (cold|warm); every variant runs the same population", "stepTimeoutSeconds": args.step_timeout},
            "variants": [],
        }
        with tempfile.TemporaryDirectory(prefix="rustright-bench-") as id_dir:
            for variant in variants:
                report["variants"].append(run_variant(args, variant, workspace, edit, base_env, Path(id_dir)))
                print(f"{variant['name']}: {report['variants'][-1]['status']}", file=sys.stderr)
        if args.runner == "rustright":
            report["host"]["rustrightStorageAfter"] = host_facts(args.runner, workspace, base_env)["rustrightStorageBefore"]
        report["finishedAt"] = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds")
        out = Path(args.out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        print(f"wrote {out}", file=sys.stderr)
        return 0 if all(v["status"] in ("ok", "unavailable") for v in report["variants"]) else 1
    except HarnessError as error:
        print(f"bench_linkers: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
