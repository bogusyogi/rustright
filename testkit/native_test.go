package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// One owner starts the stand-in, gate and broker once. Each client has its
// own repository and witnesses. Only the broker schedules the compile lane.
// Go runs the owner's cleanup after both parallel clients have finished.
func TestNativeCargo(t *testing.T) {
	RequireLane(t, "native")
	RequireCargo(t)
	t.Parallel()
	owner := newRig(t, "admitted", true)
	// Resident services keep the environment they start with, and the step list declares these variables (they
	// are in its keys): the Go consumer's witness file (named again by nativeGoConsumer, in the frontend
	// scenario's own folder) and cgo's settings are given to them before they start, as the clients have them.
	owner.Env["RR_QA_WITNESS"] = filepath.Join(owner.Root, "frontend", "native-go-witness.jsonl")
	nativeRequireCgo(t, owner)
	nativeServices(t, owner)
	for _, scenario := range []struct {
		name string
		run  func(*testing.T, *Rig)
	}{
		{"frontend", nativeFrontendRustInvalidation},
		{"reuse", nativeCrossWorkspaceReuse},
		{"rustup-progress", nativeRustupProgress},
	} {
		scenario := scenario
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(owner.Root, scenario.name)
			r := &Rig{T: t, Root: root, Repo: filepath.Join(root, "repo"),
				Home: owner.Home, CargoHome: owner.CargoHome, Bin: owner.Bin,
				Ledger: filepath.Join(root, "events.jsonl"), Env: maps.Clone(owner.Env), Door: owner.Door, NativeTools: owner.NativeTools}
			r.Env["GATE_TEST_LEDGER"] = r.Ledger
			if err := os.MkdirAll(r.Repo, 0755); err != nil {
				t.Fatal(err)
			}
			r.Git("init", "-q")
			scenario.run(t, r)
		})
	}
}

