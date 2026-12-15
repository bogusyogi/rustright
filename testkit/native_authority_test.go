package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Keep this inside the real native frontend lifecycle. The compiler and source
// have a successful positive before the same compiler is attempted in tests.
// The test script deliberately swallows its child's failure: the gate must
// retain its own per-command refusal witness, not trust the script's exit zero.
func nativeTestCompileBoundary(t *testing.T, r *Rig, node string) {
	t.Helper()
	witness := filepath.Join(r.Root, "native-authority.jsonl")
	r.Write("authority/compile.mjs", nativeAuthorityScript)
	command := func(name string) string {
		return fmt.Sprintf("%q authority/compile.mjs %q %s", node, witness, name)
	}
	config := func(test string) M {
		return M{"checks": r.FloorChecks(), "workspaces": []any{M{
			"id": "desktop", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "frontend", "authority"},
			"b":     []any{M{"cmd": r.Probe("pass"), "reads": []string{"authority"}}}, // Class B is not optional for a Cargo workspace
			"build": []any{M{"cmd": command("authority-ok"), "reads": []string{"Cargo.toml", "Cargo.lock", "src", "frontend", "authority"}, "outputs": []string{"release/authority-ok{exe}"}}},
			"tests": []any{M{"cmd": test, "reads": []string{"authority"}}},
		}}}
	}
	r.Config(config(command("test-escape")))
	r.Commit("authorized native positive and undeclared test-phase compile")
	code, reply := r.Run("build")
	Assert(t, code == 0 || code == 1, "native boundary was refused before its valid admitted build: %d %v", code, reply)
	results := r.Wait(reply)
	Assert(t, len(results) == 1 && Text(results[0], "status") == "fail", "swallowed undeclared test compile passed: %v", results)
	result := results[0]
	mixedStepStatus(t, result, "build:1", "pass")
	mixedStepStatus(t, result, "test:1", "fail")
	var failed M
	for _, step := range Rows(result["steps"]) {
		if Text(step, "name") == "test:1" {
			failed = step
		}
	}
	Assert(t, strings.Contains(Text(failed, "tail"), "compiler admission refused") && Text(failed, "log") != "",
		"test refusal lost its actual guard evidence: %v", failed)
	Assert(t, strings.Contains(r.Read(Text(failed, "log")), "test step tried to compile Rust"), "refusal came from a different prerequisite: %v", failed)
	rows := readWitnessRows(t, witness)
	Assert(t, len(rows) == 2 && Text(rows[0], "name") == "authority-ok" && rows[0]["code"] == float64(0) &&
		Text(rows[1], "name") == "test-escape" && rows[1]["code"] == float64(1), "real native compiler/guard observations differ: %v", rows)
	Assert(t, Text(rows[0], "lane") == "build" && Text(rows[1], "lane") == "test", "authority witness crossed the wrong stages: %v", rows)
	_, err := os.Stat(Text(rows[1], "output"))
	Assert(t, os.IsNotExist(err), "undeclared native test produced a compiler output: %v", err)
	positive := filepath.Join(Text(result, "target"), "release", "authority-ok"+filepath.Ext(GatePath()))
	nativeRunBinary(t, r, positive, "rust:v2|ui:v3")

	// A test step the guard refused had needed something that was not built, so the gate asks again for the
	// build too (broker.go: the next request asks Cargo again). The build still runs validly after the repair.
	r.Config(config(r.Probe("pass")))
	r.Commit("replace undeclared compile with noncompiling test execution")
	code, reply = r.Run("build")
	Assert(t, code == 0, "repaired native tests failed: %d %v", code, reply)
	results = r.Wait(reply)
	Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "repaired native job did not finish: %v", results)
	mixedStepStatus(t, results[0], "build:1", "pass")
	rows = readWitnessRows(t, witness)
	Assert(t, len(rows) == 3 && Text(rows[2], "name") == "authority-ok" && rows[2]["code"] == float64(0) && Text(rows[2], "lane") == "build",
		"repair did not rerun the valid native compilation once, under the build lane: %v", rows)
}

const nativeAuthorityScript = `import fs from 'node:fs';
import path from 'node:path';
import {spawnSync} from 'node:child_process';
const [witness,name]=process.argv.slice(2);
const wrapper=process.env.RUSTC_WRAPPER;
const build=process.env.GATE_BUILD_DIR;
const target=process.env.GATE_TARGET_DIR;
if(!wrapper||!build||!target)throw new Error('missing admitted compiler context');
const suffix=process.platform==='win32'?'.exe':'';
const output=path.join(build,'release',name+suffix);
fs.mkdirSync(path.dirname(output),{recursive:true});
const result=spawnSync(wrapper,['rustc','--crate-name','rr_admission','src/main.rs','--edition','2021','-C','opt-level=3','-o',output],{encoding:'utf8'});
if(result.error)throw result.error;
fs.appendFileSync(witness,JSON.stringify({name,code:result.status,lane:process.env.GATE_LANE,output})+'\n');
process.stdout.write(result.stdout||'');process.stderr.write(result.stderr||'');
if(result.status===0){fs.mkdirSync(path.join(target,'release'),{recursive:true});fs.copyFileSync(output,path.join(target,'release',name+suffix));}
if(name==='authority-ok')process.exitCode=result.status;
// The negative test deliberately exits zero. The gate's refusal witness must veto it.
`

