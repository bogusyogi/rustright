"""A single failed lstart observation while an independently verified job is live."""
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess

from harness import Blocked, require


def observe(run, H):
    r = H(run, "transient-observation")
    ready, release, failure = [r.root / name for name in ("ready", "release", "failed-pid")]
    try:
        ps = shutil.which("ps")
        if os.name == "nt" or not ps:
            for pol in ("positive", "negative"):
                with r.case("observation", pol):
                    raise Blocked("No Unix ps in the Windows job-object path. Host-specific evidence required.")
            return
        tools = r.root / "tools"
        tools.mkdir()
        # Fail exactly the observation of our held step. All other lookups,
        # including macOS broker and service start times, reach the real ps.
        shim = tools / "ps"
        shim.write_text(f"""#!/bin/sh
real={shlex.quote(ps)}
failure={shlex.quote(str(failure))}
if [ "$1" = -o ] && [ "$2" = lstart= ] && [ "$3" = -p ] && [ ! -e "$failure" ]; then
    cmd=$("$real" -p "$4" -o command= 2>/dev/null)
    case "$cmd" in
      *pinned-workload.py*hold*observed*)
        printf '%s\\n' "$4" > "$failure.new"
        mv "$failure.new" "$failure"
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
                require(leader and state["step_pid"] == pid and not state.get("leader_start")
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
                report = r.root / (polarity + ".json")
                report.write_text(json.dumps(dict(job=job, marker=state, failed_query_pid=pid,
                    real_leader_start=leader, successor=next_id, successor_commit=successor_commit,
                    output=product.read_text()), indent=2))
                r.current_evidence.extend(p.relative_to(run.root).as_posix() for p in [report, shim])
    finally:
        release.touch()
        r.close()
