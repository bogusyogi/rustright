"""Transient unreadability in the gate's native running-process inventory."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
import time

from harness import require


@contextmanager
def unreadable(marker):
    # A Windows byte-range lock makes a real second reader fail, without
    # replacing the live record, changing permissions or touching the runner.
    if os.name == "nt":
        import msvcrt
        with marker.open("r+b", buffering=0) as handle:
            msvcrt.locking(handle.fileno(), msvcrt.LK_NBLCK, 1)
            try:
                yield "deny-read-lock"
            finally:
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_UNLCK, 1)
    else:
        # Unix permits ordinary reads through an advisory lock. Model a
        # truncated write with an atomic file swap in our disposable home.
        original = marker.with_suffix(".original")
        truncated = marker.with_suffix(".partial")
        os.link(marker, original)
        truncated.write_bytes(b'{"id":')
        os.replace(truncated, marker)
        try:
            yield "truncated-record"
        finally:
            os.replace(original, marker)


def observe_inventory(run, rig):
    r = rig(run, "owner-record")
    ready, release = [r.root / x for x in ("ready","release")]
    try:
        r.write("input.txt", "first")
        r.config([dict(id="owner", kind="node", dir=".", reads=["input.txt"],
                       b=[dict(cmd=r.command("hold","guard",ready,release), reads=["input.txt"]),
                          r.producer("after-read","input.txt","proof")])])
        r.commit("Owner inventory and live process")
        r.start_services()
        for polarity in ("positive","negative"):
            with r.case("owner-record",polarity) as detail:
                ready.unlink(missing_ok=True)
                release.unlink(missing_ok=True)
                before = r.count("guard")
                r.write("input.txt",polarity)
                r.commit("Live job with " + polarity + " observation")
                request = r.run_request("owner")
                require(request.code == 0 and len(request.value["jobs"]) == 1, request.text)
                job = request.value["jobs"][0]["job"]
                r.wait_file(ready)
                marker = r.home / "state" / "running" / (job+".json")
                deadline = time.monotonic() + 10
                while True:
                    original = marker.read_bytes()
                    state = json.loads(original)
                    if state.get("step_pid") or time.monotonic() >= deadline:
                        break
                    time.sleep(.02)
                worker = int(ready.read_text())
                require(state["id"] == job and state["step_pid"] > 1 and state["runner_pid"] > 1 and worker > 1,
                        "No identified live owner")
                def owner():
                    status = r.call("status","--json")
                    require(status.code == 0 and not status.value["queued"], status.text)
                    entry, = status.value["running"]
                    require(entry["id"] == job, "Lost original job")
                    return entry
                def challenge():
                    duplicate = r.run_request("owner")
                    require(duplicate.code != 0 and duplicate.value.get("status") == "busy"
                            and job in duplicate.text and not duplicate.value.get("jobs"),
                            "Duplicate admitted during live ownership: " + duplicate.text)
                require(owner() == state, "Initial process inventory differs from the marker")
                fault = None
                if polarity == "negative":
                    with unreadable(marker) as fault:
                        require(owner().get("_unreadable") is True, "No actual observation failure")
                        challenge()
                        # Allow the broker's independent settle loop to observe
                        # the same locked owner; the unreadable marker must stay.
                        time.sleep(.35)
                        require(owner().get("_unreadable") is True, "Record abandoned while runner was live")
                else:
                    challenge()
                require(marker.read_bytes() == original and owner() == state and r.count("guard") == before + 1,
                        "Observation recovery lost or duplicated the owner")
                release.touch()
                r.wait_jobs(job)
                output = Path(r.events("after-read","product")[-1]["path"])
                require(output.read_text() == polarity, "First job did not complete its product")
                r.write("input.txt", "successor " + polarity)
                next_commit = r.commit("Admission after the running record recovered")
                successor = r.run_request("owner")
                require(successor.code == 0 and len(successor.value["jobs"]) == 1, successor.text)
                next_id = successor.value["jobs"][0]["job"]
                r.wait_jobs(next_id)
                require(next_id != job and output.read_text() == "successor " + polarity
                        and r.count("guard") == before + 2, "Genuine successor did not execute exactly once")
                detail["observed"] = dict(owner=job, worker=worker, runner=state["runner_pid"], fault=fault,
                                          successor=next_id, commit=next_commit, output=output.read_text())
    finally:
        release.touch()
        r.close()