func nativeFrontendRustInvalidation(t *testing.T, r *Rig) {
	r.Write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\nprofile = \"minimal\"\n") // every app pins its Rust (standard P2); a machine's default stable may be older
	r.Write("Cargo.toml", "[package]\nname = \"rr_native\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[workspace]\n")
	r.Write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"rr_native\"\nversion = \"0.1.0\"\n")
	r.Write("src/main.rs", "fn main() { println!(\"rust:v1\"); }\n")
	r.Write("frontend/ui.txt", "ui:v1\n")
	node := nativeNode(t)
	nativeRequireCgo(t, r)
	r.Write("frontend/build.mjs", nativeFrontendScript)
	r.Write("tools/cargo.mjs", nativeCargoWrapper)
	qa := nativeGoConsumer(r)
	r.Write("qa/expected-rust.txt", "rust:v1\n")
	config := func(embedded bool) M {
		reads := []string{"Cargo.toml", "Cargo.lock", "src", "tools"}
		if embedded {
			// include_str! makes this an actual Rust compiler input. Excluding
			// it would be an incorrect declaration, not a valid optimization.
			reads = append(reads, "frontend")
		}
		return M{
			"env":    []string{"RR_QA_WITNESS", "GOCACHE", "GOMODCACHE", "CGO_ENABLED", "CC"},
			"checks": r.FloorChecks(),
			"workspaces": []any{qa, M{
				"id": "desktop", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "frontend", "tools"},
				"b": []any{M{"cmd": fmt.Sprintf("%q frontend/build.mjs %q", node, r.Ledger),
					"reads": []string{"frontend"}, "outputs": []string{"web/ui.txt", "web/app.mjs"}}},
				// A Node executable can intentionally launch Cargo. The declared
				// cargo capability, not command-name guessing, admits its children.
				"build": []any{M{"cmd": fmt.Sprintf("%q tools/cargo.mjs", node),
					"reads": reads, "outputs": []string{"release/rr_native{exe}"}}},
			}},
		}
	}
	r.Config(config(false))
	r.Commit("frontend assets are independent of the tiny Rust executable")

	_, results := mixedRun(t, r, "build")
	result := mixedOneResult(t, results)
	artifacts := nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	binary := nativeExecutable(t, artifacts, "rr_native")
	nativeUnder(t, binary, Text(result, "target"))
	nativeRunBinary(t, r, binary, "rust:v1")
	nativeRunFrontend(t, r, node, Text(result, "target"), "ui:v1")
	nativeGoWitness(t, r, "rust:v1", "ui:v1")
	rustBefore := mixedFileEvidence(t, binary)
	Assert(t, r.Count("native-frontend") == 1, "first frontend step did not execute exactly once")
	mixedWarm(t, r, "build")

	// Even a configuration with a blank ID cannot make a blank selector valid.
	// Require the CLI usage refusal before repository lookup.
	for _, id := range []string{"", "  "} {
		code, _, stderr := r.Exec("stored", filepath.Join(r.Root, "absent"), "--workspace", id)
		Assert(t, code == 2 && strings.Contains(stderr, "usage: gate stored"), "blank selector reached repository lookup: %s", stderr)
	}
	// Exercise stored against a passing commit. A failed Class A would mask a missing selector.
	for _, args := range [][]string{
		{"--workspace", "desktpo"},
		{"--workspace="},
		{"--workspace", "  "},
		// Both selectors must be independently valid: an unknown first
		// selector would mask a missing duplicate-selector check.
		{"--workspace", "desktop", "--workspace", "desktop"},
		{"--workspace=desktop", "--workspace=desktop"},
	} {
		code, stdout, stderr := r.Exec(append([]string{"stored", ".", "--to", "build"}, args...)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "workspace") {
			t.Fatalf("stored %q: expected refusal, got %d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
	for _, args := range [][]string{nil, {"--workspace", "desktop"}} {
		code, stdout, stderr := r.Exec(append([]string{"stored", ".", "--to", "build"}, args...)...)
		var reply struct {
			ClassA     string `json:"class_a"`
			Workspaces map[string]struct {
				Stored []struct {
					Step string            `json:"step"`
					Sums map[string]string `json:"sha256"`
				} `json:"stored"`
			} `json:"workspaces"`
		}
		if err := json.Unmarshal([]byte(stdout), &reply); err != nil || code != 0 ||
			reply.ClassA != "pass" || len(reply.Workspaces["desktop"].Stored) == 0 {
			t.Fatalf("stored %q: expected desktop output, got %d %s %s (decode: %v)", args, code, stdout, stderr, err)
		}
		matched := false
		for _, entry := range reply.Workspaces["desktop"].Stored {
			for name, sum := range entry.Sums {
				if entry.Step == "build:1" && filepath.Base(name) == filepath.Base(binary) && sum == fmt.Sprintf("%x", rustBefore.SHA256) {
					matched = true
				}
			}
		}
		Assert(t, matched, "stored %q: missing the build:1 executable digest", args)
	}

	// An independent frontend edit must not even launch the Cargo build step.
	// Check its disposition, absence of Cargo artifact events, independent file
	// evidence, and actual executable behavior rather than one cache-hit flag.
	r.Write("frontend/ui.txt", "ui:v2\n")
	r.Commit("independent frontend-only edit")
	beforeNative := len(readWitnessRows(t, r.NativeTools))
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "cached")
	Assert(t, len(nativeArtifacts(t, r, results)) == 0, "frontend-only request produced Cargo artifact events")
	for _, call := range nativeToolCalls(t, r, Text(result, "snapshot"), beforeNative) {
		Assert(t, !nativeCompilerStarted(call), "frontend-only edit reached a real Rust compilation: %v", call)
	}
	Assert(t, r.Count("native-frontend") == 2, "changed frontend did not execute exactly once")
	Assert(t, mixedFileEvidence(t, binary) == rustBefore, "frontend-only edit rewrote the Rust executable")
	mixedOutput(t, r, Text(result, "target"), "web/ui.txt", "ui:v2\n")
	nativeRunBinary(t, r, binary, "rust:v1")
	nativeRunFrontend(t, r, node, Text(result, "target"), "ui:v2")
	nativeGoWitness(t, r, "rust:v1", "ui:v2")

	r.Write("src/main.rs", "fn main() { println!(\"rust:v2\"); }\n")
	r.Write("qa/expected-rust.txt", "rust:v2\n")
	r.Commit("Rust-only source edit")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "cached")
	mixedStepStatus(t, result, "build:1", "pass")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	binary = nativeExecutable(t, artifacts, "rr_native")
	nativeRunBinary(t, r, binary, "rust:v2")
	nativeGoWitness(t, r, "rust:v2", "ui:v2")
	Assert(t, mixedFileEvidence(t, binary).SHA256 != rustBefore.SHA256, "Rust edit left the old executable bytes")
	Assert(t, r.Count("native-frontend") == 2, "Rust-only edit reran the independent frontend")

	// Negative control: once Rust embeds the asset, a frontend edit is also a
	// Rust input edit. Both the declaration and executable behavior must reflect
	// that dependency; unconditional frontend exclusion would fail this phase.
	r.Write("src/main.rs", "fn main() { println!(\"rust:v2|{}\", include_str!(\"../frontend/ui.txt\").trim()); }\n")
	r.Write("qa/expected-rust.txt", "rust:v2|ui:v2\n")
	r.Config(config(true))
	r.Commit("Rust explicitly embeds the frontend asset")
	_, results = mixedRun(t, r, "build")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	nativeRunBinary(t, r, nativeExecutable(t, artifacts, "rr_native"), "rust:v2|ui:v2")
	nativeGoWitness(t, r, "rust:v2|ui:v2", "ui:v2")

	r.Write("frontend/ui.txt", "ui:v3\n")
	r.Write("qa/expected-rust.txt", "rust:v2|ui:v3\n")
	r.Commit("embedded frontend input changes")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "pass")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	nativeRunBinary(t, r, nativeExecutable(t, artifacts, "rr_native"), "rust:v2|ui:v3")
	nativeRunFrontend(t, r, node, Text(result, "target"), "ui:v3")
	nativeGoWitness(t, r, "rust:v2|ui:v3", "ui:v3")
	Assert(t, r.Count("native-frontend") == 3, "embedded frontend edit did not run exactly once")
	mixedWarm(t, r, "build")
	nativeTestCompileBoundary(t, r, node)
	nativeNodeScope(t, r, node)
	nativeGoCannotCompileRust(t, r)
}

