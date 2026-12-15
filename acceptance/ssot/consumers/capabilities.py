"""Selected capabilities, real input closure and the generated Cargo argv."""
import copy
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import sys

from consumer_support import Blocked

SPECS = [
    ("CAPABILITIES", "B03", "Exercise Go QA, standalone Node, and a nested Cargo plus Node app",
     "Dropping the nested Rust producer must fail drift admission before work", ["L159", "L171", "L178", "L180"]),
    ("PROBES", "B02", "A selected Cargo manifest discovers and executes a path dependency inside probes",
     "Dropping the active dependency must fail the actual input check", []),
    ("ARGV", "I03", "Compare the generated plan and required reports with all actual Cargo process arguments",
     "Change Clippy's target flag on a real invocation and detect the exact mismatch", ["L184","L185","L89","L90","L97"]),
    ("PRODUCER", "B06", "Build a web product to owned output and give the admitted bytes to a local handoff",
     "An ordinary producer that tries to deploy must be refused before executing its effect", []),
]


def extra_cases():
    rows = []
    for name, group, good, bad, refs in SPECS:
        for suffix, pol, text in [("P", "positive", good), ("N", "negative", bad)]:
            cid = f"RK-{name}-{suffix}"
            rows.append(dict(id=cid, group_id=group, polarity=pol, title=text,
                setup="Generate a committed gate.json using RightKit sync and pin this candidate's gate-standard.",
                action=text, expected=text, record_ids=refs, platforms=["windows", "macos", "linux"],
                oracle="Committed source, generated gate.json, actual command and build logs, executed products and effect observations.",
                execution_kind="consumer-journey", implementation=dict(status="implemented",
                    file="consumers/capabilities.py", function="journey_capabilities", test_ids=[cid]),
                qualification_limit="Go-only QA exercises the Go entry from its named test. The distinct Go product storage control requires a deployed executable. No remote service is contacted."))
    return rows


def require(condition, detail):
    if not condition:
        raise AssertionError(detail)


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


