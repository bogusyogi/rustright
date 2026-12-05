#!/usr/bin/env python3
"""Rehearsal broker for the RustRight build broker on macOS.

Before a new build of the RustRight build broker is installed, this runs the CANDIDATE
broker on a side endpoint and a side data root that holds a COPY of the real workspace
records. It measures how long the candidate takes to become ready, exercises it with one
trivial job, and stops it. The live broker is never touched.

Steps, in order:
  1. Resolve the candidate broker (app bundle first, else bare) and client from a runtime
     directory, and refuse if either is missing.
  2. Create a private control root /Volumes/D/scratch/rr-rehearse-<pid> (mode 0700) and a side data root
     /Volumes/D/scratch/rustright-rehearsal/<timestamp>-<pid>/ on the same volume as the live data.
  3. Copy small workspace records (regular files directly under ws/<key>/, each under 1 MiB;
     the g/ directories are skipped) and the state/ directory from the live data root. The
     active index is never copied. Report keys, files, bytes and copy time.
  4. Derive a private config from the live config.json (unixSocket, stateFile,
     activationFencePath, controlRoot, receiptsDir, externalRoot.path, and a private
     broker.tempRoot) and write it with mode 0600.
  5. Start the candidate broker as a child with the config path as its only argument, with
     stdout and stderr logged to files in the private root. Record t0.
  6. Poll the candidate client's `list` on the side socket every 2 s until it reports a LIST
     that is not unavailable and whose broker phase is READY, the child exits, or the
     timeout passes. Print time-to-listening, time-to-ready, and phase and recovery progress.
  7. When ready, print `list` counts and submit `rustright cargo --version` from
     a private workspace (RR_REHEARSE_WORKSPACE, default /Volumes/D/claude/cutright) with a 300 s timeout. Print its exit code and last line.
  8. Stop the broker it started: SIGTERM, wait up to 30 s, then SIGKILL. On an unclean stop,
     print the last 20 lines of its stderr log.
  9. Unless --keep, remove only the two roots this run created.
 10. Print a one-line JSON summary and exit 0 only if the broker became ready, the job exited
     0, and the broker stopped cleanly.

Safety: this script never writes under the live control root
(~/Library/Application Support/RustRight/build-control; RightKit/build-control on a host that has not run the
managed-roots migration), the live data root (/Volumes/D/.rustright; /Volumes/D/.rightkit-managed before the
migration) or RightKit's gate root (/Volumes/D/.rightkit-managed). It only reads them. It signals only the child process it
started. Every path it creates or deletes must lie under /Volumes/D/scratch/rr-rehearse- or
/Volumes/D/scratch/rustright-rehearsal/ and outside every live root, and deletion is refused for
any other path.

Usage:
  python3 tools/rehearse.py --candidate <runtime dir> [--keep] [--timeout-s N] [--no-copy-state]
"""

import argparse
import copy
import json
import os
import shutil
import signal
import sqlite3
import subprocess
import sys
import time
from datetime import datetime

