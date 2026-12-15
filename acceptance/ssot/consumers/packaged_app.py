"""Exercise all three required capabilities through one packed public entry."""
import json
import os
from pathlib import Path
import shutil

from capabilities import Product, cargo_sources, require, sha, web, web_product
from consumer_support import Blocked
from packaged import pack_release


def extra_cases():
    cases = []
    for suffix, action in [
        ("P", "Generate and execute one mixed app using the packed RightKit CLI and inspect its three real products"),
        ("N", "Remove just the stored Go product after a successful build and challenge the packed admission reader"),
    ]:
        cid = "RK-FIXTURE-" + suffix
        cases.append(dict(id=cid, group_id="A07", title=action, action=action, expected=action,
                          polarity="positive" if suffix == "P" else "negative",
                          setup="Pack the paired release with its production packer. Pin all inputs and allow no remote dispatch.",
                          platforms=["linux","windows","macos"], execution_kind="consumer-journey",
                          paired_case_id="RK-FIXTURE-" + ("P" if suffix == "N" else "N"),
                          record_ids=["L29","L104","L146","LR17B-2"],
                          oracle="Check actual product outputs, named tests and source identity. Require exact read-only refusal and recovery.",
                          qualification_limit="Capability fixture only. Installed application acceptance is recorded separately.",
                          implementation=dict(status="implemented", file="consumers/packaged_app.py",
                                              function="journey_packaged_app", test_ids=[cid])))
    return cases


def journey_packaged_app(r):
    if not r.native or any(not shutil.which(t) for t in ("go", "cargo", "rustc", "node")):
        raise Blocked("Native Go, Cargo, and Node toolchains needed for the packed app")
    package, archive, archive_hash, version = pack_release(r)
    p = Product(r, "packaged-app")
    p.package = package
    gate = p.base / "gate-bin" / r.gate.name
    gate.parent.mkdir()
    shutil.copy2(r.gate, gate)
    # RightKit's pre-provisioned CI entry, confined to this fixture directory.
    p.env.update(GITHUB_ACTIONS="true", RUNNER_TEMP=str(p.base), RK_GATE=str(gate),
                 NODE_PATH=os.pathsep.join(map(str, (r.root / "node_modules", r.root / "packages/release/node_modules"))))
    cargo_sources(p)
    p.write("right-release.standard.json", json.dumps(dict(capabilities=["web"])))
    p.write("tools/go.mod", "module acceptance.invalid/tools\n\ngo 1.21\n")
    p.write("tools/main.go", """package main
import ("fmt"; "os")
func greeting(input string) string {return "packed-app-" + input}
func main(){fmt.Println(greeting(os.Args[1]))}
""")
    p.write("tools/main_test.go", """package main
import "testing"
func TestPackedApp(t *testing.T){if greeting("named")!="packed-app-named"{t.Fatal("wrong output")}}
""")
    go = dict(id="tools", kind="go", dir="tools", reads=["tools"],
              toolchain=p.call(["go","env","GOVERSION"]).stdout.strip(),
              build=[dict(cmd="go build .", outputs=["hello{exe}"])], tests=["go test -count=1 -v ."])
    manifest, selected = p.generate(go, web(p))
    expected = {"tools":"go", "nested-engine":"cargo", "frontend":"node"}
    require(selected >= {"web","rust-engine","go"} and
            {w["id"]:w["kind"] for w in manifest["workspaces"]} == expected, "Unexpected generated capability set")
    r.record(dict(generated=manifest, capabilities=sorted(selected), version=version, archive=archive_hash))
    tree = p.git("rev-parse","HEAD^{tree}")
    proc = p.call(["node", package/"bin/rightkit-gate.mjs", "--repo", p.repo, "--commit", p.commit_id,
                   "--to","compile","--json"])
    reply = json.loads(proc.stdout)
    door = reply["door"]
    require(reply["commit"] == p.commit_id and reply["tree"] == tree and reply["final"] == "pass"
            and door["engine_commit"] == r.commit and door["engine_sha256"] == sha(gate) == sha(r.gate)
            and door["stage"] == "compile" and door["status"] == "pass" and door["exit_code"] == 0
            and {w["workspace"] for w in reply["results"] if w["status"] == "pass"} == set(expected),
            "Wrong packaged gate identity, commit or workspace results")
    asset = web_product(p,reply)
    job, = [j for j in reply["results"] if j["workspace"] == "nested-engine"]
    ext = ".exe" if os.name == "nt" else ""
    rust = Path(job["target"]) / "release" / ("demo"+ext)
    rust_log = Path(job["steps"][-1]["log"]).read_text(errors="replace")
    require(p.call([rust]).stdout.strip() == "27" and "test required_demo ... ok" in rust_log,
            "Rust product or its test did not run")
    qa, = reply["go_qa"]
    go_log = Path(qa["log"]).read_text(errors="replace")
    events = [json.loads(line) for line in go_log.splitlines() if line.startswith("{")]
    require(qa["status"] == "pass" and [e["Action"] for e in events if e.get("Test") == "TestPackedApp"
            and e["Action"] != "output"] == ["run","pass"], "Missing named Go QA")
    node_job, = [j for j in reply["results"] if j["workspace"] == "frontend"]
    node_log = Path(node_job["steps"][-1]["log"]).read_text(errors="replace")
    require("ok 1 - required web output" in node_log, "Missing named Node QA")
    r.record(dict(cargo=rust_log, node=node_log, go=go_log))

    def admission():
        options = dict(commit=p.commit_id, to="compile")
        proc = p.call(["node",Path(__file__).with_name("bridge.mjs"),"stored",package,p.repo,json.dumps(options)])
        return json.loads(proc.stdout)

    proof = admission()
    require(proof["ok"] and not proof["early"] and not proof["problems"], proof)
    entries = proof["reply"]["workspaces"]
    product, = entries["tools"]["stored"]
    binary = Path(product["folder"]) / ("hello"+ext)
    require(binary.resolve().is_relative_to((p.home/"artifacts").resolve()) and
            sha(binary) == product["sha256"][binary.name] and
            p.call([binary,"challenge"]).stdout.strip() == "packed-app-challenge", "Wrong stored Go app")
    identity = dict(app_commit=p.commit_id, tree=tree, gate=r.commit, rightkit=r.pin, archive=archive_hash,
                    cargo=sha(rust), go=sha(binary), node=sha(asset), generated=sha(p.config))
    r.check("RK-FIXTURE-P", sha(archive) == archive_hash and not p.git("status","--porcelain"), identity)
    parked = binary.with_name(binary.name + ".held")
    binary.rename(parked)
    try:
        refused = admission()
        intact = (not binary.exists() and sha(parked) == identity["go"] and sha(rust) == identity["cargo"]
                  and sha(asset) == identity["node"] and sha(p.config) == identity["generated"])
    finally:
        parked.rename(binary)
    restored = admission()
    broken = refused["reply"]["workspaces"]
    r.check("RK-FIXTURE-N", intact and not refused["ok"] and not refused["early"]
            and refused["reply"]["commit"] == p.commit_id and refused["reply"]["class_a"] == "pass"
            and broken["tools"]["not_stored"] == ["build:1"] and not broken["tools"]["stored"]
            and all(broken[key] == entries[key] for key in ("frontend","nested-engine"))
            and restored == proof and sha(binary) == identity["go"],
            dict(identity=identity, missing=broken["tools"], errors=refused["problems"], restored=restored==proof))