func nativeNode(t *testing.T) string {
	t.Helper()
	if node := os.Getenv("RR_NODE_BIN"); node != "" {
		return node
	}
	node, err := exec.LookPath("node")
	Assert(t, err == nil, "native mixed-language acceptance requires real Node: %v", err)
	return node
}

func nativeRequireCgo(t *testing.T, r *Rig) {
	t.Helper()
	c := exec.Command("go", "env", "-json", "CGO_ENABLED", "CC")
	c.Dir, c.Env = r.Repo, r.envList()
	raw, err := c.CombinedOutput()
	var config map[string]string
	Assert(t, err == nil && json.Unmarshal(raw, &config) == nil && config["CGO_ENABLED"] == "1",
		"native mixed-language qualification requires working cgo, not a skipped positive: %v %s", err, raw)
	compiler := config["CC"]
	_, err = exec.LookPath(compiler)
	if err != nil && len(strings.Fields(compiler)) > 0 {
		_, err = exec.LookPath(strings.Fields(compiler)[0])
	}
	Assert(t, compiler != "" && err == nil, "native qualification requires Go's actual C compiler %q: %v", compiler, err)
	r.Env["CGO_ENABLED"], r.Env["CC"] = "1", compiler
}

const nativeFrontendScript = `import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
const input = fs.readFileSync('frontend/ui.txt');
const target = process.env.GATE_TARGET_DIR;
if (!target) throw new Error('missing admitted output target');
const ledger = process.argv[2];
const event = kind => fs.appendFileSync(ledger, JSON.stringify({kind,label:'native-frontend',pid:process.pid,target,input_sha256:crypto.createHash('sha256').update(input).digest('hex')})+'\n');
event('start');
fs.mkdirSync(path.join(target,'web'),{recursive:true});
fs.writeFileSync(path.join(target,'web/ui.txt'),input);
fs.writeFileSync(path.join(target,'web/app.mjs'),'export default '+JSON.stringify(input.toString().trim())+';\n');
event('end');
`