class Product:
    def __init__(self, r, name):
        self.r = r
        self.base = r.out / name
        self.repo = self.base / "repo"
        self.repo.mkdir(parents=True)
        self.home = self.base / "home"
        self.home.mkdir()
        self.floor = self.home / "floor.json"
        self.floor.write_text(json.dumps(dict(cmd=[str(r.standard)], sha256=[sha(r.standard)])))
        self.ledger = self.base / "cargo.jsonl"
        self.shadow = self.base / "programs"
        self.shadow.mkdir()
        if name == "mixed":
            shutil.copy2(r.out / EXE, self.shadow / EXE)
            self.change_target(False)
        self.env = dict(HOME=str(self.base), USERPROFILE=str(self.base), GATE_HOME=str(self.home),
                        LOCALAPPDATA=str(self.base / "cache"), XDG_CACHE_HOME=str(self.base / "cache"),
                        CARGO_HOME=str(self.base / "cargo"), CARGO_NET_OFFLINE="true",
                        RUSTUP_HOME=r.env.get("RUSTUP_HOME", str(Path.home()/".rustup")),
                        GATE_DISK_FLOOR_MB="128", GATE_UNKNOWN_MEMORY_SHARE="0.01",
                        GATE_CORE_SHARE="0.25", PATH=str(self.shadow)+os.pathsep+r.env["PATH"],
                        GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                        GOENV="off", GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off", GOFLAGS="-p=2")
        if name not in ("mixed", "packaged-app"):
            # No Cargo is visible in either pure capability control.
            self.env["PATH"] = os.pathsep.join(d for d in r.env["PATH"].split(os.pathsep)
                                               if not (Path(d)/EXE).is_file())
            require(not shutil.which("cargo", path=self.env["PATH"]), "Cargo remained on the isolated PATH")
        self.git("init", "-q", "-b", "main")
        self.config = self.repo / "gate.json"

    def git(self, *args):
        return self.call(["git", "-c", "core.autocrlf=false", "-c", "user.name=Gate",
                          "-c", "user.email=qa@example.invalid", "-c", "commit.gpgsign=false", *args]).stdout.strip()

    def call(self, argv, codes=(0,)):
        result = self.r.run(argv, cwd=self.repo, env=self.env, timeout=180)
        require(result.returncode in codes, str(argv) + " " + (result.stderr + result.stdout)[-1200:])
        return result

    def write(self, name, text):
        p = self.repo / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(text.encode())

    def commit(self, title):
        self.git("add", "-A")
        self.git("commit", "-qm", title, "--allow-empty")
        self.commit_id = self.git("rev-parse", "HEAD")

    def sync(self, check=False, refused=False):
        entry = getattr(self, "package", self.r.root / "packages/release") / "cli/right-release.mjs"
        argv = ["node", entry, "sync", "--repo", self.repo, "--json"] + (["--check"] if check else [])
        return json.loads(self.call(argv, (1,) if refused else (0,)).stdout)

    def generate(self, *workspaces):
        self.write("gate.json", json.dumps(dict(checks=[dict(id="standard", standard=True)], workspaces=workspaces)))
        self.commit("application-owned declarations")
        status = self.sync()
        require(not status["blockers"], status)
        self.commit("right-release sync")
        original = self.config.read_bytes()
        check = self.sync(check=True)
        require(check["clean"] and not check["blockers"] and not check["actions"] and self.config.read_bytes() == original,
                "Generated declaration not stable")
        self.git("show", "HEAD:gate.json")
        self.call([self.r.gate, "standin", "install"])
        return json.loads(original), set(status["capabilities"])

    def build(self):
        p = self.call([self.r.gate, "ci", self.repo, "--to", "compile", "--json", "--timeout", "160"])
        result = json.loads(p.stdout)
        require(result.get("final") == "pass" and result["commit"] == self.commit_id, result)
        for step in result.get("go_qa", []) + [s for j in result["results"] for s in j["steps"]]:
            if step.get("log"):
                self.r.record(dict(log=step["log"], text=Path(step["log"]).read_text(errors="replace")[-12000:]))
        return result

    def stored(self):
        doc = json.loads(self.call([self.r.gate, "stored", self.repo, "--to", "compile"]).stdout)
        require(doc["class_a"] == "pass" and doc["commit"] == self.commit_id, doc)
        return doc["workspaces"]

    def change_target(self, fault):
        (self.shadow/(EXE+".json")).write_text(json.dumps(dict(program=shutil.which("cargo"),
            ledger=str(self.ledger), change_target=fault)))

    def events(self):
        return [json.loads(row) for row in self.ledger.read_text().splitlines() if row]


EXE = "cargo" + (".exe" if os.name == "nt" else "")


def web(p):
    p.write("package.json", json.dumps({"name":"ssot-web", "version":"1.0.0", "private":True,
            "scripts":{"deploy": "node web/deploy.mjs"}}))
    p.write("web/deploy.mjs", 'import fs from "node:fs";fs.writeFileSync(' +
            json.dumps(str(p.base/"effect")) + ',"attempted");\n')
    p.write("web/build.mjs", '''import fs from "node:fs";
import path from "node:path";
const target=path.join(process.env.GATE_TARGET_DIR,"web");
fs.mkdirSync(target,{recursive:true});
fs.writeFileSync(path.join(target,"web.txt"),"served: "+fs.readFileSync("web/asset.txt","utf8"));
''')
    p.write("web/asset.txt", "real-node-product\n")
    p.write("web/verify.test.mjs", '''import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
test("required web output",()=>assert.equal(fs.readFileSync(path.join(process.env.GATE_TARGET_DIR,
  "web/web.txt"),"utf8"),"served: real-node-product\\n"));
''')
    return dict(id="frontend", kind="node", dir=".", reads=["web", "package.json"],
                build=[dict(cmd="node web/build.mjs", outputs=["web/web.txt"])], tests=["node --test --test-isolation=none --test-reporter=tap web/verify.test.mjs"])


def web_product(p, reply):
    job, = [j for j in reply["results"] if j["workspace"] == "frontend"]
    qa, = [s for s in job["steps"] if s["name"] == "test:1"]
    require("required web output" in Path(qa["log"]).read_text(), "Missing real Node test")
    item, = [s for s in p.stored()["frontend"]["stored"] if s["step"] == "build:1"]
    asset = Path(item["folder"])/"web/web.txt"
    require(sha(asset) == item["sha256"]["web/web.txt"] and asset.read_bytes() == b"served: real-node-product\n",
            "Stored web asset mismatch")
    return asset


def pure_web(r):
    p = Product(r, "node")
    plan, capabilities = p.generate(web(p))
    require("web" in capabilities and len(plan["workspaces"]) == 1, "Node-only discovery did not select web")
    reply = p.build()
    asset = web_product(p, reply)
    handoff = p.base / "local-handoff"
    p.call([sys.executable, "-c", "from pathlib import Path;import sys;Path(sys.argv[2]).write_bytes(Path(sys.argv[1]).read_bytes())",
           str(asset), str(handoff)])
    effect = p.base / "effect"
    r.check("RK-PRODUCER-P", handoff.read_bytes() == asset.read_bytes() and not effect.exists(),
            dict(commit=p.commit_id, plan=sha(p.config), product=sha(asset), destination=sha(handoff)))
    # The only implementation of the test script writes a local marker. Prove
    # that this exact command can be observed before asking the gate to refuse it.
    p.call(["node", "web/deploy.mjs"])
    require(effect.read_text() == "attempted", "Effect observer cannot detect the fixture")
    effect.unlink()
    plan["workspaces"][0]["build"][0]["cmd"] += " && npm run deploy"
    p.write("gate.json", json.dumps(plan))
    p.commit("inject a deployment into the build")
    old_jobs = set((p.home/"jobs").iterdir())
    bad = p.call([r.gate, "ci", p.repo, "--to", "compile", "--json"], (1, 2))
    r.check("RK-PRODUCER-N", "B3 workspace frontend" in bad.stdout and "npm run deploy" in bad.stdout
            and not effect.exists() and set((p.home/"jobs").iterdir()) == old_jobs,
            dict(commit=p.commit_id, effect=effect.exists(), response=json.loads(bad.stdout)))
    return sha(asset)


def pure_go(r):
    p = Product(r, "go")
    p.write("qa/go.mod", "module example.invalid/go-only\n\ngo 1.21\n")
    p.write("qa/main.go", 'package main\nimport "fmt"\nfunc main(){fmt.Println("go-only-entry")}\n')
    p.write("qa/main_test.go", '''package main
import "testing"
func TestEntry(t *testing.T){main()}
''')
    version = p.call(["go", "env", "GOVERSION"]).stdout.strip()
    plan, capabilities = p.generate(dict(id="qa", kind="go", dir="qa", reads=["qa"],
                                    toolchain=version, tests=["go test -count=1 -v ."]))
    answer = p.build()
    row, = answer["go_qa"]
    output = Path(row["log"]).read_text()
    require("go" in capabilities and len(plan["workspaces"]) == 1 and not answer["jobs"]
            and row["status"] == "pass" and "TestEntry" in output and "go-only-entry" in output
            and not p.stored()["qa"]["not_stored"], "Go entry and its named QA did not actually execute")
    return dict(commit=p.commit_id, declaration=sha(p.config), test="TestEntry")


def cargo_sources(p):
    p.write("nested/engine/Cargo.toml", '[workspace]\n[package]\nname="demo"\nversion="0.1.0"\nedition="2021"\n'
            '[dependencies]\nactive = { path = "../../probes/active" }\n[profile.release]\nstrip = "symbols"\n')
    p.write("nested/engine/Cargo.lock", 'version = 4\n\n[[package]]\nname = "active"\nversion = "0.1.0"\n\n'
            '[[package]]\nname = "demo"\nversion = "0.1.0"\ndependencies = [\n "active",\n]\n')
    p.write("nested/engine/src/main.rs", 'fn main() {\n    println!("{}", active::value());\n}\n'
            '#[test]\nfn required_demo() {\n    assert_eq!(active::value(), 27);\n}\n')
    p.write("probes/active/Cargo.toml", '[package]\nname = "active"\nversion = "0.1.0"\nedition = "2021"\n')
    p.write("probes/active/src/lib.rs", 'pub fn value() -> i32 {\n    27\n}\n')
    p.write("probes/obsolete/Cargo.toml", '[workspace]\n')
    p.write("probes/obsolete/Cargo.lock", 'version = 4\n')


def compare(plan, observed):
    expected = [shlex.split(cmd if isinstance(cmd, str) else cmd["cmd"])[1:]
                for stage in ("b", "build", "tests") for cmd in plan[stage]]
    actual = [event["args"] for event in observed if event["args"] and event["args"][0] in ("clippy","build","test")]
    require(len(expected) == len(actual) == 4, "Missing or additional Cargo invocations")
    require([row[0] for row in expected] == ["clippy","test","build","test"]
            and "--no-run" in expected[1] and "--no-fail-fast" in expected[3],
            "A required planned command is absent")
    return [dict(index=i, planned=e, actual=a) for i, (e,a) in enumerate(zip(expected, actual)) if e != a]


def journey_capabilities(r):
    if not r.native or any(not shutil.which(tool) for tool in ("cargo","rustc","go","node")):
        raise Blocked("Real Go, Node and Cargo required for the mixed plan")
    observer = Path(__file__).resolve().parents[1] / "history/observer.go"
    built = r.run(["go", "build", "-trimpath", "-o", r.out/EXE, observer])
    require(not built.returncode, built.stderr)
    node_sha, go = pure_web(r), pure_go(r)
    p = Product(r, "mixed")
    cargo_sources(p)
    p.write("right-release.standard.json", json.dumps(dict(capabilities=["web"])))
    plan, capabilities = p.generate(web(p))
    original = p.config.read_bytes()
    native, = [ws for ws in plan["workspaces"] if ws["kind"] == "cargo"]
    require(native["dir"] == "nested/engine" and native["id"] == "nested-engine"
            and capabilities >= {"web", "rust-engine"}, "Nested Cargo root was not discovered")
    answer = p.build()
    asset = web_product(p, answer)
    job, = [j for j in answer["results"] if j["workspace"] == native["id"]]
    binary = Path(job["target"]) / "release" / ("demo.exe" if os.name == "nt" else "demo")
    output = p.call([binary]).stdout.strip()
    report = Path(job["steps"][-1]["log"]).read_text()
    inventory = [s["name"] for s in job["steps"] if s["status"] == "pass"]
    require(output == "27" and "test required_demo ... ok" in report
            and inventory == ["b:1", "b:2", "build:1", "test:1"], "Missing Rust output, stages or named test")
    r.check("RK-CAPABILITIES-P", sha(asset) == node_sha, dict(go=go, node=node_sha,
            mixed=dict(commit=p.commit_id, capabilities=sorted(capabilities), rust=sha(binary), node=sha(asset))))
    r.check("RK-PROBES-P", "probes/active" in native["reads"] and not any("obsolete" in f for f in native["reads"]),
            dict(discovered=native["reads"], actual_output=output))
    events = p.events()
    r.record(dict(cargo=events, committed_plan=plan, reports=inventory))
    r.check("RK-ARGV-P", compare(native, events) == [], "Generated Cargo arguments and all four stages observed")
    for mode in ("drop-root", "drop-read"):
        changed = copy.deepcopy(plan)
        selected = next(ws for ws in changed["workspaces"] if ws["kind"] == "cargo")
        if mode == "drop-root":
            changed["workspaces"].remove(selected)
        else:
            selected["reads"].remove("probes/active")
        p.write("gate.json", json.dumps(changed, indent=2) + "\n")
        p.commit(mode)
        if mode == "drop-root":
            drift = p.sync(check=True, refused=True)
            r.check("RK-CAPABILITIES-N", not drift["clean"] and not drift["blockers"] and
                    [a["file"] for a in drift["actions"]] == ["gate.json"] and p.events() == events,
                    dict(omitted=selected["id"], result=drift))
        else:
            bad = p.call([r.gate, "ci", p.repo, "--to", "compile", "--json"], (1, 2))
            r.check("RK-PROBES-N", "S1 workspace nested-engine compiles probes/active" in bad.stdout
                    and p.events() == events, dict(commit=p.commit_id, refusal=json.loads(bad.stdout)))
    p.config.write_bytes(original)
    p.write("nested/engine/src/main.rs", (p.repo/"nested/engine/src/main.rs").read_text() + "// repeat natively\n")
    p.commit("rerun the identical plan with a process-boundary flag substitution")
    p.change_target(True)
    answer = p.build()
    mutated = p.events()[len(events):]
    mismatch = compare(native, mutated)
    r.record(dict(cargo=mutated, differences=mismatch))
    require(len(mismatch) == 1, "Did not reject exactly one changed command")
    delta, = mismatch
    r.check("RK-ARGV-N", delta["index"] == 0 and "--all-targets" in delta["planned"]
            and ["--bins" if flag == "--all-targets" else flag for flag in delta["planned"]] == delta["actual"]
            and all(event["code"] == 0 for event in mutated if event["args"][:1] in (["clippy"], ["build"], ["test"])),
            delta)
