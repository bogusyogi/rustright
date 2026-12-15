"""Native Rust journey. Missing Cargo/Rust is BLOCKED, never a green skip."""
import json
import os
from pathlib import Path
import shutil
import subprocess

from harness import Blocked, Rig, require


def native_reuse(run):
    r = Rig(run, "06-native-rust")
    try:
        missing = [name for name in ("cargo", "rustc", "rustdoc") if shutil.which(name) is None]
        reason = "Native lane was not selected; rerun with --native on a supported host" if not run.native else "Required real native tools missing: " + ", ".join(missing)
        if not run.native or missing:
            for polarity in ("positive", "negative"):
                with r.case("D04", polarity, "Real Rust product identity and selective native scheduling", suffix="-native", scope="real-rust product and scheduler evidence; literal zero compiler invocations remains unqualified"):
                    raise Blocked(reason)
            return
        rustc = subprocess.run(["rustc", "--version"], capture_output=True, text=True, timeout=15)
        require(rustc.returncode == 0 and rustc.stdout.startswith("rustc "), "Cannot identify actual Rust compiler")
        version = rustc.stdout.split()[1]
        r.write("rust-toolchain.toml", '[toolchain]\nchannel = "' + version + '"\nprofile = "minimal"\n')
        r.write("native/Cargo.toml", '[package]\nname = "gate-acceptance-native"\nversion = "0.0.0"\nedition = "2021"\n')
        r.write("native/Cargo.lock", 'version = 3\n\n[[package]]\nname = "gate-acceptance-native"\nversion = "0.0.0"\n')
        r.write("native/src/main.rs", 'fn main() { println!("native-v1"); }\n')
        r.write("frontend/value.txt", "frontend-v1\n")
        executable = "release/gate-acceptance-native" + (".exe" if os.name == "nt" else "")
        native = {"id": "native", "dir": "native", "kind": "cargo", "reads": ["native", "rust-toolchain.toml"],
                  "b": [{"cmd": "cargo build --release --locked --offline --message-format=json", "reads": ["native", "rust-toolchain.toml"], "outputs": [executable]}]}
        frontend = {"id": "frontend", "dir": ".", "kind": "node", "reads": ["frontend"],
                    "b": [r.producer("native-journey-frontend", "frontend/value.txt", "web.data", ["frontend"])]}
        r.config([frontend, native])
        r.commit("real independent Rust and frontend producers")
        binary = None
        with r.case("D04", "positive", "Real Rust cold executable remains unchanged on warm/frontend-only requests with no scheduled native producer", suffix="-native", scope="real-rust product and scheduler evidence; literal zero compiler invocations remains unqualified"):
            cold = r.ci("compile", timeout=120)
            r.pass_reply(cold)
            native_results = [x for x in cold.value.get("results", []) if x.get("workspace") == "native"]
            require(len(native_results) == 1, "Cold native producer did not execute")
            binary = Path(native_results[0]["target"]) / executable
            actual = subprocess.run([str(binary)], capture_output=True, text=True, timeout=5)
            require(actual.returncode == 0 and actual.stdout.strip() == "native-v1", "Actual Rust executable produced wrong behavior")
            stamp = (binary.read_bytes(), binary.stat().st_mtime_ns)
            logs = [Path(s["log"]).read_text() for s in native_results[0].get("steps", []) if s.get("name") == "b:1"]
            artifacts = [json.loads(line) for log in logs for line in log.splitlines() if line.startswith('{"reason":"compiler-artifact"')]
            require(any(a.get("fresh") is False for a in artifacts), "Cold run lacks real Cargo compiler-artifact evidence")
            warm = r.ci("compile", timeout=120)
            r.pass_reply(warm)
            require(not warm.value.get("jobs"), "Warm request scheduled a producer")
            r.write("frontend/value.txt", "frontend-v2\n")
            r.commit("only frontend changes")
            edited = r.ci("compile", timeout=120)
            r.pass_reply(edited)
            require(all(x.get("workspace") != "native" for x in edited.value.get("jobs", [])), "Frontend-only edit scheduled the independent Rust producer")
            require((binary.read_bytes(), binary.stat().st_mtime_ns) == stamp, "Frontend edit altered the independent native executable")
        with r.case("D04", "negative", "Real changed Rust source must compile; a later valid type error fails at the compiler rather than reusing stale output", suffix="-native", scope="real-rust"):
            r.write("native/src/main.rs", 'fn main() { println!("native-v2"); }\n')
            r.commit("Rust source changes")
            ans = r.ci("compile", timeout=120)
            r.pass_reply(ans)
            require(any(x.get("workspace") == "native" for x in ans.value.get("results", [])), "Changed Rust source reused stale result")
            actual = subprocess.run([str(binary)], capture_output=True, text=True, timeout=5)
            require(actual.returncode == 0 and actual.stdout.strip() == "native-v2", "Changed Rust product has stale behavior")
            r.write("native/src/main.rs", 'fn main() { let value: u32 = "deliberate type error"; println!("{}", value); }\n')
            r.commit("formatted source with intentional Rust type error")
            bad = r.ci("compile", timeout=120)
            require(bad.code == 1 and bad.value.get("final") == "fail", "Type error did not fail real compilation")
            logs = [Path(s["log"]).read_text() for result in bad.value.get("results", []) for s in result.get("steps", []) if s.get("name") == "b:1"]
            require(any("E0308" in log or "mismatched types" in log for log in logs), "Failure did not reach intended Rust type-checking error")
            require(r.stored("compile", "--workspace", "native").code != 0, "Stale native executable admitted after compiler failure")
    finally:
        r.close()
