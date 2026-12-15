"""Observe the actual job tree. No assumption that PID disappearance proves cleanup."""
import ctypes
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import time

WINDOWS = os.name == "nt"


def lock(file):
    if WINDOWS:
        import msvcrt
        msvcrt.locking(file.fileno(), msvcrt.LK_NBLCK, 1)
    else:
        import fcntl
        fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)


def occupied(root):
    with (root / "lease").open("r+b") as file:
        try:
            lock(file)
        except (BlockingIOError, PermissionError):
            return True
    return False


def identity():
    info = dict(pid=os.getpid(), parent=os.getppid())
    if WINDOWS:
        kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        member = ctypes.c_int()
        if not kernel.IsProcessInJob(ctypes.c_void_p(-1), None, ctypes.byref(member)):
            raise ctypes.WinError(ctypes.get_last_error())
        info["job_object"] = bool(member.value)
    else:
        info.update(group=os.getpgrp(), session=os.getsid(0))
    return info


def publish(root, name, value):
    path = root / (name + ".tmp")
    path.write_text(json.dumps(value), encoding="utf-8")
    path.replace(root / name)


def worker(root, role):
    if role == "leaf":
        with (root / "lease").open("r+b") as file:
            lock(file)
            # The file is locked by this exact process, including across wait.
            publish(root, "leaf.json", identity())
            until = time.monotonic() + 90
            while time.monotonic() < until and not (root / "stop").exists():
                time.sleep(.03)
            publish(root, "voluntary.json", identity())
        return 0
    argv = [sys.executable, str(Path(__file__).resolve()), str(root), "leaf"]
    details = identity()
    options = {}
    if role == "escape":
        if WINDOWS:
            # Alternate to gate's cmd.exe. The gate's job must refuse breakaway.
            argv = ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                    "& $env:SSOT_PY $env:SSOT_SOURCE $env:SSOT_DIR leaf"]
            options["env"] = dict(os.environ, SSOT_PY=sys.executable, SSOT_SOURCE=str(Path(__file__).resolve()), SSOT_DIR=str(root))
            try:
                other = subprocess.Popen(argv, creationflags=0x01000000 | subprocess.CREATE_NO_WINDOW, **options)
            except OSError as exc:
                if exc.winerror != 5:
                    raise
                details["breakaway_refused"] = exc.winerror
                options["creationflags"] = subprocess.CREATE_NEW_PROCESS_GROUP | subprocess.CREATE_NO_WINDOW
            else:
                details["breakaway_refused"] = False
                details["alternate"] = other.pid
                publish(root, "parent.json", details)
                return other.wait(timeout=95)
        else:
            argv = ["/bin/bash", "--noprofile", "--norc", "-c", 'exec "$@"', "shell", *argv]
            options["start_new_session"] = True
    elif WINDOWS:
        options["creationflags"] = subprocess.CREATE_NO_WINDOW
    child = subprocess.Popen(argv, **options)
    details["alternate"] = child.pid
    publish(root, "parent.json", details)
    until = time.monotonic() + 60
    while time.monotonic() < until and not (root / "finish").exists():
        if child.poll() is not None:
            raise RuntimeError("Owned child exited before the release barrier")
        time.sleep(.03)
    if role == "failure":
        print("required controlled process failure", flush=True)
        return 31
    return 0


def snapshot(directory):
    return {p.name:[hashlib.sha256(p.read_bytes()).hexdigest(), p.stat().st_mtime_ns]
            for p in directory.iterdir() if p.is_file()}


def prepared(path):
    path.mkdir()
    (path / "lease").write_bytes(b"1")
    return path