const nativeCargoWrapper = `import {spawnSync} from 'node:child_process';
const result=spawnSync('cargo',['build','--offline','--locked','--release','--message-format=json-render-diagnostics'],{stdio:'inherit'});
if(result.error)throw result.error;
process.exitCode=process.argv.includes('--swallow')?0:result.status;
`

func nativeRunFrontend(t *testing.T, r *Rig, node, target, want string) {
	t.Helper()
	code, stdout, stderr := enforcementExec(t, r, node, "--input-type=module", "-e",
		"import{pathToFileURL}from'node:url';console.log((await import(pathToFileURL(process.argv[1]).href)).default)", filepath.Join(target, "web", "app.mjs"))
	Assert(t, code == 0 && strings.TrimSpace(stdout) == want, "execute actual frontend product: %d %s%s", code, stdout, stderr)
}

func nativeGoConsumer(r *Rig) M {
	r.T.Helper()
	r.Env["RR_QA_WITNESS"] = filepath.Join(r.Root, "native-go-witness.jsonl")
	r.Write("qa/go.mod", "module example.invalid/native-consumer\n\ngo 1.21\n")
	r.Write("qa/native.go", "package consumer\n/*\nstatic int rr_native_value(void) { return 7; }\n*/\nimport \"C\"\nfunc nativeValue() int { return int(C.rr_native_value()) }\n")
	r.Write("qa/consumer_test.go", strings.ReplaceAll(`package consumer
import("encoding/json";"os";"os/exec";"path/filepath";"runtime";"strconv";"strings";"testing")
func TestProducts(t *testing.T){
 if nativeValue()!=7{t.Fatal("actual cgo product returned the wrong value")}
 suffix:="";if runtime.GOOS=="windows"{suffix=".exe"}
 got,e:=exec.Command(filepath.Join(".gate-inputs","desktop","release","rr_native"+suffix)).Output();if e!=nil{t.Fatal(e)}
 want,e:=os.ReadFile("expected-rust.txt");if e!=nil{t.Fatal(e)}
 if strings.TrimSpace(string(got))!=strings.TrimSpace(string(want)){t.Fatalf("actual Rust output %q, want %q",got,want)}
 ui,e:=os.ReadFile(filepath.Join(".gate-inputs","desktop","web","ui.txt"));if e!=nil{t.Fatal(e)}
 source,e:=os.ReadFile(filepath.Join("..","frontend","ui.txt"));if e!=nil{t.Fatal(e)}
 if string(ui)!=string(source){t.Fatalf("actual frontend %q, want committed %q",ui,source)}
 auth,e:=exec.Command(__GATE__,"authorize","--operation","compile").CombinedOutput();authCode:=0;if e!=nil{if x,ok:=e.(*exec.ExitError);ok{authCode=x.ExitCode()}else{t.Fatal(e)}}
 row:=map[string]string{"rust":strings.TrimSpace(string(got)),"frontend":strings.TrimSpace(string(ui)),"commit":os.Getenv("GATE_COMMIT"),"lease":os.Getenv("GATE_LEASE"),"authority":string(auth),"authority_code":strconv.Itoa(authCode),"jobs":os.Getenv("GATE_JOBS"),"cargo_jobs":os.Getenv("CARGO_BUILD_JOBS"),"target":os.Getenv("GATE_TARGET_DIR"),"build":os.Getenv("GATE_BUILD_DIR")}
 raw,_:=json.Marshal(row);f,e:=os.OpenFile(os.Getenv("RR_QA_WITNESS"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0644);if e!=nil{t.Fatal(e)}
 if _,e=f.Write(append(raw,'\n'));e!=nil{t.Fatal(e)};if e=f.Close();e!=nil{t.Fatal(e)}
}
`, "__GATE__", fmt.Sprintf("%q", GatePath())))
	return M{"id": "qa", "dir": "qa", "kind": "go", "toolchain": GoVersion(), "reads": []string{"qa", "frontend/ui.txt"},
		"tests":  []string{"go test -count=1 ."},
		"inputs": []any{M{"workspace": "desktop", "output": "release/rr_native{exe}"}, M{"workspace": "desktop", "output": "web/ui.txt"}}}
}

