#!/usr/bin/env python3
"""Independent fixture work. This is NOT a mock gate or a Rust compiler.

The real candidate launches this program. Its append-only witness provides a
second oracle for effects, ordering, bytes and process identity. Every file and
process it creates is owned by the acceptance run.
"""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time


def emit(kind, label, **extra):
    row = dict(kind=kind, label=label, time_ns=time.time_ns(), mono_ns=time.monotonic_ns(),
               pid=os.getpid(), ppid=os.getppid(),
               commit=os.getenv("GATE_COMMIT", ""),
               target=os.getenv("GATE_TARGET_DIR", ""),
               build=os.getenv("CARGO_BUILD_BUILD_DIR", ""),
               lease=os.getenv("GATE_LEASE", ""), **extra)
    raw = (json.dumps(row, sort_keys=True) + "\n").encode()
    # The pinned standard intentionally does not inherit app-supplied env.
    # Its owned script location supplies the same external witness path.
    ledger = os.environ.get("ACCEPTANCE_LEDGER") or str(Path(__file__).with_name("workload.jsonl"))
    fd = os.open(ledger, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, raw)
    finally:
        os.close(fd)


def write(path, raw):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(path.name + ".writing-" + str(os.getpid()))
    tmp.write_bytes(raw)
    os.replace(tmp, path)


def main():
    op, label, *args = sys.argv[1:]
    emit("start", label, operation=op)
    if op in ("standard", "check", "test"):
        text = Path(args[0]).read_text() if args else "PASS"
        if text.startswith("BAD"):
            emit("refused", label, reason="fixture-policy-rejected")
            print("fixture-policy-rejected: " + label, file=sys.stderr)
            return 17
        if text.startswith("FAIL"):
            emit("failed", label, reason="fixture-assertion-failed")
            print("fixture-assertion-failed: " + label, file=sys.stderr)
            return 19
    elif op in ("build", "bundle"):
        raw = Path(args[0]).read_bytes()
        if raw.startswith(b"FAIL"):
            emit("failed", label, reason="fixture-producer-failed")
            print("fixture-producer-failed: " + label, file=sys.stderr)
            return 23
        target = os.environ.get("GATE_TARGET_DIR") or os.environ.get("CARGO_TARGET_DIR")
        if not target:
            raise RuntimeError("declared producer received no output directory")
        for rel in args[2:]:
            raw += (Path(target) / rel).read_bytes()
        dest = Path(target) / args[1]
        write(dest, raw)
        emit("product", label, path=str(dest), sha256=hashlib.sha256(raw).hexdigest())
    elif op in ("hold", "child"):
        ready, release = map(Path, args[:2])
        if op == "child":
            child = subprocess.Popen([sys.executable, __file__, "hold", label + "-child", str(ready), str(release)])
            write(str(ready) + ".pid", str(child.pid).encode())
            emit("child", label, child_pid=child.pid)
            code = child.wait()
            emit("end", label, child_exit=code)
            return code
        write(ready, str(os.getpid()).encode())
        deadline = time.monotonic() + 120
        while not release.exists():
            if time.monotonic() > deadline:
                raise TimeoutError("owned fixture hold deadline")
            write(str(ready) + ".heartbeat", str(time.time_ns()).encode())
            time.sleep(0.025)
    elif op == "authorize":
        child = subprocess.run([args[0], "authorize", "--operation", "compile"], capture_output=True, text=True)
        emit("authority", label, code=child.returncode, stdout=child.stdout, stderr=child.stderr)
    elif op == "hidden-go":
        # A real compiler attempt behind a benign-looking preflight executable.
        # Deliberately swallow its failure; the gate must retain the refusal.
        child = subprocess.run([args[0], "build", "-o", args[1], "."], capture_output=True, text=True)
        emit("compiler-child", label, code=child.returncode, stdout=child.stdout, stderr=child.stderr)
    else:
        raise ValueError("unknown fixture operation " + op)
    emit("end", label)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        print(type(exc).__name__ + ": " + str(exc), file=sys.stderr)
        sys.exit(99)
