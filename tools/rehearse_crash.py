#!/usr/bin/env python3
"""Crash rehearsal for the RustRight build broker on macOS: a broker killed while a job runs, then started again.

It answers one question on the real host with the real broker program: after the broker dies with a job still running, does the
restarted broker open again, and if it stays closed, which processes does it name as the reason?

It reuses tools/rehearse.py: the broker runs on a side endpoint and a side data root; the live broker, its control root and its data
are never written and never signalled. Steps:
  1. Start the candidate broker on private roots and wait for READY (as rehearse.py does).
  2. Make a throwaway crate with one git dependency served by a listener of this script on 127.0.0.1 that accepts the connection and
     never answers; submit `cargo fetch` for it through the side broker. The broker admits a fetch without the gate (a compile it does
     not), and the job stays running, blocked on that connection, for as long as the rehearsal needs. Nothing leaves this machine.
  3. When the job has connected, start one unrelated process of this account that leads its own session (it is a child of this
     script, never of the job), then SIGKILL the broker. The job's processes are left running, as after a crash.
  4. Start the broker again on the same private roots. For --watch-s seconds print what `list` reports (phase, recovery) and the
     admission entry of its health file whenever they change.
  5. Stop the unrelated process and watch again for --watch-s seconds.
  6. If the broker is still closed, restart it a second time (what an operator would do) and report that too. Then submit
     `cargo --version` and print its exit code and last line: a closed broker refuses it.
  7. Stop the broker it started, stop what is left of the throwaway job (only the processes that were below the side broker when it
     was killed), and remove everything it made unless --keep.
The last line is a JSON summary. Exit 0 means the broker opened again and ran the last job; 1 means it stayed closed or a step failed.

Usage:
  python3 tools/rehearse_crash.py --candidate <runtime dir> [--hold-s N] [--watch-s N] [--keep]
"""

import argparse
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rehearse  # noqa: E402

FIXTURE_PREFIX = "/Volumes/D/claude/tmp/rustright-crash-rehearsal-"


def say(message):
    rehearse.say(message)


class SilentListener:
    """Accepts connections on 127.0.0.1 and never answers, so a fetch from it stays blocked."""

    def __init__(self):
        self.server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.server.bind(("127.0.0.1", 0))
        self.server.listen(8)
        self.port = self.server.getsockname()[1]
        self.held = []
        self.connected = threading.Event()
        threading.Thread(target=self._accept, daemon=True).start()

    def _accept(self):
        while True:
            try:
                connection, _ = self.server.accept()
            except OSError:
                return
            self.held.append(connection)
            self.connected.set()

    def close(self):
        for connection in self.held:
            connection.close()
        self.server.close()


def make_fixture(port, hold_s):
    root = f"{FIXTURE_PREFIX}{os.getpid()}"
    if os.path.lexists(root):
        rehearse.fail(f"{root} already exists; remove it first")
    os.makedirs(os.path.join(root, "src"))
    os.makedirs(os.path.join(root, ".cargo"))
    with open(os.path.join(root, "Cargo.toml"), "w") as out:
        out.write(
            '[package]\nname = "crash-rehearsal-probe"\nversion = "0.0.0"\nedition = "2021"\n[workspace]\n'
            f'[dependencies]\nheld = {{ git = "http://127.0.0.1:{port}/held.git" }}\n'
        )
    with open(os.path.join(root, ".cargo", "config.toml"), "w") as out:
        out.write(f"[http]\ntimeout = {int(hold_s)}\n[net]\nretry = 0\ngit-fetch-with-cli = false\n")
    with open(os.path.join(root, "src", "lib.rs"), "w") as out:
        out.write("pub fn probe() {}\n")
    return root


def remove_fixture(root):
    if root and root.startswith(FIXTURE_PREFIX) and os.path.isdir(root):
        shutil.rmtree(root)
        say(f"removed {root}")


def start_broker(broker_exe, config_path, private, env, state, label):
    out = open(os.path.join(private, f"broker.{label}.stdout.log"), "wb")
    err_path = os.path.join(private, f"broker.{label}.stderr.log")
    err = open(err_path, "wb")
    proc = subprocess.Popen([broker_exe, config_path], stdin=subprocess.DEVNULL, stdout=out, stderr=err, env=env, cwd=private)
    state["proc"] = proc
    state["stderr_log"] = err_path
    state.setdefault("handles", []).extend([out, err])
    return proc


def read_list(client, env):
    probe = rehearse.run_client(client, ["list"], env, rehearse.LIST_TIMEOUT_S)
    return rehearse.parse_list(probe.stdout if probe else "")


def read_health(private):
    try:
        with open(os.path.join(private, "health.json")) as handle:
            return json.load(handle)
    except (OSError, ValueError):
        return None