func nativeGoWitness(t *testing.T, r *Rig, rust, frontend string) {
	t.Helper()
	rows := readWitnessRows(t, r.Env["RR_QA_WITNESS"])
	Assert(t, len(rows) > 0, "actual Go consumer produced no independent witness")
	row := rows[len(rows)-1]
	Assert(t, Text(row, "rust") == rust && Text(row, "frontend") == frontend && Text(row, "commit") == r.Git("rev-parse", "HEAD"),
		"real Go consumer observed wrong/native-unqualified products or compile authority: %v", row)
	assertGoNoRustAuthority(t, row)
}

func nativeCrossWorkspaceReuse(t *testing.T, r *Rig) {
	r.Write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\nprofile = \"minimal\"\n") // every app pins its Rust (standard P2); a machine's default stable may be older
	r.Write("shared/Cargo.toml", "[package]\nname = \"rr_shared\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.Write("shared/src/lib.rs", "pub fn value() -> u32 { 7 }\n")
	var workspaces []any
	for _, name := range []string{"one", "two"} {
		crate := "rr_" + name
		r.Write(name+"/Cargo.toml", fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nrr_shared = { path = \"../shared\" }\n\n[workspace]\n", crate))
		ownLock := fmt.Sprintf("[[package]]\nname = %q\nversion = \"0.1.0\"\ndependencies = [\"rr_shared\"]\n", crate)
		sharedLock := "[[package]]\nname = \"rr_shared\"\nversion = \"0.1.0\"\n"
		if crate < "rr_shared" {
			r.Write(name+"/Cargo.lock", "version = 4\n\n"+ownLock+"\n"+sharedLock)
		} else {
			r.Write(name+"/Cargo.lock", "version = 4\n\n"+sharedLock+"\n"+ownLock)
		}
		r.Write(name+"/src/main.rs", fmt.Sprintf("fn main() { println!(\"%s:{}\", rr_shared::value()); }\n", name))
		workspaces = append(workspaces, M{
			"id": name, "dir": name, "reads": []string{name, "shared"},
			"b": []any{M{"cmd": r.Probe("env", filepath.Join(r.Root, name+"-environment.json"),
				"CARGO_BUILD_BUILD_DIR", "CARGO_TARGET_DIR", "GATE_BUILD_DIR", "GATE_TARGET_DIR"),
				"reads": []string{name + "/Cargo.toml"}}},
			"build": []any{M{"cmd": nativeCargoCommand,
				"reads": []string{name, "shared"}, "outputs": []string{"release/" + crate + "{exe}"}}},
		})
	}
	r.Config(M{"checks": r.FloorChecks(), "workspaces": workspaces})
	r.Commit("two independent Cargo roots with one identical shared source dependency")

	_, firstResults := mixedRun(t, r, "build", "--workspace", "one")
	first := mixedOneResult(t, firstResults)
	firstArtifacts := nativeArtifacts(t, r, firstResults)
	nativeCompiled(t, firstArtifacts, "rr_one", "rr_shared")
	firstBinary := nativeExecutable(t, firstArtifacts, "rr_one")
	nativeUnder(t, firstBinary, Text(first, "target"))
	nativeRunBinary(t, r, firstBinary, "one:7")
	sharedFirst := nativeLibrary(t, firstArtifacts, "rr_shared")
	sharedBefore := mixedFileEvidence(t, sharedFirst)

	_, secondResults := mixedRun(t, r, "build", "--workspace", "two")
	second := mixedOneResult(t, secondResults)
	secondArtifacts := nativeArtifacts(t, r, secondResults)
	nativeCompiled(t, secondArtifacts, "rr_two")
	nativeFresh(t, secondArtifacts, "rr_shared")
	secondBinary := nativeExecutable(t, secondArtifacts, "rr_two")
	nativeUnder(t, secondBinary, Text(second, "target"))
	nativeRunBinary(t, r, secondBinary, "two:7")
	sharedSecond := nativeLibrary(t, secondArtifacts, "rr_shared")
	Assert(t, filepath.Clean(sharedFirst) == filepath.Clean(sharedSecond),
		"workspaces did not consume the same shared library: %s versus %s", sharedFirst, sharedSecond)
	Assert(t, mixedFileEvidence(t, sharedSecond) == sharedBefore,
		"second workspace rewrote a dependency already compiled for the first")

	firstEnv := nativeEnvironment(t, r, "one")
	secondEnv := nativeEnvironment(t, r, "two")
	buildDir := r.Paths()["build_dir"]
	for name, env := range map[string]map[string]string{"one": firstEnv, "two": secondEnv} {
		Assert(t, filepath.Clean(env["CARGO_BUILD_BUILD_DIR"]) == filepath.Clean(buildDir) &&
			filepath.Clean(env["GATE_BUILD_DIR"]) == filepath.Clean(buildDir),
			"%s did not receive the one shared build directory: %v", name, env)
		Assert(t, env["CARGO_TARGET_DIR"] != "" && env["CARGO_TARGET_DIR"] == env["GATE_TARGET_DIR"],
			"%s did not receive a consistent output directory: %v", name, env)
	}
	Assert(t, firstEnv["CARGO_TARGET_DIR"] != secondEnv["CARGO_TARGET_DIR"], "workspaces share writable final outputs")
	Assert(t, firstEnv["CARGO_TARGET_DIR"] == Text(first, "target") && secondEnv["CARGO_TARGET_DIR"] == Text(second, "target"),
		"reported targets differ from the environment actually given to steps")
	nativeUnder(t, sharedFirst, buildDir)
	mixedWarm(t, r, "build")

	// A real shared-source change invalidates both consumers. There is still one
	// dependency compilation across their two jobs, followed by real new outputs.
	r.Write("shared/src/lib.rs", "pub fn value() -> u32 { 9 }\n")
	r.Commit("shared Rust dependency changes")
	_, changedResults := mixedRun(t, r, "build")
	Assert(t, len(changedResults) == 2, "shared dependency edit did not schedule both consumers: %v", changedResults)
	changedArtifacts := nativeArtifacts(t, r, changedResults)
	nativeCompiled(t, changedArtifacts, "rr_one", "rr_shared", "rr_two")
	nativeFresh(t, changedArtifacts, "rr_shared")
	for name, env := range map[string]map[string]string{"one": firstEnv, "two": secondEnv} {
		binary := nativeExecutable(t, changedArtifacts, "rr_"+name)
		nativeUnder(t, binary, env["CARGO_TARGET_DIR"])
		nativeRunBinary(t, r, binary, name+":9")
	}
	mixedWarm(t, r, "build")
	nativeCrossHomeReuse(t, r)
}

