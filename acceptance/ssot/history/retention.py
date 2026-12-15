"""Observe a live, account-wide usage pin from two gate homes during trim."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import time

from harness import Blocked, require, sha256


def locked(path):
    if os.name == "nt":
        try:
            path.open("rb").close()
        except PermissionError as exc:
            if exc.winerror == 32:  # ERROR_SHARING_VIOLATION from the gate's exclusive CreateFile
                return True
            raise
        return False
    import fcntl
    with path.open("rb") as probe:
        try:
            fcntl.flock(probe.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
    return False


def aged(*paths):
    stamp = time.time() - 35 * 86400
    for path in paths:
        os.utime(path, (stamp, stamp))


def trim(run, H):
    live = H(run, "retention-active")
    idle = H(run, "retention-idle")
    other = H(run, "retention-other-home", cache_root=live.cache_root)
    # macOS resolves the user cache from HOME, independently of XDG_CACHE_HOME.
    other.env["HOME"] = live.env["HOME"]
    other.env["USERPROFILE"] = live.env["USERPROFILE"]
    ready, release = live.root / "ready", live.root / "release"
    pins = []

    def include(r):
        live.current_evidence.extend(r.current_evidence)
        r.current_evidence.clear()

    def record(name, **values):
        probe = live.root / (name + ".json")
        probe.write_text(json.dumps(values, indent=2, default=str), encoding="utf-8")
        live.current_evidence.append(probe.relative_to(run.root).as_posix())

    try:
        with live.case("trim-pin", "positive"):
            if not run.native or not shutil.which("cargo") or not shutil.which("rustc"):
                raise Blocked("This control needs the native Cargo toolchain")
            idle.write("input.txt", "idle\n")
            idle.config([dict(id="idle", kind="node", dir=".", reads=["input.txt"],
                              b=[idle.producer("idle", "input.txt", "idle.data")])])
            idle.commit("independent eligible idle checkout")
            ans = idle.ci()
            idle.pass_reply(ans)
            item = ans.value["results"][0]
            idle_out, idle_src = Path(item["target"]), Path(item["snapshot"])
            require((idle_out/"idle.data").read_text() == "idle\n" and (idle_src/"input.txt").exists(),
                    "Idle control did not produce real files")
            aged(idle_out/".gate-last-built.json", idle_src, idle_src.parent)
            live.write("rust/Cargo.toml", '[package]\nname="pin_demo"\nversion="0.1.0"\nedition="2021"\n')
            live.write("rust/Cargo.lock", 'version=4\n[[package]]\nname="pin_demo"\nversion="0.1.0"\n')
            live.write("rust/src/main.rs", 'fn main() { println!("pinned"); }\n')
            live.write("input.txt", "successor\n")
            product = "release/pin_demo" + (".exe" if os.name == "nt" else "")
            live.config([
                dict(id="native", kind="cargo", dir="rust", reads=["rust"],
                     b=[dict(cmd="cargo build --release --locked --offline --message-format=json",
                             outputs=[product]),
                        dict(cmd=live.command("hold", "pin", ready, release), reads=["rust"])]),
                dict(id="next", kind="node", dir=".", reads=["input.txt"],
                     b=[live.producer("next", "input.txt", "next.data")])])
            # Time both jobs before exercising queueing. Untimed work is
            # intentionally admitted only when alone under G16.
            release.touch()
            live.commit("time the same steps for ordinary admission")
            live.pass_reply(live.ci(timeout=120))
            ready.unlink()
            release.unlink()
            prior = live.count("next")
            live.write("rust/src/main.rs", 'fn main() { println!("pinned"); }\n// changed\n')
            live.write("input.txt", "successor v2\n")
            live.commit("held native user and successor")
            paths = live.call("paths", "--json").value
            require(paths["shared_root"] == other.call("paths", "--json").value["shared_root"]
                    and paths["shared_root"] != idle.call("paths", "--json").value["shared_root"],
                    "Fixture gate homes do not have the intended shared/isolated cache boundaries")
            live.start_services()
            request = live.run_request("native")
            require(request.code == 0 and len(request.value["jobs"]) == 1, request.text)
            job = request.value["jobs"][0]["job"]
            live.wait_file(ready, timeout=90)
            pins = [file for file in Path(paths["shared_usage_dir"]).glob("*.lock") if locked(file)]
            require(len(pins) == 1 and locked(pins[0]), "No actual OS-held shared usage pin")
            target, = (live.home/"builds").glob("*/out/native")
            source = target.parents[1]/"src"
            binary = target/product
            output = subprocess.check_output([str(binary)], text=True, timeout=15).strip()
            require(output == "pinned", "Native private product did not execute")
            digest = sha256(source/"rust/src/main.rs")
            answer = idle.call("trim", "--days", "14")
            include(idle)
            include(other)
            require(answer.code == 0 and not idle_src.exists() and not idle_out.exists(),
                    "The separate eligible idle checkout was not trimmed")
            record("live", pin=pins[0], job=job, pid=ready.read_text(), source=source, sha256=digest,
                   idle_src=idle_src, idle_removed=not idle_src.exists(), product=sha256(binary), output=output,
                   held=locked(pins[0]))
            require(locked(pins[0]) and sha256(source/"rust/src/main.rs") == digest,
                    "Trim disturbed the live checkout")
        with live.case("trim-pin", "negative"):
            if not pins or not ready.exists():
                raise Blocked("Live native build not established")
            binary.unlink()
            aged(target, source, source.parent)
            same = live.call("trim", "--days", "14")
            cross = other.call("trim", "--days", "14")
            include(other)
            require(same.code == 1 and "queued, running or testing" in same.text,
                    "Live gate home was not protected by its active job")
            require(cross.code == 1 and "another gate home" in cross.text and locked(pins[0]),
                    "Second gate home ignored the retained shared usage pin")
            require(sha256(source/"rust/src/main.rs") == digest and not binary.exists(),
                    "Missing private output evicted live source or was silently recreated")
            queued = live.run_request("next")
            require(queued.code == 0 and len(queued.value["jobs"]) == 1, queued.text)
            successor = queued.value["jobs"][0]["job"]
            state = live.call("status", successor, "--json")
            require(state.value.get("status") == "queued" and live.count("next") == prior,
                    "Successor did not wait for the held job")
            release.touch()
            # The deliberately damaged producer may fail its final output check.
            live.call("wait", job, "--timeout", "45", timeout=50)
            live.wait_jobs(successor)
            correct = Path(live.events("next", "product")[-1]["path"]).read_text()
            require(live.count("next") == prior + 1 and correct == "successor v2\n",
                    "Successor did not produce its selected input exactly once")
            require(not locked(pins[0]), "Completed job still holds its usage pin")
            again = other.call("trim", "--days", "14")
            include(other)
            record("released", job=job, successor=successor, pin=pins[0], pin_retired=not pins[0].exists(),
                   source=source, sha256=sha256(source/"rust/src/main.rs"), starts=live.count("next") - prior,
                   output=correct, trim=again.code)
            require(again.code == 0 and not pins[0].exists(), "New trim did not retire the released pin")
    finally:
        release.touch()
        for rig in [live, idle, other]:
            rig.close()