HOME = os.path.expanduser("~")
# The managed-roots contract (Adrian, 2026-11-04): the broker's data is RustRight's (data root .rustright, control root RustRight/build-control, build directory
# build-control); RightKit's gate data keeps .rightkit-managed. A host that has not run `rustright-install cutover --migrate-managed-roots` still has the old layout,
# so the script follows the layout the host has.
NEW_CONTROL = os.path.join(HOME, "Library", "Application Support", "RustRight", "build-control")
OLD_CONTROL = os.path.join(HOME, "Library", "Application Support", "RightKit", "build-control")
NEW_DATA = "/Volumes/D/.rustright"
GATE_ROOT = "/Volumes/D/.rightkit-managed"
LIVE_CONTROL = NEW_CONTROL if (os.path.isdir(NEW_CONTROL) or not os.path.isdir(OLD_CONTROL)) else OLD_CONTROL
LIVE_CONFIG = os.path.join(LIVE_CONTROL, "config.json")
MIGRATED = os.path.isdir(os.path.join(NEW_DATA, "build-control")) or not os.path.isdir(os.path.join(GATE_ROOT, "rightkit-build-control"))
LIVE_DATA = NEW_DATA if MIGRATED else GATE_ROOT
LIVE_BUILD = os.path.join(LIVE_DATA, "build-control" if MIGRATED else "rightkit-build-control")
# Every root a rehearsal must never write to, whichever layout the host has.
LIVE_ROOTS = (NEW_CONTROL, OLD_CONTROL, NEW_DATA, GATE_ROOT)
PRIVATE_PREFIX = "/Volumes/D/scratch/rr-rehearse-"
SIDE_PARENT = "/Volumes/D/scratch/rustright-rehearsal"
# The job needs a private workspace: the client refuses direct Cargo in a public, CI-only repository.
WORKSPACE = os.environ.get("RR_REHEARSE_WORKSPACE", "/Volumes/D/claude/cutright")
RECORD_FILE_CAP = 1024 * 1024
STATE_CAP = 50 * 1000 * 1000
UNIX_SOCKET_LIMIT = 104
POLL_S = 2
LIST_TIMEOUT_S = 20
JOB_TIMEOUT_S = 300
# The broker's SIGTERM path is probe-join + job drain + cache close (up to 15 s), so 30 s is tight (#43).
# The stop time is measured and reported as stopMs; the limit is generous so a slow-but-clean stop is told apart from a hang.
STOP_WAIT_S = int(os.environ.get("RR_REHEARSE_STOP_WAIT_S", "90"))
TAIL_LINES = 20
RUNTIME_MANIFEST = "runtime-manifest.json"
BUNDLE_BROKER = os.path.join("RustRight Broker.app", "Contents", "MacOS", "rustright-broker")
BARE_BROKER = "rustright-broker"
CLIENT = "rustright"


def say(message):
    print(message, flush=True)


def warn(message):
    print(f"WARNING: {message}", flush=True)


def fail(message, code=2):
    print(f"error: {message}", file=sys.stderr, flush=True)
    sys.exit(code)


def under(path, root):
    return path == root or path.startswith(root + os.sep)


def check_disposable(path):
    """Return the absolute path if it is inside a rehearsal prefix and outside both live roots."""
    absolute = os.path.abspath(path)
    in_private = absolute.startswith(PRIVATE_PREFIX) and len(absolute) > len(PRIVATE_PREFIX)
    in_side = absolute.startswith(SIDE_PARENT + os.sep) and len(absolute) > len(SIDE_PARENT) + 1
    if not (in_private or in_side):
        fail(f"refusing to touch {absolute}: outside the rehearsal prefixes")
    resolved = os.path.realpath(absolute)
    for live in LIVE_ROOTS:
        if under(absolute, live) or under(resolved, os.path.realpath(live)):
            fail(f"refusing to touch {absolute}: inside a live root")
    return absolute


def resolve_candidate(runtime_dir):
    candidate = os.path.abspath(runtime_dir)
    if not os.path.isdir(candidate):
        fail(f"candidate runtime directory not found: {candidate}")
    bundle = os.path.join(candidate, BUNDLE_BROKER)
    broker = bundle if os.path.isfile(bundle) else os.path.join(candidate, BARE_BROKER)
    client = os.path.join(candidate, CLIENT)
    for label, path in (("broker", broker), ("client", client)):
        if not (os.path.isfile(path) and os.access(path, os.X_OK)):
            fail(f"candidate {label} missing or not executable: {path}")
    if not os.path.isfile(os.path.join(candidate, RUNTIME_MANIFEST)):
        fail(f"candidate has no {RUNTIME_MANIFEST}: {candidate}")
    return broker, client


def make_private(state):
    path = check_disposable(f"{PRIVATE_PREFIX}{os.getpid()}")
    if os.path.lexists(path):
        fail(f"{path} already exists; remove it first")
    os.mkdir(path, 0o700)
    state["private"] = path
    os.chmod(path, 0o700)
    tmp = os.path.join(path, "tmp")
    os.mkdir(tmp, 0o700)
    os.chmod(tmp, 0o700)
    return path


def make_side(state):
    os.makedirs(SIDE_PARENT, exist_ok=True)
    name = f"{datetime.now().strftime('%Y%m%dT%H%M%S')}-{os.getpid()}"
    path = check_disposable(os.path.join(SIDE_PARENT, name))
    if os.path.lexists(path):
        fail(f"{path} already exists; rerun")
    os.mkdir(path, 0o700)
    state["side"] = path
    build = os.path.join(path, "build-control")
    os.mkdir(build, 0o700)
    os.mkdir(os.path.join(path, "receipts"), 0o700)
    return path