const nativeCargoCommand = "cargo build --offline --locked --release --message-format=json-render-diagnostics"

// Two homes keep private outputs but consume the same real registry unit. A
// local directory source makes this deterministic and needs no network. The
// existing local-path dependency test above retains the distinct identity case.
func nativeCrossHomeReuse(t *testing.T, first *Rig) {
	t.Helper()
	registry := filepath.Join(first.Root, "registry")
	pkg := filepath.Join(registry, "rr_cross_home_dep-1.0.0")
	for path, body := range map[string]string{
		"Cargo.toml":           "[package]\nname = \"rr_cross_home_dep\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs":           "pub fn value() -> u32 { 13 }\n",
		".cargo-checksum.json": "{\"files\":{}}\n",
	} {
		full := filepath.Join(pkg, filepath.FromSlash(path))
		Assert(t, os.MkdirAll(filepath.Dir(full), 0o755) == nil && os.WriteFile(full, []byte(body), 0o644) == nil,
			"create controlled registry source %s", full)
	}
	second := NewRig(t, "admitted")
	second.Env, second.CargoHome, second.Door = maps.Clone(first.Env), first.CargoHome, first.Door
	second.Env["GATE_HOME"], second.Env["GATE_TEST_LEDGER"] = second.Home, second.Ledger
	nativeServices(t, second)
	paths, otherPaths := first.Paths(), second.Paths()
	for _, key := range []string{"build_dir", "local_identities_file", "unit_use_dir", "compile_lane_lock"} {
		Assert(t, paths[key] == otherPaths[key], "different gate homes received different %s: %v %v", key, paths, otherPaths)
	}
	Assert(t, first.Home != second.Home && paths["builds_dir"] != otherPaths["builds_dir"], "cross-home fixture did not isolate final outputs")
	var sharedFile string
	var sharedEvidence mixedFileState
	var firstTarget string
	for i, r := range []*Rig{first, second} {
		name := fmt.Sprintf("rr_cross_home_%d", i+1)
		r.Write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\nprofile = \"minimal\"\n")
		r.Write(".cargo/config.toml", fmt.Sprintf("[source.crates-io]\nreplace-with = \"qualified-local-source\"\n\n[source.qualified-local-source]\ndirectory = %q\n", filepath.ToSlash(registry)))
		r.Write(name+"/Cargo.toml", fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nrr_cross_home_dep = \"1\"\n\n[workspace]\n", name))
		r.Write(name+"/src/main.rs", "fn main() { println!(\"{}\", rr_cross_home_dep::value()); }\n")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		lock := exec.CommandContext(ctx, "cargo", "generate-lockfile", "--offline")
		lock.Dir, lock.Env = filepath.Join(r.Repo, name), r.envList()
		out, err := lock.CombinedOutput()
		cancel()
		Assert(t, err == nil, "resolve the controlled registry lock without compilation: %v\n%s", err, out)
		r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{M{
			"id": name, "dir": name, "reads": []string{name, ".cargo"},
			// Class B is not optional for a Cargo workspace; this step compiles nothing.
			"b":     []any{M{"cmd": r.Probe("env", filepath.Join(r.Root, name+"-environment.json"), "GATE_BUILD_DIR"), "reads": []string{name + "/Cargo.toml"}}},
			"build": []any{M{"cmd": nativeCargoCommand, "reads": []string{name, ".cargo"}, "outputs": []string{"release/" + name + "{exe}"}}},
		}}})
		r.Commit("compile one consumer of the same controlled registry unit in this home")
		_, results := mixedRun(t, r, "build")
		result := mixedOneResult(t, results)
		artifacts := nativeArtifacts(t, r, results)
		library := nativeLibrary(t, artifacts, "rr_cross_home_dep")
		nativeUnder(t, library, paths["build_dir"])
		binary := nativeExecutable(t, artifacts, name)
		nativeUnder(t, binary, Text(result, "target"))
		nativeRunBinary(t, r, binary, "13")
		if i == 0 {
			nativeCompiled(t, artifacts, name, "rr_cross_home_dep")
			sharedFile, sharedEvidence, firstTarget = library, mixedFileEvidence(t, library), Text(result, "target")
		} else {
			nativeCompiled(t, artifacts, name)
			nativeFresh(t, artifacts, "rr_cross_home_dep")
			Assert(t, filepath.Clean(library) == filepath.Clean(sharedFile) && mixedFileEvidence(t, library) == sharedEvidence,
				"second gate home rewrote or changed the compatible shared compiler unit")
			Assert(t, Text(result, "target") != firstTarget, "different homes share writable final outputs")
		}
		mixedWarm(t, r, "build")
	}
}

