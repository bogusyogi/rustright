"""Run RightKit's Linux validation job with an init process for its descendants.

Some container PID 1 processes leave exited children as zombies indefinitely.
The real snapshot-lock test waits for an orphaned process group to disappear.
Adopt and reap exited orphans here, exactly as a native init would. Do not
change the production lock, the signal probes or any test expectations.
"""
import ctypes
import os
import signal
import subprocess
import sys


def run():
    if not sys.platform.startswith("linux"):
        raise RuntimeError("publish-preflight is the Linux CI job")
    libc = ctypes.CDLL(None, use_errno=True)
    pr_set_child_subreaper = 36
    if libc.prctl(pr_set_child_subreaper, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "cannot adopt the preflight's orphaned children")

    def deadline(*_):
        raise TimeoutError("publish-preflight exceeded its 20-minute workflow timeout")

    command = ["node", "scripts/ci/publish-preflight.mjs"]
    print("Running", *command, flush=True)
    process = subprocess.Popen(command, start_new_session=True)
    signal.signal(signal.SIGALRM, deadline)
    signal.alarm(1200)
    try:
        while True:
            pid, status = os.waitpid(-1, 0)
            if pid == process.pid:
                process.returncode = os.waitstatus_to_exitcode(status)
                return process.returncode
    except TimeoutError:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()
        raise
    finally:
        signal.alarm(0)


if __name__ == "__main__":
    sys.exit(run())