def scrub_state(src, dst, stats):
    """Copies a workspace state file with every process reference removed.

    Recovery reaps (signals) the process tree named by `active`, by each resident and by each
    unreaped-writer pin. Those are real builds of the live broker, so a copy must never carry them.
    A state file that cannot be parsed is not copied at all.
    """
    try:
        with open(src, "r", encoding="utf-8") as handle:
            state = json.load(handle)
    except (OSError, ValueError):
        stats["skipped"] += 1
        warn(f"skipped unreadable state file {src}")
        return
    if not isinstance(state, dict):
        stats["skipped"] += 1
        return
    scrubbed = 0
    if state.get("active") is not None:
        state["active"] = None
        scrubbed += 1
    for field in ("residents", "pins"):
        if state.get(field):
            state[field] = [] if isinstance(state[field], list) else {}
            scrubbed += 1
    stats["scrubbed"] = stats.get("scrubbed", 0) + (1 if scrubbed else 0)
    with open(dst, "w", encoding="utf-8") as handle:
        json.dump(state, handle)
    os.chmod(dst, 0o600)


def copy_workspaces(src, dst, stats):
    if not os.path.isdir(src):
        warn(f"live ws directory not found: {src}")
        return
    os.makedirs(dst, mode=0o700, exist_ok=True)
    with os.scandir(src) as keys:
        for key in keys:
            if not key.is_dir(follow_symlinks=False):
                continue
            key_dst = None
            with os.scandir(key.path) as entries:
                for entry in entries:
                    if not entry.is_file(follow_symlinks=False):
                        continue
                    if entry.name.startswith(".") and "rktmp" in entry.name:
                        stats["skipped"] += 1
                        continue
                    size = entry.stat(follow_symlinks=False).st_size
                    if size > RECORD_FILE_CAP:
                        stats["skipped"] += 1
                        warn(f"skipped oversized record {key.name}/{entry.name} ({size} bytes)")
                        continue
                    if key_dst is None:
                        key_dst = os.path.join(dst, key.name)
                        os.makedirs(key_dst, mode=0o700, exist_ok=True)
                        stats["keys"] += 1
                    target = os.path.join(key_dst, entry.name)
                    if entry.name == "state.json":
                        scrub_state(entry.path, target, stats)
                    else:
                        shutil.copy2(entry.path, target)
                    stats["files"] += 1
                    stats["bytes"] += size


def snapshot_sqlite(src, dst):
    """Snapshot a live SQLite file without writing into the live directory.

    The main file and its -wal sidecar are copied into the side root first; the copy is then
    backed up, so the live directory is only read.
    """
    staged = dst + ".staged"
    shutil.copy2(src, staged)
    if os.path.exists(src + "-wal"):
        shutil.copy2(src + "-wal", staged + "-wal")
    try:
        source = sqlite3.connect(staged)
        target = sqlite3.connect(dst)
        try:
            source.backup(target)
        finally:
            target.close()
            source.close()
    except sqlite3.Error as error:
        warn(f"sqlite backup of {os.path.basename(src)} failed ({error}); keeping the raw copy")
        shutil.copy2(staged, dst)
    finally:
        for extra in (staged, staged + "-wal", staged + "-shm"):
            if os.path.exists(extra):
                os.remove(extra)
    os.chmod(dst, 0o600)


def copy_state(src, dst, stats):
    if not os.path.isdir(src):
        say("state/: absent in live root; nothing copied")
        return
    names = [name for name in os.listdir(src) if os.path.isfile(os.path.join(src, name)) and not os.path.islink(os.path.join(src, name))]
    total = sum(os.lstat(os.path.join(src, name)).st_size for name in names)
    if total > STATE_CAP:
        warn(f"state/ is {total} bytes, over the {STATE_CAP} byte cap; not copied")
        return
    os.makedirs(dst, mode=0o700, exist_ok=True)
    for name in sorted(names):
        path = os.path.join(src, name)
        if "lock" in name or name.endswith(("-wal", "-shm", "-journal")):
            say(f"state/{name}: not copied (lock or sidecar file)")
            continue
        target = os.path.join(dst, name)
        if name.endswith((".sqlite", ".sqlite3", ".db")):
            snapshot_sqlite(path, target)
        else:
            shutil.copy2(path, target)
        stats["bytes"] += os.path.getsize(target)
        stats["files"] += 1