def wait_ready(client, env, proc, socket_path, timeout_s):
    started = time.monotonic()
    while time.monotonic() - started < timeout_s:
        if proc.poll() is not None:
            return None
        if os.path.exists(socket_path):
            doc = read_list(client, env)
            if doc is not None and rehearse.is_ready(doc):
                return time.monotonic() - started
        time.sleep(rehearse.POLL_S)
    return None


def picture(client, env, private):
    """What the broker says about itself now: (phase, recovery, in flight, admission)."""
    doc = read_list(client, env) or {}
    broker = doc.get("broker") if isinstance(doc.get("broker"), dict) else {}
    health = read_health(private) or {}
    in_flight = doc.get("inFlight")
    return {
        "phase": broker.get("phase"),
        "recovery": broker.get("recovery"),
        "inFlight": len(in_flight) if isinstance(in_flight, list) else in_flight,
        "admission": health.get("admission"),
    }


def watch(client, env, private, seconds, label):
    last = None
    seen = None
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        seen = picture(client, env, private)
        if seen != last:
            say(f"  {label}: {json.dumps(seen, sort_keys=True)}")
            last = seen
        time.sleep(rehearse.POLL_S)
    return seen


def command_of(pid):
    result = subprocess.run(["ps", "-p", str(pid), "-o", "etime=,command="], capture_output=True, text=True)
    return result.stdout.strip()[:160] or "gone"


def named_pids(seen):
    reason = ((seen or {}).get("admission") or {}).get("reason") or ""
    marker = "pids="
    if marker not in reason:
        return []
    listed = reason.split(marker, 1)[1].split(";")[0]
    return [int(part) for part in listed.replace("...", "").split(",") if part.strip().isdigit()]


def descendants(root):
    """The live processes below `root` now, by parent links."""
    result = subprocess.run(["ps", "-axo", "pid=,ppid="], capture_output=True, text=True)
    children = {}
    for line in result.stdout.splitlines():
        parts = line.split()
        if len(parts) == 2 and parts[0].isdigit() and parts[1].isdigit():
            children.setdefault(int(parts[1]), []).append(int(parts[0]))
    found, queue = [], [root]
    while queue:
        for child in children.get(queue.pop(), []):
            found.append(child)
            queue.append(child)
    return found


def alive(pids):
    return [pid for pid in pids if command_of(pid) != "gone"]


def broker_said(private, words, count):
    """The last `count` lines of the side broker's own logs that hold one of `words`."""
    lines = []
    for folder, _, files in os.walk(private):
        for name in files:
            if name.endswith((".ndjson", ".log")) and name != "job.log":
                try:
                    with open(os.path.join(folder, name), errors="replace") as handle:
                        lines.extend(line.strip() for line in handle if any(word in line for word in words))
                except OSError:
                    pass
    for line in lines[-count:]:
        say(f"  broker log: {line[:420]}")


