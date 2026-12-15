"""A single failed lstart observation while an independently verified job is live."""
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import time
import subprocess
import sys

from harness import Blocked, require


def handoff(r, polarity, failure, ready, product):
    """Pause ownership publication and prove a dead runner cannot release the step."""
    pause, resume = r.root / "pause", r.root / "resume"
    for f in (ready, failure, resume):
        f.unlink(missing_ok=True)
    label = "handoff " + polarity
    r.write("input.txt", label)
    commit = r.commit(label)
    before = r.count("observed")
    pause.touch()
    try:
        reply = r.run_request("owner")
        require(reply.code == 0 and len(reply.value["jobs"]) == 1, reply.text)
        job = reply.value["jobs"][0]["job"]
        r.wait_file(failure)
        pending = int(failure.read_text())
        state = json.loads((r.home / "state" / "running" / (job + ".json")).read_bytes())
        runner = state["runner_pid"]
        require(runner > 1 and state["id"] == job and state["commit"] == commit and
                os.getpgid(pending) == pending, "Missing owned session during handoff")
        if polarity == "negative":
            fd = os.pidfd_open(runner)
            try:
                proc = Path("/proc", str(runner))
                require((proc / "exe").samefile(r.run.gate) and
                        (proc / "cmdline").read_bytes().split(b"\0")[1:] == [b"_runner", job.encode(), b""],
                        "Refusing to interrupt any process except this fixture's runner")
                signal.pidfd_send_signal(fd, signal.SIGKILL)
            finally:
                os.close(fd)
        require(not ready.exists() and r.count("observed") == before,
                "Workload ran before the gate recorded its owner")
    finally:
        resume.touch()
        pause.unlink(missing_ok=True)
    admitted = job
    if polarity == "negative":
        result = r.call("wait", job, "--timeout", "15")
        verdict = r.home / "jobs" / job / "result.json"
        r.wait_file(verdict)
        require(result.code != 0 and json.loads(verdict.read_bytes())["status"] == "interrupted",
                "Runner loss during handoff was not recorded as interrupted")
        until = time.monotonic() + 5
        proc = Path("/proc", str(pending), "stat")
        while True:
            try:
                if proc.read_text().rsplit(") ", 1)[1].split()[0] in ("Z", "X"):
                    break
            except FileNotFoundError:
                break
            require(time.monotonic() < until, "Unregistered process survived runner loss")
            time.sleep(.025)
        require(not ready.exists() and r.count("observed") == before and product.read_text() != label,
                "A dead runner released its workload")
        retry = r.run_request("owner")
        require(retry.code == 0 and len(retry.value["jobs"]) == 1, retry.text)
        admitted = retry.value["jobs"][0]["job"]
        require(admitted != job, "Retry reused interrupted job")
        r.current_evidence.append(verdict.relative_to(r.run.root).as_posix())
    r.wait_jobs(admitted)
    require(ready.exists() and r.count("observed") == before + 1 and product.read_text() == label,
            "Expected exactly one released workload for the held revision")
    return dict(job=job, runner=runner, pending_session=pending, commit=commit,
                interrupted=admitted != job, completed_job=admitted, output=product.read_text())