def copy_live_records(side, skip_state):
    stats = {"keys": 0, "files": 0, "bytes": 0, "skipped": 0}
    if not os.path.isdir(LIVE_BUILD):
        warn(f"live build-control directory not found at {LIVE_BUILD}; the candidate starts empty")
        return stats
    if os.path.lexists(os.path.join(LIVE_BUILD, "active")) or os.path.lexists(os.path.join(LIVE_BUILD, "global", "active")):
        say("active index: not copied. It holds live in-flight job records, and recovery reads them.")
    if skip_state:
        say("--no-copy-state: starting with empty ws/ and state/")
        return stats
    build = os.path.join(side, "build-control")
    started = time.monotonic()
    copy_workspaces(os.path.join(LIVE_BUILD, "ws"), os.path.join(build, "ws"), stats)
    say("state/: not copied. It can name live processes, and a rehearsal must never be able to reap them.")
    elapsed = time.monotonic() - started
    say(f"copy: {stats['keys']} keys, {stats['files']} files, {stats['bytes']} bytes, {stats['skipped']} skipped, {elapsed:.1f}s")
    return stats


def load_live_config():
    try:
        with open(LIVE_CONFIG, encoding="utf-8") as handle:
            return json.load(handle)
    except (OSError, ValueError) as error:
        fail(f"cannot read live config {LIVE_CONFIG}: {error}")


def derive_config(live, side, private, socket_path):
    config = copy.deepcopy(live)
    config["unixSocket"] = socket_path
    broker = config.get("broker")
    if not isinstance(broker, dict):
        fail("live config has no broker section")
    external = broker.get("externalRoot")
    if not isinstance(external, dict):
        fail("live config has no broker.externalRoot")
    external["path"] = side
    broker["controlRoot"] = private
    broker["stateFile"] = os.path.join(private, "state.json")
    broker["activationFencePath"] = os.path.join(private, "activation-fence.json")
    broker["receiptsDir"] = os.path.join(side, "receipts")
    broker["tempRoot"] = os.path.join(private, "tmp")
    # A migrated live config names RightKit's gate root (where snapshots are); the rehearsal's own side root stands in for it, so no live path stays.
    if "gateRoot" in broker:
        broker["gateRoot"] = side
    return config


def find_live_refs(node, path="$"):
    hits = []
    if isinstance(node, dict):
        for key, value in node.items():
            hits.extend(find_live_refs(value, f"{path}.{key}"))
    elif isinstance(node, list):
        for index, value in enumerate(node):
            hits.extend(find_live_refs(value, f"{path}[{index}]"))
    elif isinstance(node, str) and node.startswith(LIVE_ROOTS):
        hits.append((path, node))
    return hits


def write_config(config, path):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(config, handle, indent=2)
        handle.write("\n")
    os.chmod(path, 0o600)


def rehearsal_env(side, socket_path=None, runtime_dir=None):
    env = dict(os.environ)
    if runtime_dir:
        # The candidate resolves `rustright` (and any shim beside it) from its own runtime first, so the commands a gate
        # runs inside admission never reach the live client.
        env["PATH"] = runtime_dir + (os.pathsep + env["PATH"] if env.get("PATH") else "")
    env["RUSTRIGHT_DATA_ROOT"] = side
    env["RUSTRIGHT_MANAGED_ROOT"] = side
    env["RUSTRIGHT_EXTERNAL_ROOT"] = side
    env.pop("RUSTRIGHT_BUILD_BROKER_SOCKET", None)
    if socket_path:
        env["RUSTRIGHT_BUILD_BROKER_SOCKET"] = socket_path
    return env


def tail(path, count):
    try:
        with open(path, "rb") as handle:
            lines = handle.read().decode("utf-8", "replace").splitlines()[-count:]
    except OSError as error:
        say(f"cannot read {path}: {error}")
        return
    for line in lines:
        say(f"  | {line}")


