"""Stateful black-box journeys. Each function owns one warm fixture.

Case names map to the catalogue. A passing phase is narrowly scoped evidence;
it does not automatically qualify every observation linked to its group.
"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import time

from harness import Blocked, Rig, require, sha256


def entry_preflight(run):
    r = Rig(run, "01-entry-preflight")
    try:
        r.write("policy/a.txt", "PASS a\n")
        r.write("policy/b.txt", "PASS b\n")
        r.write("app/source.txt", "product-v1\n")
        ws = {"id": "app", "dir": ".", "kind": "node", "reads": ["app"],
              "b": [r.producer("producer", "app/source.txt", "app.data")]}
        checks = [r.check("check-a", "policy/a.txt"), r.check("check-b", "policy/b.txt")]
        r.config([ws], checks)
        sha = r.commit("valid preflight baseline")
        tree = r.git("rev-parse", "HEAD^{tree}")
        with r.case("C01", "positive", "Pinned floor executes before app checks; preflight executes no producer"):
            ans = r.ci("preflight")
            r.pass_reply(ans)
            require(r.count("standard") == 1, "Pinned floor did not execute once")
            require(r.count("producer") == 0, "Preflight ran producer")
            events = r.events()
            floor_end = [x["time_ns"] for x in events if x["label"] == "standard" and x["kind"] == "end"][0]
            require(all(x["time_ns"] > floor_end for x in events if x["label"].startswith("check-") and x["kind"] == "start"), "App checks started before pinned floor completed")
            require(ans.value.get("commit") == sha and ans.value.get("tree") == tree, "Selected source identity omitted or changed")
        with r.case("C01", "negative", "Changed pinned floor program is refused before any app check or build"):
            before = [r.count(x) for x in ("check-a", "check-b", "producer")]
            original = r.workload.read_bytes()
            try:
                r.workload.write_bytes(original + b"\n# deliberate single-file tamper\n")
                ans = r.ci("preflight")
                require(ans.code != 0 and "not the program the floor pins" in ans.text, "Tamper was not rejected specifically by floor digest: " + ans.text)
                r.no_work(before, ("check-a", "check-b", "producer"))
            finally:
                r.workload.write_bytes(original)
        with r.case("C02", "positive", "Both independent static checks pass in one preflight"):
            ans = r.ci("preflight")
            r.pass_reply(ans)
            require(r.count("check-a") == 1 and r.count("check-b") == 1, "Unchanged passing checks were not retained")
        with r.case("C02", "negative", "One request reports both deliberate static failures and executes no producer"):
            r.write("policy/a.txt", "BAD a\n")
            r.write("policy/b.txt", "BAD b\n")
            r.commit("two independent static failures")
            ans = r.ci("compile")
            require(ans.code == 1 and ans.value.get("status") == "class-a-failed", "Failed outside intended preflight boundary: " + ans.text)
            rows = ans.value.get("class_a", {}).get("checks", [])
            failed = {x.get("id") for x in rows if x.get("status") == "fail"}
            require({"check-a", "check-b"}.issubset(failed), "Did not report both static failures: " + str(rows))
            require(r.count("producer") == 0 and not ans.value.get("jobs"), "Static failure admitted producer work")
        r.write("policy/a.txt", "PASS a\n")
        r.write("policy/b.txt", "PASS b\n")
        sha = r.commit("repair static failures")
        with r.case("B05", "positive", "Public preflight and compile routes are distinct and produce one terminal answer"):
            r.pass_reply(r.ci("preflight"))
            require(r.count("producer") == 0, "Preflight ran a build")
            ans = r.ci("compile")
            r.pass_reply(ans)
            require(r.count("producer") == 1, "Compile did not execute exactly one actual producer")
        with r.case("B05", "negative", "Unknown route is a usage error and runs no workload"):
            before = len(r.events())
            ans = r.ci("definitely-not-a-route")
            require(ans.code == 2, "Unknown route was not a usage error: " + ans.text)
            require(len(r.events()) == before, "Unknown route ran workload")
        with r.case("D01", "positive", "Dirty working copy cannot alter selected committed build bytes or overwrite developer files"):
            r.write("app/source.txt", "DIRTY not selected\n")
            ans = r.ci("compile", "--commit", sha)
            r.pass_reply(ans)
            require(ans.value.get("commit") == sha and r.count("producer") == 1, "Dirty input changed request identity or reran producer")
            require((r.repo / "app/source.txt").read_text() == "DIRTY not selected\n", "Gate overwrote developer working copy")
            product = Path(r.events("producer", "product")[-1]["path"])
            require(product.read_text() == "product-v1\n", "Uncommitted content entered output")
        with r.case("D01", "negative", "Unresolvable source revision is rejected before checks or production"):
            before = len(r.events())
            ans = r.ci("compile", "--commit", "0" * 40)
            require(ans.code != 0 and ("commit" in ans.text.lower() or "revision" in ans.text.lower()), "Unresolved source did not fail at revision selection: " + ans.text)
            require(len(r.events()) == before, "Invalid source ran work")
    finally:
        r.close()


def mixed_reuse(run):
    r = Rig(run, "02-mixed-reuse")
    try:
        for rel, content in (("frontend/input.txt", "web-v1\n"), ("native/input.txt", "native-v1\n"), ("package/format.txt", "format-v1\n")):
            r.write(rel, content)
        ws = {"id": "desktop", "dir": ".", "kind": "node", "reads": ["frontend", "native", "package"],
              "b": [r.producer("frontend", "frontend/input.txt", "web.data", ["frontend"])],
              "build": [r.producer("native-selection-probe", "native/input.txt", "native.data", ["native"])],
              "package": [r.producer("package", "package/format.txt", "package.data", ["frontend", "native", "package"], "bundle", ("web.data", "native.data"))]}
        r.config([ws])
        baseline = r.commit("independent producer inputs and actual package consumer")
        product = None
        with r.case("D02", "positive", "Cold request executes once; identical warm request preserves exact products with zero repeated work", scope="process-reuse-not-Rust-compiler-proof"):
            r.pass_reply(r.ci("package"))
            require([r.count(x) for x in ("frontend", "native-selection-probe", "package")] == [1, 1, 1], "Cold producers ran unexpected times")
            product = Path(r.events("package", "product")[-1]["path"])
            require(product.read_text() == "format-v1\nweb-v1\nnative-v1\n", "Package did not consume actual producer bytes")
            old_hash = sha256(product)
            r.pass_reply(r.ci("package"))
            require([r.count(x) for x in ("frontend", "native-selection-probe", "package")] == [1, 1, 1], "Warm request repeated producer work")
            require(sha256(product) == old_hash, "Warm artifact changed")
        with r.case("D02", "negative", "Tampered stored output is rejected and repaired by rerunning its producer", scope="process-reuse-not-Rust-compiler-proof"):
            require(product is not None, "Positive baseline did not create a product")
            product.write_text("TAMPERED\n")
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 1 and "package:1" in ans.value.get("workspaces", {}).get("desktop", {}).get("not_stored", []), "Artifact tamper was not rejected by stored-output check: " + ans.text)
            before = r.count("package")
            r.pass_reply(r.ci("package"))
            require(r.count("package") == before + 1 and product.read_text() == "format-v1\nweb-v1\nnative-v1\n", "Tampered product was reused or not repaired")
        with r.case("D04", "positive", "Frontend-only edit leaves independent native-labelled producer and bytes unchanged", scope="selection-probe-only; real Rust variant is RUN-D04-P-native"):
            native = Path(r.events("native-selection-probe", "product")[-1]["path"])
            native_hash, native_time = sha256(native), native.stat().st_mtime_ns
            before = r.count("native-selection-probe")
            r.write("frontend/input.txt", "web-v2\n")
            r.commit("frontend-only change")
            r.pass_reply(r.ci("package"))
            require(r.count("native-selection-probe") == before and sha256(native) == native_hash and native.stat().st_mtime_ns == native_time, "Independent native producer was repeated")
            require(product.read_text() == "format-v1\nweb-v2\nnative-v1\n", "Frontend edit did not reach package")
        with r.case("D04", "negative", "Changed native input invalidates that producer; unchanged frontend remains reused", scope="selection-probe-only; real Rust variant is RUN-D04-N-native"):
            before_native, before_front = r.count("native-selection-probe"), r.count("frontend")
            r.write("native/input.txt", "native-v2\n")
            r.commit("native input changed")
            r.pass_reply(r.ci("package"))
            require(r.count("native-selection-probe") == before_native + 1 and r.count("frontend") == before_front, "Input edit was stale-reused or invalidated unrelated frontend")
            require(product.read_text() == "format-v1\nweb-v2\nnative-v2\n", "Package consumed stale native bytes")
        with r.case("H01", "positive", "Stored output lists match independently read package bytes"):
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 0 and not ans.value["workspaces"]["desktop"]["not_stored"], "Passing package not admitted: " + ans.text)
            require(sha256(product) in ans.text, "Stored report omitted actual package hash")
        with r.case("H01", "negative", "A missing producer output is refused even while a package file still exists"):
            native = Path(r.events("native-selection-probe", "product")[-1]["path"])
            native.unlink()
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 1 and "build:1" in ans.value.get("workspaces", {}).get("desktop", {}).get("not_stored", []), "Missing producer was admitted because package exists: " + ans.text)
            r.pass_reply(r.ci("package"))
        with r.case("H03", "positive", "Current successful outputs bind to the exact current commit"):
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 0 and ans.value.get("commit") == r.git("rev-parse", "HEAD"), "Stored output lost source binding")
        with r.case("H03", "negative", "Requesting never-built changed source cannot admit an older output by filename"):
            r.write("native/input.txt", "native-v3\n")
            r.commit("changed source has no qualified output yet")
            # Establish green preflight for this exact commit. Otherwise a
            # missing preflight would reject before output binding is tested.
            r.pass_reply(r.ci("preflight"))
            before = len(r.events())
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 1 and len(r.events()) == before, "Read-only admission built or admitted stale output")
            require(ans.value.get("class_a") == "pass" and "build:1" in ans.value.get("workspaces", {}).get("desktop", {}).get("not_stored", []),
                    "Did not reach stale-source output refusal after valid preflight: " + ans.text)
            r.pass_reply(r.ci("package"))
        with r.case("H04", "positive", "A valid selector returns exactly its requested workspace"):
            ans = r.stored("package", "--workspace", "desktop")
            require(ans.code == 0 and set(ans.value.get("workspaces", {})) == {"desktop"}, "Valid selector widened or vanished")
        with r.case("H04", "negative", "Duplicate valid selectors are rejected without widening selection"):
            before = len(r.events())
            ans = r.stored("package", "--workspace", "desktop", "--workspace", "desktop")
            require(ans.code == 2 and "usage:" in ans.stderr and len(r.events()) == before, "Duplicate-valid selector not rejected as usage error: " + ans.text)
        for value, suffix in (("", "-blank"), ("no-such-workspace", "-unknown")):
            with r.case("H04", "negative", "Invalid selector is refused and performs no work", suffix=suffix):
                before = len(r.events())
                ans = r.stored("package", "--workspace", value)
                expected = "usage:" if not value else "unknown workspace"
                require(ans.code == 2 and expected in ans.stderr and len(r.events()) == before, "Wrong selector refusal: " + ans.text)
    finally:
        r.close()


def required_outcomes(run):
    r = Rig(run, "03-required-outcomes")
    try:
        r.write("app/source.txt", "unchanged product\n")
        r.write("qa/result.txt", "PASS\n")
        ws = {"id": "app", "dir": ".", "kind": "node", "reads": ["app", "qa"],
              "b": [r.producer("producer", "app/source.txt", "app.data", ["app"])],
              "tests": [{"cmd": r.command("test", "required-test", "qa/result.txt"), "reads": ["qa"]}]}
        r.config([ws])
        r.commit("real output-free required test passes")
        product = None
        with r.case("H02", "positive", "Passing output-free required test admits its unchanged producer output"):
            ans = r.ci("compile")
            r.pass_reply(ans)
            require(r.count("required-test") == 1, "Required test body did not execute")
            product = Path(r.events("producer", "product")[-1]["path"])
            stored = r.stored("compile", "--workspace", "app")
            require(stored.code == 0, "Passing complete request not admitted: " + stored.text)
        with r.case("H02", "negative", "Failed output-free test blocks admission although the producer's file and hash are intact"):
            require(product is not None, "Positive control did not produce output")
            before = sha256(product)
            r.write("qa/result.txt", "FAIL\n")
            r.commit("only the required test changes to a failure")
            ans = r.ci("compile")
            require(ans.code == 1 and ans.value.get("final") == "fail", "Test failure did not become terminal failure: " + ans.text)
            require(r.count("producer") == 1 and sha256(product) == before, "Fixture changed producer instead of only its required test")
            require(len(r.events("required-test", "failed")) == 1, "Did not reach deliberate required-test failure")
            stored = r.stored("compile", "--workspace", "app")
            missing = stored.value.get("workspaces", {}).get("app", {}).get("not_stored", [])
            require(stored.code == 1 and "test:1" in missing, "Failed output-free test was ignored by stored admission: " + stored.text)
        with r.case("J01", "positive", "The failing step is identified with its own readable diagnostic log"):
            ans = r.ci("compile")
            require(ans.code == 1, "Failed test unexpectedly passed")
            found = []
            for result in ans.value.get("results", []):
                for step in result.get("steps", []):
                    if step.get("name") == "test:1" and step.get("status") == "fail":
                        found.append(step)
            require(len(found) == 1, "Missing unique failing test step: " + ans.text)
            log = Path(found[0].get("log", ""))
            require(log.is_file() and "fixture-assertion-failed: required-test" in log.read_text(), "Terminal result discarded first failing reason")
        with r.case("J01", "negative", "A deliberately different producer failure reports the producer, not an earlier test's stale reason"):
            r.write("app/source.txt", "FAIL deliberate producer error\n")
            r.write("qa/result.txt", "PASS\n")
            r.commit("producer now fails independently")
            before = r.count("required-test")
            ans = r.ci("compile")
            require(ans.code == 1 and ans.value.get("final") == "fail", "Producer failure not terminal")
            require(r.count("required-test") == before, "Dependent test ran despite producer failure")
            steps = [s for result in ans.value.get("results", []) for s in result.get("steps", [])]
            bad = [s for s in steps if s.get("name") == "b:1" and s.get("status") == "fail"]
            require(len(bad) == 1 and "fixture-producer-failed: producer" in Path(bad[0]["log"]).read_text(), "Wrong or swallowed producer diagnostic")
        with r.case("F02", "positive", "Every returned job ID resolves to its own terminal result"):
            r.write("app/source.txt", "repaired product\n")
            r.commit("repair producer after diagnosed failure")
            ans = r.ci("compile")
            r.pass_reply(ans)
            ids = [x["job"] for x in ans.value.get("jobs", [])]
            require(ids and len(ids) == len(set(ids)), "Expected unique actual jobs")
            for job in ids:
                status = r.call("status", job, "--json")
                require(status.code == 0 and status.value.get("job") == job and status.value.get("status") == "pass", "Returned job does not resolve: " + status.text)
        with r.case("F02", "negative", "Unknown job ID returns an explicit unknown-job answer, never a fabricated pass"):
            ans = r.call("status", "0" * 32, "--json")
            require(ans.value.get("status") in ("unknown", "not-found", "missing") and ans.value.get("job") == "0" * 32,
                    "Unknown job was not explicit: " + ans.text)
    finally:
        r.close()


def go_qa(run):
    r = Rig(run, "04-real-go-qa")
    try:
        if not run.go:
            for group, suffix in (("G02", ""), ("H02", "-skipped-go"), ("C07", "-hidden-go")):
                for polarity in ("positive", "negative"):
                    with r.case(group, polarity, "Real Go QA and compiler boundary", suffix=suffix, scope="real-go"):
                        raise Blocked("No real Go compiler supplied with --go")
            return
        witness = r.root / "qa.jsonl"
        r.env["ACCEPTANCE_QA_WITNESS"] = str(witness)
        r.write("qa/go.mod", "module example.invalid/acceptance\n\ngo 1.21\n")
        r.write("qa/mode.txt", "pass\n")
        r.write("qa/qa_test.go", '''package qa
import("encoding/json";"os";"strings";"testing")
func TestAcceptance(t *testing.T){
 b,e:=os.ReadFile("mode.txt"); if e!=nil {t.Fatal(e)}
 mode:=strings.TrimSpace(string(b))
 raw,_:=json.Marshal(map[string]string{"mode":mode,"commit":os.Getenv("GATE_COMMIT")})
 f,e:=os.OpenFile(os.Getenv("ACCEPTANCE_QA_WITNESS"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{t.Fatal(e)};f.Write(append(raw,'\\n'));f.Close()
 if mode=="fail" {t.Fatal("required-real-go-assertion")}
 if mode=="skip" {t.Skip("required-real-go-test-deliberately-skipped")}
}
''')
        ws = {"id": "qa", "dir": "qa", "kind": "go", "toolchain": run.go_version,
              "reads": ["qa"], "tests": ["go test -count=1 -json ."]}
        r.config([ws])
        r.commit("real Go test baseline")
        with r.case("G02", "positive", "The real Go test body executes and its exact source is admitted", scope="real-go"):
            ans = r.ci("compile", timeout=120)
            r.pass_reply(ans)
            require(witness.exists() and len(witness.read_text().splitlines()) == 1, "Real Go test body did not execute once")
            require(r.stored("compile", "--workspace", "qa").code == 0, "Passing Go QA not admitted")
        with r.case("E03", "positive", "Real Go QA completes while another owner holds the public compile-lane OS lock", suffix="-go-lock", scope="real-go plus actual OS lock; not a real Rust compilation witness"):
            paths = r.call("paths", "--json")
            lane_path = Path(paths.value["compile_lane_lock"])
            lane_path.parent.mkdir(parents=True, exist_ok=True)
            with lane_path.open("a+b") as held:
                if os.name == "nt":
                    import msvcrt
                    held.write(b"0"); held.flush(); held.seek(0)
                    msvcrt.locking(held.fileno(), msvcrt.LK_NBLCK, 1)
                else:
                    import fcntl
                    fcntl.flock(held.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                before = len(witness.read_text().splitlines())
                ans = r.ci("compile", timeout=45)
                r.pass_reply(ans)
                require(len(witness.read_text().splitlines()) == before + 1 and not ans.value.get("jobs"), "Go did not execute independently of occupied compile lane")
                with lane_path.open("a+b") as contender:
                    still_owned = False
                    try:
                        if os.name == "nt":
                            contender.seek(0); msvcrt.locking(contender.fileno(), msvcrt.LK_NBLCK, 1)
                        else:
                            fcntl.flock(contender.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                    except (BlockingIOError, OSError):
                        still_owned = True
                    require(still_owned, "Go QA removed the independent owner's lock")
        with r.case("E03", "negative", "Red preflight stops Go before its actual test body runs", suffix="-go-lock", scope="real-go"):
            r.write("policy.txt", "BAD admission\n")
            r.config([ws], [r.check("qa-admission", "policy.txt")])
            r.commit("preflight fails before independent Go QA")
            before = len(witness.read_text().splitlines())
            ans = r.ci("compile", timeout=45)
            require(ans.code == 1 and ans.value.get("status") == "class-a-failed", "Not rejected by intended Go preflight")
            require(len(witness.read_text().splitlines()) == before and not ans.value.get("go_qa"), "Go QA ran despite red preflight")
            r.config([ws])
            r.commit("restore valid Go admission")
        with r.case("G02", "negative", "A real failing Go assertion is terminal failure and cannot be admitted", scope="real-go"):
            r.write("qa/mode.txt", "fail\n")
            r.commit("single real Go assertion failure")
            ans = r.ci("compile", timeout=120)
            require(ans.code == 1 and ans.value.get("final") == "fail", "Go assertion did not fail request: " + ans.text)
            rows = ans.value.get("go_qa", [])
            require(len(rows) == 1 and rows[0].get("status") == "fail", "Missing actual Go failure result")
            require("required-real-go-assertion" in Path(rows[0]["log"]).read_text(), "Rejected before intended Go assertion")
            require(r.stored("compile", "--workspace", "qa").code == 1, "Failing Go assertion admitted")
        with r.case("H02", "positive", "After repair, real required Go QA is again admitted", suffix="-skipped-go", scope="real-go"):
            r.write("qa/mode.txt", "pass\n")
            r.commit("repair real Go test")
            r.pass_reply(r.ci("compile", timeout=120))
            require(r.stored("compile", "--workspace", "qa").code == 0, "Repaired real Go QA not admitted")
        with r.case("H02", "negative", "A required Go test that executes t.Skip must not qualify as a completed required outcome", suffix="-skipped-go", scope="real-go; target-contract regression may currently fail"):
            r.write("qa/mode.txt", "skip\n")
            r.commit("deliberately skip the only required Go test")
            ans = r.ci("compile", timeout=120)
            require(witness.exists() and json.loads(witness.read_text().splitlines()[-1])["mode"] == "skip", "Did not reach intended Go skip body")
            admission = r.stored("compile", "--workspace", "qa")
            require(ans.code != 0 and ans.value.get("final") != "pass", "Gate accepted a skipped required test as a pass")
            require(admission.code != 0, "Skipped Go QA admitted by stored")
        # A successful authorized compile establishes that the subsequent
        # negative reaches a real compiler, not an unavailable-tool failure.
        r.write("compiler/go.mod", "module example.invalid/compiler\n\ngo 1.21\n")
        r.write("compiler/main.go", "package main\nfunc main(){}\n")
        output = r.root / "unadmitted-go-program"
        with r.case("C07", "positive", "Fixture Go compiler can produce an actual executable before denial control", suffix="-hidden-go", scope="real-go capability control; direct fixture preparation only"):
            p = subprocess.run([run.go, "build", "-o", str(output), "."], cwd=r.repo / "compiler", env=r.env, capture_output=True, text=True, timeout=60)
            require(p.returncode == 0 and output.is_file(), "Real Go capability control failed: " + p.stderr)
            output.unlink()
        with r.case("C07", "negative", "Preflight rejects a hidden real Go compile even when its wrapper swallows the child error", suffix="-hidden-go", scope="real-go"):
            r.write("compiler/main.go", "package main\nvar changed = 47\nfunc main(){println(changed)}\n")
            check = {"id": "hidden-go", "kind": "go", "dir": "compiler", "reads": ["compiler"],
                     "cmd": r.command("hidden-go", "hidden-go", run.go, str(output))}
            # Go checks obtain toolchain context from the declared workspace.
            r.config([{"id": "compiler", "kind": "go", "toolchain": run.go_version, "dir": "compiler", "reads": ["compiler"], "tests": ["go test ."]}], [check])
            r.commit("hidden preflight compiler attempt")
            ans = r.ci("preflight", timeout=90)
            rows = r.events("hidden-go", "compiler-child")
            require(len(rows) == 1, "Did not reach intended hidden compiler call: " + ans.text)
            require(rows[0]["code"] != 0 and "without a lease" in rows[0]["stdout"] + rows[0]["stderr"], "Hidden Go failed for unrelated reason: " + str(rows))
            require(ans.code == 1 and ans.value.get("status") == "class-a-failed" and not output.exists(), "Swallowed compiler refusal became a green preflight: " + ans.text)
    finally:
        r.close()


def recovery(run):
    r = Rig(run, "05-recovery")
    try:
        ready, release = r.root / "ready", r.root / "release"
        r.write("input.txt", "hold-state\n")
        workspace = {"id": "held", "dir": ".", "kind": "node", "reads": ["input.txt"],
                     "b": [{"cmd": r.command("child", "held", ready, release), "reads": ["input.txt"]}]}
        r.config([workspace])
        r.commit("bounded owned work")
        release.write_text("release")
        with r.case("E05", "positive", "An in-budget real step completes within the caller deadline"):
            r.pass_reply(r.ci("compile", timeout=30))
            require(r.count("held") == 1 and r.events("held", "end"), "Positive hold did not actually run")
        with r.case("E05", "negative", "A deliberately held request times out after reaching its body and is not stored as success"):
            release.unlink()
            ready.unlink(missing_ok=True)
            r.write("input.txt", "new-held-state\n")
            r.commit("held work exceeds caller deadline")
            started = time.monotonic()
            ans = r.call("ci", r.repo, "--to", "compile", "--json", "--timeout", "2", timeout=20)
            require(ready.exists(), "Deadline fired before intended workload reached its barrier")
            require(ans.code == 4 and ans.value.get("final") == "timeout", "Deadline classified incorrectly: " + ans.text)
            require(time.monotonic() - started < 15, "Request did not terminate within bounded cleanup interval")
            require(r.stored("compile").code != 0, "Timed out output-free step was admitted")
        with r.case("F03", "positive", "Recovery after a timed-out request releases ownership and permits the corrected request"):
            release.write_text("recovered")
            ans = r.ci("compile", timeout=30)
            r.pass_reply(ans)
            require(r.count("held") == 3, "Cancelled work was reused as success or retried more than once")
        with r.case("F04", "positive", "A real declared parent and child both complete successfully inside one job", scope="owned descendant process containment; no GUI claim"):
            require(r.events("held", "child") and r.events("held-child", "end") and r.events("held", "end"), "Positive control did not execute a real descendant")
        with r.case("F03", "negative", "Running owned work can be cancelled; terminal cancellation cannot be admitted"):
            r.write("input.txt", "cancel-this-owned-work\n")
            r.commit("request to cancel")
            ready.unlink(missing_ok=True)
            Path(str(ready) + ".heartbeat").unlink(missing_ok=True)
            release.unlink()
            r.start_services()
            ans = r.call("run", r.repo, "--to", "compile", "--json")
            jobs = ans.value.get("jobs", [])
            require(ans.code == 0 and len(jobs) == 1, "Owned request was not queued")
            job = jobs[0]["job"]
            r.wait_file(ready)
            r.wait_file(str(ready) + ".heartbeat")
            cancelled = r.call("cancel", job, timeout=20)
            require(cancelled.code == 0 and "cancelled" in cancelled.text, "Owned cancellation failed: " + cancelled.text)
            terminal = r.call("status", job, "--json")
            require(terminal.value.get("status") == "cancelled", "Cancelled job has wrong terminal state: " + terminal.text)
            require(r.stored("compile").code != 0, "Cancelled required work was admitted")
        with r.case("F04", "negative", "After terminal cancellation the real child's independent heartbeat has stopped", scope="owned descendant process containment; no GUI claim"):
            heartbeat = Path(str(ready) + ".heartbeat")
            require(heartbeat.is_file(), "Child never produced its independent heartbeat")
            before = heartbeat.read_bytes()
            # This interval checks quiescence after the terminal event, not a
            # runtime performance or Cargo speed-race assertion.
            time.sleep(.25)
            require(heartbeat.read_bytes() == before, "Descendant still executing after terminal cancellation")
        scheduler_and_trim(r, workspace, ready, release)
    finally:
        r.close()


def scheduler_and_trim(r, held_workspace, ready, release):
    """Extend the already warm recovery fixture through actual broker states.

    These are public broker lifecycle assertions. The Node helper is a real
    running process, but this does not certify a machine-wide Rust compile lane.
    """
    r.write("next/input.txt", "next-baseline\n")
    r.write("cancel/input.txt", "cancel-baseline\n")
    following = {"id": "next", "dir": ".", "kind": "node", "reads": ["next"],
                 "b": [r.producer("next-producer", "next/input.txt", "next.data", ["next"])]}
    cancellable = {"id": "cancel", "dir": ".", "kind": "node", "reads": ["cancel"],
                   "b": [r.producer("cancel-producer", "cancel/input.txt", "cancel.data", ["cancel"])]}
    r.config([held_workspace, following, cancellable])
    release.write_text("baseline release")
    r.commit("establish valid warm scheduler workloads")
    initial = r.call("run", r.repo, "--to", "compile", "--json")
    require(initial.code == 0, "Scheduler baseline not admitted: " + initial.text)
    ids = [row["job"] for row in initial.value.get("jobs", [])]
    if ids:
        complete = r.call("wait", *ids, "--timeout", "15", timeout=20)
        require(complete.code == 0, "Scheduler baseline did not complete: " + complete.text)
    require(r.count("next-producer") == 1 and r.count("cancel-producer") == 1, "Both actual queued producer baselines must execute once")
    product = Path(r.events("next-producer", "product")[-1]["path"])
    with r.case("D08", "positive", "Idle public trim preserves recently used actual products and leaves their admission valid", suffix="-broker", scope="public idle/busy retention behavior; no cross-home native unit eviction proof"):
        before = product.read_bytes()
        ans = r.call("trim", "--days", "14")
        require(ans.code == 0 and "removed" in ans.text, "Idle trim failed: " + ans.text)
        require(product.read_bytes() == before and r.stored("compile", "--workspace", "next").code == 0,
                "Idle trim removed or invalidated fresh actual output")
    r.write("input.txt", "hold while a later request waits\n")
    r.write("next/input.txt", "next-after-held-owner\n")
    r.commit("new work behind a real active broker owner")
    release.unlink()
    ready.unlink(missing_ok=True)
    Path(str(ready) + ".heartbeat").unlink(missing_ok=True)
    first = r.call("run", r.repo, "--to", "compile", "--workspace", "held", "--json")
    require(first.code == 0 and len(first.value.get("jobs", [])) == 1, "First owned workload did not queue")
    first_id = first.value["jobs"][0]["job"]
    r.wait_file(ready)
    r.wait_file(str(ready) + ".heartbeat")
    first_starts = r.count("held")
    with r.case("E01", "positive", "One real held workload has one active job owner in this broker home", suffix="-broker", scope="same broker-home scheduling; not machine-wide native Rust compiler exclusion"):
        ans = r.call("status", first_id, "--json", timeout=5)
        require(ans.code == 0 and ans.value.get("status") == "running", "Held workload lacks running owner: " + ans.text)
        require(r.count("held") == first_starts and not release.exists(), "Active owner was duplicated or released")
    with r.case("F01", "positive", "The real gate and broker answer status while their owned workload remains busy", suffix="-broker", scope="public service liveness under a barrier-held process"):
        ans = r.call("status", "--json", timeout=5)
        require(ans.code == 0 and ans.value.get("gate") is True and ans.value.get("broker") is True,
                "Busy services were reported dead or did not answer: " + ans.text)
        require(r.call("status", first_id, "--json", timeout=5).value.get("status") == "running", "Status check lost running work")
    with r.case("F01", "negative", "A bounded wait timeout cannot cancel or restart the busy job", suffix="-broker", scope="public service liveness and wait semantics"):
        heartbeat = Path(str(ready) + ".heartbeat")
        before = heartbeat.read_bytes()
        ans = r.call("wait", first_id, "--timeout", "1", timeout=5)
        require(ans.code == 4 and first_id in ans.text, "Wait did not reach expected timeout: " + ans.text)
        require(r.call("status", first_id, "--json").value.get("status") == "running" and heartbeat.read_bytes() != before,
                "A wait timeout killed the live workload or stopped its heartbeat")
        require(r.count("held") == first_starts, "Wait timeout restarted the owned workload")
    second = r.call("run", r.repo, "--to", "compile", "--workspace", "next", "--json")
    require(second.code == 0 and len(second.value.get("jobs", [])) == 1, "Later request did not queue: " + second.text)
    second_id = second.value["jobs"][0]["job"]
    with r.case("E01", "negative", "A later real producer cannot begin while this broker still owns the held job", suffix="-broker", scope="same broker-home scheduling; not machine-wide native Rust compiler exclusion"):
        require(second_id != first_id and r.call("status", second_id, "--json").value.get("status") == "queued", "Later request crossed active ownership")
        require(r.count("next-producer") == 1, "Later producer ran before owner release")
        ans = r.call("wait", second_id, "--timeout", "1", timeout=5)
        require(ans.code == 4 and r.count("next-producer") == 1 and r.count("held") == first_starts,
                "Queued work ran early or active work duplicated")
    with r.case("D08", "negative", "Busy public trim refuses before deleting files used by running or queued work", suffix="-broker", scope="public idle/busy retention behavior; no cross-home native unit eviction proof"):
        before = product.read_bytes()
        ans = r.call("trim", "--days", "14", timeout=5)
        require(ans.code == 1 and "queued, running or testing" in ans.text, "Trim did not refuse at intended busy boundary: " + ans.text)
        require(product.read_bytes() == before and r.call("status", first_id, "--json").value.get("status") == "running",
                "Refused trim altered live product or active owner")
    with r.case("E02", "positive", "Releasing the active owner starts the queued request exactly once and produces its selected bytes", suffix="-broker", scope="actual broker queue progression and independent workload counts"):
        release.write_text("allow queued progression")
        ans = r.call("wait", first_id, second_id, "--timeout", "15", timeout=20)
        require(ans.code == 0, "Queued requests did not finish: " + ans.text)
        require(r.count("held") == first_starts and r.count("next-producer") == 2, "Queue duplicated work or failed to progress")
        require(product.read_text() == "next-after-held-owner\n" and r.call("status", second_id, "--json").value.get("status") == "pass",
                "Queue returned stale bytes or missing terminal success")
    with r.case("E02", "negative", "Cancelling a queued request prevents its producer from ever starting and prevents admission", suffix="-broker", scope="actual queued cancellation before execution"):
        r.write("input.txt", "second owner for queue cancellation\n")
        r.write("cancel/input.txt", "must never produce this cancelled output\n")
        r.commit("queue cancellation single fault")
        release.unlink()
        ready.unlink(missing_ok=True)
        first = r.call("run", r.repo, "--to", "compile", "--workspace", "held", "--json")
        first_id = first.value["jobs"][0]["job"]
        r.wait_file(ready)
        queued = r.call("run", r.repo, "--to", "compile", "--workspace", "cancel", "--json")
        require(queued.code == 0 and len(queued.value.get("jobs", [])) == 1, "Cancellation target was not queued")
        queued_id = queued.value["jobs"][0]["job"]
        require(r.call("status", queued_id, "--json").value.get("status") == "queued", "Cancellation did not target a genuinely queued request")
        ans = r.call("cancel", queued_id, timeout=5)
        require(ans.code == 0 and "cancelled queued" in ans.text, "Wrong queued-cancellation result: " + ans.text)
        release.write_text("finish surviving owner")
        require(r.call("wait", first_id, "--timeout", "15", timeout=20).code == 0, "Surviving owner did not finish")
        require(r.call("status", queued_id, "--json").value.get("status") == "cancelled" and r.count("cancel-producer") == 1,
                "Cancelled queued workload executed or became a pass")
        require(r.stored("compile", "--workspace", "cancel").code != 0, "Cancelled queue entry admitted stale baseline output")


JOURNEYS = [entry_preflight, mixed_reuse, required_outcomes, go_qa, recovery]