def observe(run, H):
    r = H(run, "transient-observation")
    ready, release, failure = [r.root / name for name in ("ready", "release", "failed-pid")]
    try:
        ps = shutil.which("ps")
        if not ps:
            for pol in ("positive", "negative"):
                with r.case("observation", pol):
                    raise Blocked("The Unix process start observation requires ps.")
            return
        tools = r.root / "tools"
        tools.mkdir()
        # Fail exactly the observation of our held step. All other lookups,
        # including macOS broker and service start times, reach the real ps.
        shim = tools / "ps"
        shim.write_text(f"""#!/bin/sh
real={shlex.quote(ps)}
failure={shlex.quote(str(failure))}
if [ "$1" = -o ] && [ "$2" = lstart= ] && ( [ "$3" = -p ] || [ "$3" = -q ] ) && [ ! -e "$failure" ]; then
    cmd=$("$real" -o command= "$3" "$4" 2>/dev/null)
    case "$cmd" in
      *pinned-workload.py*hold*observed*)
        printf '%s\\n' "$4" > "$failure.new"
        mv "$failure.new" "$failure"
        if [ -e "${{failure%/*}}/pause" ]; then
            for i in $(seq 1 400); do
                [ -e "${{failure%/*}}/resume" ] && exec "$real" "$@"
                sleep 0.05
            done
        fi
        exit 1 ;;
    esac
fi
exec "$real" "$@"
""", encoding="utf-8")
        shim.chmod(0o755)
        r.env["PATH"] = str(tools) + os.pathsep + r.env["PATH"]
        ws = dict(id="owner", dir=".", kind="node", reads=["input.txt"],
                  b=[dict(cmd=r.command("hold", "observed", ready, release), reads=["input.txt"]),
                     r.producer("after-observation", "input.txt", "product")])
        r.write("input.txt", "first\n")
        r.config([ws])
        r.commit("real step start under one failed process observation")
        r.start_services()
        for polarity in ("positive", "negative"):
            with r.case("observation", polarity):
                held = "held " + polarity
                r.write("input.txt", held)
                r.commit(held)
                for f in [ready, release, failure]:
                    f.unlink(missing_ok=True)
                before = r.count("observed")
                reply = r.run_request("owner")
                require(reply.code == 0 and len(reply.value["jobs"]) == 1, reply.text)
                job = reply.value["jobs"][0]["job"]
                r.wait_file(ready)
                r.wait_file(failure)
                pid = int(failure.read_text())
                leader = subprocess.check_output([ps, "-o", "lstart=", "-p", str(pid)], text=True).strip()
                state_file = r.home / "state" / "running" / (job + ".json")
                state = json.loads(state_file.read_bytes())
                expected = leader
                if sys.platform == "linux":
                    tick = Path("/proc", str(pid), "stat").read_text().rsplit(") ", 1)[1].split()[19]
                    expected = "ticks:" + tick + "|"
                require(leader and state["step_pid"] == pid and state.get("leader_start") == expected
                        and os.getpgid(int(ready.read_text())) == pid and state["runner_pid"] > 1,
                        "Injected observation failure did not hit the active job leader")
                os.kill(int(state["runner_pid"]), 0)
                if polarity == "negative":
                    duplicate = r.run_request("owner")
                    require(duplicate.code != 0 and duplicate.value.get("status") == "busy"
                            and job in duplicate.text and not duplicate.value.get("jobs"),
                            "Second request did not preserve the identified live owner: " + duplicate.text)
                    status = r.call("status", job, "--json")
                    require(status.value.get("status") == "running" and r.count("observed") == before + 1,
                            "Process observation failure lost or duplicated the owner")
                    current = subprocess.check_output([ps, "-o", "lstart=", "-p", str(pid)], text=True).strip()
                    require(current == leader and not release.exists(), "Original leader was replaced")
                release.touch()
                r.wait_jobs(job)
                product = Path(r.events("after-observation", "product")[-1]["path"])
                require(product.read_text() == held, "Owner did not complete its actual product")
                r.write("input.txt", "ordinary successor " + polarity)
                successor_commit = r.commit("normal work after restored observation")
                successor = r.run_request("owner")
                require(successor.code == 0 and len(successor.value["jobs"]) == 1, successor.text)
                next_id = successor.value["jobs"][0]["job"]
                r.wait_jobs(next_id)
                require(job != next_id and product.read_text() == "ordinary successor " + polarity
                        and r.count("observed") == before + 2, "Admission failed to reopen exactly once")
                ordinary = product.read_text()
                transfer = handoff(r, polarity, failure, ready, product) if sys.platform == "linux" else None
                report = r.root / (polarity + ".json")
                report.write_text(json.dumps(dict(job=job, marker=state, failed_query_pid=pid,
                    real_leader_start=leader, successor=next_id, successor_commit=successor_commit,
                    output=ordinary, handoff=transfer), indent=2))
                r.current_evidence.extend(p.relative_to(run.root).as_posix() for p in [report, shim])
    finally:
        release.touch()
        r.close()