def parse_list(text):
    if not text:
        return None
    for line in reversed(text.splitlines()):
        line = line.strip()
        if line.startswith("{"):
            try:
                return json.loads(line)
            except ValueError:
                return None
    return None


def is_ready(doc):
    if not isinstance(doc, dict) or doc.get("type", "LIST") != "LIST" or doc.get("unavailable") is True:
        return False
    broker = doc.get("broker")
    if isinstance(broker, dict):
        return broker.get("phase") == "READY"
    return True


def run_client(client, args, env, timeout):
    try:
        return subprocess.run([client, *args], cwd=os.path.dirname(client), env=env, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return None


def print_counts(client, env):
    result = run_client(client, ["list"], env, LIST_TIMEOUT_S)
    doc = parse_list(result.stdout if result else "")
    if not doc:
        say("final list: no parseable LIST line")
        return
    inflight = doc.get("inFlight") or []
    recent = doc.get("recent") or []
    owners = doc.get("owners")
    owner_count = len(owners) if isinstance(owners, (list, dict)) else "n/a"
    say(f"final list: inFlight={len(inflight)} recent={len(recent)} owners={owner_count}")


def submit_trivial_job(client, env):
    try:
        result = subprocess.run(
            [client, "cargo", "--version"],
            cwd=WORKSPACE,
            env=env,
            capture_output=True,
            text=True,
            timeout=JOB_TIMEOUT_S,
        )
    except subprocess.TimeoutExpired:
        say(f"job: timed out after {JOB_TIMEOUT_S} s")
        return -1
    lines = [line for line in (result.stdout + result.stderr).splitlines() if line.strip()]
    last = lines[-1] if lines else "(no output)"
    say(f"job: exit={result.returncode} last line: {last}")
    return result.returncode


def stop_broker(proc, stderr_log, result=None):
    # The broker has no shutdown request on its socket; SIGTERM is its only graceful stop.
    t0 = time.monotonic()
    proc.send_signal(signal.SIGTERM)
    try:
        proc.wait(timeout=STOP_WAIT_S)
        clean = proc.returncode == 0
    except subprocess.TimeoutExpired:
        say(f"broker did not exit within {STOP_WAIT_S} s of SIGTERM; sending SIGKILL")
        proc.kill()
        proc.wait()
        clean = False
    stop_ms = int((time.monotonic() - t0) * 1000)
    if result is not None:
        result["stopMs"] = stop_ms
    say(f"broker stopped: exit={proc.returncode} clean={clean} stopMs={stop_ms}")
    if not clean:
        say(f"last {TAIL_LINES} lines of {stderr_log}:")
        tail(stderr_log, TAIL_LINES)
    return clean


def rehearse(args, state):
    result = state["result"]
    broker_exe, client = resolve_candidate(args.candidate)
    say(f"candidate broker: {broker_exe}")
    say(f"candidate client: {client}")
    live = load_live_config()

    private = make_private(state)
    side = make_side(state)
    socket_path = os.path.join(private, "broker.sock")
    if len(os.fsencode(socket_path)) >= UNIX_SOCKET_LIMIT:
        fail(f"socket path is {len(os.fsencode(socket_path))} bytes; the limit is {UNIX_SOCKET_LIMIT}")
    say(f"private control root: {private}")
    say(f"side data root: {side}")
    if os.path.isdir(LIVE_DATA) and os.stat(LIVE_DATA).st_dev != os.stat(side).st_dev:
        warn("side data root is not on the same volume as the live data; filesystem behaviour may differ")

    stats = copy_live_records(side, args.no_copy_state)
    result["keysCopied"] = stats["keys"]

    config = derive_config(live, side, private, socket_path)
    for path, value in find_live_refs(config):
        warn(f"derived config still references a live path at {path}: {value}")
    config_path = os.path.join(private, "config.json")
    write_config(config, config_path)

    stderr_log = os.path.join(private, "broker.stderr.log")
    state["stderr_log"] = stderr_log
    out_fd = os.open(os.path.join(private, "broker.stdout.log"), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    err_fd = os.open(stderr_log, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    state["out"] = os.fdopen(out_fd, "wb")
    state["err"] = os.fdopen(err_fd, "wb")
    env = rehearsal_env(side, runtime_dir=os.path.abspath(args.candidate))
    proc = subprocess.Popen(
        [broker_exe, config_path],
        stdin=subprocess.DEVNULL,
        stdout=state["out"],
        stderr=state["err"],
        env=env,
        cwd=private,
    )
    state["proc"] = proc
    t0 = time.monotonic()
    say(f"started candidate broker pid={proc.pid}; waiting for READY (timeout {args.timeout_s} s)")

    client_env = rehearsal_env(side, socket_path)
    listening_s = None
    ready_s = None
    last_progress = None
    deadline = t0 + args.timeout_s
    while True:
        if proc.poll() is not None:
            say(f"broker exited on its own with code {proc.returncode} before READY")
            tail(stderr_log, TAIL_LINES)
            break
        now = time.monotonic()
        if listening_s is None and os.path.exists(socket_path):
            listening_s = now - t0
            say(f"socket exists (time-to-listening {listening_s:.1f} s)")
        if listening_s is not None:
            probe = run_client(client, ["list"], client_env, LIST_TIMEOUT_S)
            doc = parse_list(probe.stdout if probe else "")
            if doc is not None:
                broker = doc.get("broker")
                if isinstance(broker, dict):
                    recovery = broker.get("recovery") or {}
                    progress = (broker.get("phase"), recovery.get("recovered"), recovery.get("total"), recovery.get("complete"))
                    if progress != last_progress:
                        say(
                            f"  t+{now - t0:.0f}s phase={progress[0]} recovered={progress[1]}/{progress[2]} complete={progress[3]}"
                        )
                        last_progress = progress
                if is_ready(doc):
                    ready_s = time.monotonic() - t0
                    say(f"READY after {ready_s:.1f} s")
                    break
        if now >= deadline:
            say(f"timed out after {args.timeout_s} s without READY")
            break
        time.sleep(POLL_S)

    if ready_s is not None:
        result["ready"] = True
        result["timeToReadyS"] = round(ready_s, 1)
        print_counts(client, client_env)
        result["jobExit"] = submit_trivial_job(client, client_env)

    if proc.poll() is None:
        result["cleanStop"] = stop_broker(proc, stderr_log, result)
    else:
        say(f"broker was already gone (exit {proc.returncode}); not a clean stop")
        result["cleanStop"] = False
    state["proc"] = None


def teardown(state, keep):
    proc = state.get("proc")
    if proc is not None and proc.poll() is None:
        state["result"]["cleanStop"] = stop_broker(proc, state.get("stderr_log", ""), state["result"])
        state["proc"] = None
    for key in ("out", "err"):
        handle = state.get(key)
        if handle is not None:
            handle.close()
    if keep:
        for key in ("private", "side"):
            if state.get(key):
                say(f"kept {state[key]}")
        return
    for key in ("private", "side"):
        path = state.get(key)
        if path:
            safe = check_disposable(path)
            shutil.rmtree(safe)
            say(f"removed {safe}")


def main():
    parser = argparse.ArgumentParser(description="Rehearse a candidate RustRight build broker on a side endpoint and data root.")
    parser.add_argument("--candidate", required=True, help="candidate runtime directory (contains rustright and the broker)")
    parser.add_argument("--keep", action="store_true", help="keep the side roots after the run")
    parser.add_argument("--timeout-s", type=int, default=1800, help="readiness timeout in seconds (default 1800)")
    parser.add_argument("--no-copy-state", action="store_true", help="start with empty ws/ and state/")
    args = parser.parse_args()

    state = {
        "private": None,
        "side": None,
        "proc": None,
        "out": None,
        "err": None,
        "stderr_log": None,
        "result": {"ready": False, "timeToReadyS": None, "keysCopied": 0, "jobExit": None, "cleanStop": False, "stopMs": None},
    }
    try:
        rehearse(args, state)
    except KeyboardInterrupt:
        say("interrupted")
    finally:
        teardown(state, args.keep)

    result = state["result"]
    summary = {
        "ready": bool(result["ready"]),
        "timeToReadyS": result["timeToReadyS"],
        "keysCopied": result["keysCopied"],
        "jobExit": result["jobExit"],
        "cleanStop": bool(result["cleanStop"]),
        "stopMs": result.get("stopMs"),
    }
    say(json.dumps(summary))
    ok = summary["ready"] and summary["jobExit"] == 0 and summary["cleanStop"]
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