def main():
    parser = argparse.ArgumentParser(description="Kill a side broker while a job runs, start it again, and report whether it opens.")
    parser.add_argument("--candidate", required=True, help="runtime directory (contains rustright and the broker)")
    parser.add_argument("--hold-s", type=int, default=900, help="how long the throwaway fetch may stay blocked before Cargo gives up (default 900)")
    parser.add_argument("--watch-s", type=int, default=75, help="how long each watch lasts (default 75: two of the broker's 30 s rechecks)")
    parser.add_argument("--keep", action="store_true", help="keep the side roots and the throwaway crate")
    args = parser.parse_args()

    state = {"private": None, "side": None, "proc": None, "out": None, "err": None, "stderr_log": None, "result": {"cleanStop": False, "stopMs": None}}
    summary = {"ready": False, "jobRunningAtKill": False, "jobProcessesLeftByKill": None, "restartReady": None, "afterRestart": None, "namedProcesses": [], "afterUnrelatedStopped": None, "afterSecondRestart": None, "lastJobExit": None}
    fixture = None
    listener = None
    job = None
    job_pids = []
    unrelated = None
    try:
        broker_exe, client = rehearse.resolve_candidate(args.candidate)
        live = rehearse.load_live_config()
        private = rehearse.make_private(state)
        side = rehearse.make_side(state)
        socket_path = os.path.join(private, "broker.sock")
        stats = rehearse.copy_live_records(side, True)
        say(f"private control root {private}; side data root {side}; workspace keys copied {stats['keys']}")
        config_path = os.path.join(private, "config.json")
        rehearse.write_config(rehearse.derive_config(live, side, private, socket_path), config_path)
        broker_env = rehearse.rehearsal_env(side, runtime_dir=os.path.abspath(args.candidate))
        client_env = rehearse.rehearsal_env(side, socket_path)

        first = start_broker(broker_exe, config_path, private, broker_env, state, "first")
        ready = wait_ready(client, client_env, first, socket_path, 300)
        if ready is None:
            rehearse.tail(state["stderr_log"], rehearse.TAIL_LINES)
            rehearse.fail("the side broker did not become READY")
        summary["ready"] = True
        say(f"side broker pid {first.pid} READY after {ready:.1f} s")

        listener = SilentListener()
        fixture = make_fixture(listener.port, args.hold_s)
        log = open(os.path.join(private, "job.log"), "wb")
        state["handles"].append(log)
        job = subprocess.Popen([client, "cargo", "fetch"], cwd=fixture, env=client_env, stdin=subprocess.DEVNULL, stdout=log, stderr=log)
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline and not listener.connected.is_set() and job.poll() is None:
            time.sleep(1)
        if not listener.connected.is_set():
            rehearse.tail(os.path.join(private, "job.log"), rehearse.TAIL_LINES)
            rehearse.fail("the throwaway fetch never connected, so no job was running")
        summary["jobRunningAtKill"] = True
        say(f"the job is running, blocked on its fetch; before the kill: {json.dumps(picture(client, client_env, private), sort_keys=True)}")

        unrelated = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(3600)"], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        say(f"unrelated session-leading process started: pid {unrelated.pid}")
        time.sleep(2)

        job_pids = descendants(first.pid)
        say("processes below the broker before the kill: " + "; ".join(f"{pid} {command_of(pid)}" for pid in job_pids))
        first.kill()
        first.wait()
        state["proc"] = None
        left = alive(job_pids)
        summary["jobProcessesLeftByKill"] = len(left)
        say(f"broker killed (SIGKILL); processes of the job still running: {len(left)}")

        second = start_broker(broker_exe, config_path, private, broker_env, state, "second")
        restart_ready = wait_ready(client, client_env, second, socket_path, 120)
        summary["restartReady"] = None if restart_ready is None else round(restart_ready, 1)
        say(f"restarted broker pid {second.pid}: " + ("READY after %.1f s" % restart_ready if restart_ready is not None else "not READY within 120 s"))
        seen = watch(client, client_env, private, args.watch_s, "after restart")
        summary["afterRestart"] = seen
        for pid in named_pids(seen):
            what = "the unrelated process this script started" if pid == unrelated.pid else command_of(pid)
            summary["namedProcesses"].append({"pid": pid, "what": what})
            say(f"  named as a possible leftover: pid {pid}: {what}")
        say(f"processes of the job still running after the restart: {len(alive(job_pids))}")
        broker_said(private, ("REAP", "RECOVER", "PREDECESSOR", "JOURNAL", "escape", "unreaped", "pending"), 14)

        unrelated.kill()
        unrelated.wait()
        say("unrelated process stopped")
        summary["afterUnrelatedStopped"] = watch(client, client_env, private, args.watch_s, "after the unrelated process stopped")

        still_closed = not ((summary["afterUnrelatedStopped"] or {}).get("admission") or {}).get("open")
        if still_closed:
            # What an operator would do next: a second restart. The old job's processes are gone by now.
            say("still closed: restarting the broker a second time")
            rehearse.stop_broker(second, state["stderr_log"], state["result"])
            third = start_broker(broker_exe, config_path, private, broker_env, state, "third")
            again = wait_ready(client, client_env, third, socket_path, 120)
            say(f"second restart, broker pid {third.pid}: " + ("READY after %.1f s" % again if again is not None else "not READY within 120 s"))
            summary["afterSecondRestart"] = watch(client, client_env, private, 20, "after the second restart")
            broker_said(private, ("REAP", "RECOVER", "PREDECESSOR", "JOURNAL", "escape", "unreaped", "pending"), 6)

        try:
            last = subprocess.run([client, "cargo", "--version"], cwd=rehearse.WORKSPACE, env=client_env, capture_output=True, text=True, timeout=120)
            lines = [line for line in (last.stdout + last.stderr).splitlines() if line.strip()]
            summary["lastJobExit"] = last.returncode
            say(f"last job: exit={last.returncode} last line: {lines[-1][:300] if lines else '(no output)'}")
        except subprocess.TimeoutExpired:
            summary["lastJobExit"] = -1
            say("last job: timed out after 120 s")
    except KeyboardInterrupt:
        say("interrupted")
    finally:
        if unrelated is not None and unrelated.poll() is None:
            unrelated.kill()
        if job is not None and job.poll() is None:
            job.kill()
        if listener is not None:
            listener.close()
        for pid in alive(job_pids):
            try:
                os.kill(pid, signal.SIGKILL)
            except OSError:
                pass
        for handle in state.get("handles", []):
            handle.close()
        rehearse.teardown(state, args.keep)
        if not args.keep:
            remove_fixture(fixture)

    say(json.dumps(summary, sort_keys=True))
    # Pass: the first restart opened the broker again by itself and the last job ran. A broker that needed a second restart is a failure.
    opened = isinstance(summary["afterUnrelatedStopped"], dict) and (summary["afterUnrelatedStopped"].get("admission") or {}).get("open") is True
    sys.exit(0 if opened and summary["lastJobExit"] == 0 else 1)


if __name__ == "__main__":
    main()