func nativeServices(t *testing.T, r *Rig) {
	t.Helper()
	nativeObserveTools(t, r)
	if r.Door != nil {
		// The actual hosted launcher uses one-shot gate ci. It installs the
		// guard itself and must not compete with a resident owner in this home.
		return
	}
	code, stdout, stderr := r.Exec("standin", "install")
	Assert(t, code == 0, "install isolated compiler stand-in: %d %s %s", code, stdout, stderr)
	r.StartServices()
}

type nativeCargoArtifact struct {
	Reason string `json:"reason"`
	Target struct {
		Name string   `json:"name"`
		Kind []string `json:"kind"`
	} `json:"target"`
	Filenames  []string `json:"filenames"`
	Executable string   `json:"executable"`
	Fresh      *bool    `json:"fresh"`
}

func nativeArtifacts(t *testing.T, r *Rig, results []M) []nativeCargoArtifact {
	t.Helper()
	var out []nativeCargoArtifact
	for _, result := range results {
		for _, step := range Rows(result["steps"]) {
			path := Text(step, "log")
			if path == "" {
				continue
			}
			for _, line := range strings.Split(r.Read(path), "\n") {
				var artifact nativeCargoArtifact
				if json.Unmarshal([]byte(line), &artifact) == nil && artifact.Reason == "compiler-artifact" {
					Assert(t, artifact.Fresh != nil && artifact.Target.Name != "", "incomplete Cargo artifact in %s: %s", path, line)
					out = append(out, artifact)
				}
			}
		}
	}
	return out
}