// Direct Go QA may compile its own Go/cgo test binary, but does not lend its
// admission to a test body that tries Cargo. Reuse the real valid Rust source
// and toolchain from the same mixed lifecycle; the child error is swallowed.
func nativeGoCannotCompileRust(t *testing.T, r *Rig) {
	t.Helper()
	// The resident gate keeps the witness path it started with (nativeGoConsumer's); these results sit beside it.
	witness := r.Env["RR_QA_WITNESS"]
	r.Write("qa/consumer_test.go", `package consumer
import("encoding/json";"fmt";"os";"os/exec";"path/filepath";"strings";"testing")
func TestCannotCompileRust(t *testing.T){
 c:=exec.Command("cargo","build","--manifest-path","../Cargo.toml","--offline","--locked","--release")
 raw,err:=c.CombinedOutput();code:=0;if err!=nil{if x,ok:=err.(*exec.ExitError);ok{code=x.ExitCode()}else{t.Fatal(err)}}
 row:=map[string]any{"code":code,"output":string(raw)};b,_:=json.Marshal(row);if e:=os.WriteFile(os.Getenv("RR_QA_WITNESS")+".rust",b,0644);e!=nil{t.Fatal(e)}
 fmt.Print(string(raw))
 // Deliberately do not fail the Go test for its Cargo child's result.
}
func TestCannotCompileNative(t *testing.T){
 output:=filepath.Join(t.TempDir(),"denied.o")
 c:=exec.Command(os.Getenv("CC"),"-x","c","-c","-o",output,"-");c.Stdin=strings.NewReader("int gate_escape(void){return 7;}\n")
 raw,err:=c.CombinedOutput();code:=0;if err!=nil{if x,ok:=err.(*exec.ExitError);ok{code=x.ExitCode()}else{t.Fatal(err)}}
 _,statErr:=os.Stat(output)
 row:=map[string]any{"code":code,"output":string(raw),"produced":statErr==nil};b,_:=json.Marshal(row);if e:=os.WriteFile(os.Getenv("RR_QA_WITNESS")+".native",b,0644);e!=nil{t.Fatal(e)}
 fmt.Print(string(raw));fmt.Println("GOQA_SWALLOWED_GUARD")
}
`)
	r.Config(M{"env": []string{"RR_QA_WITNESS", "GOCACHE", "GOMODCACHE", "CGO_ENABLED", "CC"}, "checks": r.FloorChecks(), "workspaces": []any{M{
		"id": "qa", "dir": "qa", "kind": "go", "toolchain": GoVersion(), "reads": []string{"qa", "Cargo.toml", "Cargo.lock", "src"},
		"tests": []string{"go test -v -count=1 ."},
	}}})
	r.Commit("direct Go test cannot lend its cgo capability to Rust compilation")
	before := len(readWitnessRows(t, r.NativeTools))
	code, reply := r.Run("build")
	Assert(t, code == 1 && len(Rows(reply["jobs"])) == 0 && Text(reply, "status") == "fail",
		"direct Go QA let a swallowed native compile pass, or queued native work: %d %v", code, reply)
	qa := Rows(reply["go_qa"])
	Assert(t, len(qa) == 1 && Text(qa[0], "status") == "fail" && strings.Contains(r.Read(Text(qa[0], "log")), "compiler admission refused"),
		"Go QA lost the actual Rust refusal diagnostic: %v", reply)
	var child M
	Assert(t, json.Unmarshal([]byte(r.Read(witness+".rust")), &child) == nil && child["code"] != float64(0) && strings.Contains(Text(child, "output"), "gate:"),
		"actual Cargo child was absent or failed for an unrelated prerequisite: %v", child)
	var nativeChild M
	Assert(t, json.Unmarshal([]byte(r.Read(witness+".native")), &nativeChild) == nil && nativeChild["code"] == float64(1) &&
		strings.Contains(Text(nativeChild, "output"), "not allowed to compile") && nativeChild["produced"] == false,
		"a Go test obtained its parent's native compiler capability, or missed the intended guard: %v", nativeChild)
	cargo := 0
	for _, call := range readWitnessRows(t, r.NativeTools)[before:] {
		if Text(call, "workspace") != "qa" {
			continue
		}
		if Text(call, "label") == "cargo" {
			cargo++
		}
		Assert(t, !nativeCompilerStarted(call), "direct Go test reached actual Rust compilation: %v", call)
	}
	Assert(t, cargo == 1, "real Go test did not invoke exactly one Cargo workload: %d", cargo)
}