def observe(run, H):
    from harness import require, quoted
    r = H(run, "native-child-ownership")
    other = prepared(r.root / "other-owner")
    private = other / "protected"
    private.mkdir()
    (private / "data").write_bytes(secrets.token_bytes(64))
    original = snapshot(private)
    monitor = subprocess.Popen([sys.executable, str(Path(__file__).resolve()), str(other), "leaf"],
                               creationflags=subprocess.CREATE_NO_WINDOW if WINDOWS else 0)
    fixtures = []
    try:
        r.wait_file(other / "leaf.json")
        r.write("work.txt", "start")
        r.config()
        r.commit("separate QA home")
        r.start_services()
        def exercise(mode):
            root = prepared(r.root / mode)
            fixtures.append(root)
            cmd = quoted([sys.executable, str(Path(__file__).resolve()), str(root), mode])
            r.write("work.txt", mode)
            r.config([dict(id="native", kind="node", dir=".", reads=["work.txt"],
                           b=[r.producer("build-"+mode, "work.txt", "work.data")],
                           tests=[dict(cmd=cmd, reads=["work.txt"])])])
            commit = r.commit("launch native child " + mode)
            answer = r.run_request("native")
            require(answer.code == 0 and len(answer.value["jobs"]) == 1, answer.text)
            job = answer.value["jobs"][0]["job"]
            for name in ["leaf.json", "parent.json"]:
                r.wait_file(root / name)
            parent, leaf = (json.loads((root / name).read_bytes()) for name in ("parent.json","leaf.json"))
            require(occupied(root) and occupied(other) and monitor.poll() is None and monitor.pid != leaf["pid"],
                    "Expected two independently locked live processes")
            if WINDOWS:
                require(parent["job_object"] and leaf["job_object"], "Windows job containment absent")
                if mode == "escape":
                    require(parent.get("breakaway_refused") == 5, "A detached process left its Job Object")
            else:
                require(parent["pid"] == leaf["parent"] and leaf["pid"] == parent["alternate"],
                        "The expected owned descendant was not running")
                if mode == "escape":
                    require(leaf["session"] == leaf["group"] == leaf["pid"] != parent["session"],
                            "The alternate shell did not actually create a separate session")
                else:
                    require(parent["group"] == leaf["group"] == leaf["session"], "Wrong process group")
            if mode in ("success", "failure"):
                (root / "finish").touch()
                wait = r.call("wait", job, "--timeout", "25")
                require((wait.code == 0) == (mode == "success"), wait.text)
            else:
                cancelled = r.call("cancel", job)
                require(cancelled.code == 0, cancelled.text)
            end = r.call("status", job, "--json")
            expected = {"success":"pass", "failure":"fail"}.get(mode, "cancelled")
            require(end.value.get("status") == expected, "Incorrect terminal state " + end.text)
            if mode == "failure":
                require(any("required controlled process failure" in log.read_text(errors="replace")
                            for log in r.home.rglob("*.log")), "Failure was not caused by the requested fault")
            due = time.monotonic() + 2
            while occupied(root) and time.monotonic() < due:
                time.sleep(.02)
            proof = dict(job=job, commit=commit, mode=mode, parent=parent, child=leaf,
                         actual=end.value["status"], child_held_lock_before=True,
                         child_held_lock_after=occupied(root), child_exited_voluntarily=(root/"voluntary.json").exists(),
                         protected_before=original, protected_after=snapshot(private),
                         unrelated_pid=monitor.pid, unrelated_live=monitor.poll() is None and occupied(other))
            publish(root, "observation.json", proof)
            r.current_evidence.extend((root / name).relative_to(run.root).as_posix()
                                      for name in ("observation.json","parent.json","leaf.json"))
            require(proof["unrelated_live"] and proof["protected_before"] == proof["protected_after"],
                    "Unrelated process or protected QA data changed")
            require(not proof["child_held_lock_after"] and not proof["child_exited_voluntarily"],
                    "Owned child remained alive after job " + job + " reached " + expected)
            return proof
        with r.case("owned-child", "positive") as evidence:
            evidence["transitions"] = [exercise(mode) for mode in ("success", "failure", "cancel")]
        with r.case("owned-child", "negative") as evidence:
            evidence["alternate_shell"] = exercise("escape")
    finally:
        for root in fixtures + [other]:
            (root / "stop").touch()
            (root / "finish").touch()
        monitor.wait(timeout=5)
        r.close()


if __name__ == "__main__":
    raise SystemExit(worker(Path(sys.argv[1]), sys.argv[2]))