func nativeCompiled(t *testing.T, artifacts []nativeCargoArtifact, want ...string) {
	t.Helper()
	// Preserve duplicates: compiling the same crate twice must fail the count.
	var got []string
	for _, artifact := range artifacts {
		if !*artifact.Fresh {
			got = append(got, artifact.Target.Name)
		}
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	Assert(t, slices.Equal(got, expected),
		"Cargo compiler-artifact records: compiled=%v, want=%v; artifacts=%v", got, expected, artifacts)
}

func nativeFresh(t *testing.T, artifacts []nativeCargoArtifact, crate string) {
	t.Helper()
	n := 0
	for _, artifact := range artifacts {
		if artifact.Target.Name == crate && *artifact.Fresh {
			n++
		}
	}
	Assert(t, n == 1, "Cargo reported %s reused %d times, want once: %v", crate, n, artifacts)
}

func nativeExecutable(t *testing.T, artifacts []nativeCargoArtifact, crate string) string {
	t.Helper()
	for _, artifact := range artifacts {
		if artifact.Target.Name == crate && artifact.Executable != "" {
			return artifact.Executable
		}
	}
	t.Fatalf("Cargo did not emit executable %s: %v", crate, artifacts)
	return ""
}

func nativeLibrary(t *testing.T, artifacts []nativeCargoArtifact, crate string) string {
	t.Helper()
	for _, artifact := range artifacts {
		if artifact.Target.Name == crate {
			for _, path := range artifact.Filenames {
				if strings.HasSuffix(path, ".rlib") {
					return path
				}
			}
		}
	}
	t.Fatalf("Cargo did not emit library %s: %v", crate, artifacts)
	return ""
}

func nativeRunBinary(t *testing.T, r *Rig, path, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, path)
	command.Env, command.Dir = r.envList(), r.Repo
	output, err := command.CombinedOutput()
	Assert(t, err == nil && strings.TrimSpace(string(output)) == want,
		"execute actual artifact %s: err=%v output=%q want=%q", path, err, output, want)
}

func nativeEnvironment(t *testing.T, r *Rig, name string) map[string]string {
	t.Helper()
	var env map[string]string
	err := json.Unmarshal([]byte(r.Read(filepath.Join(r.Root, name+"-environment.json"))), &env)
	Assert(t, err == nil, "invalid independent environment witness for %s: %v", name, err)
	return env
}

func nativeUnder(t *testing.T, path, root string) {
	t.Helper()
	rel, err := filepath.Rel(root, path)
	Assert(t, root != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel),
		"artifact %s is outside expected directory %s", path, root)
}
