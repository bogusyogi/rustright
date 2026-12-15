package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func nativeObserveTools(t *testing.T, r *Rig) {
	t.Helper()
	bin := filepath.Join(r.Root, "native-observers")
	Assert(t, os.MkdirAll(bin, 0o755) == nil, "create native observation tools")
	r.NativeTools = filepath.Join(r.Root, "native-tools.jsonl")
	probe, err := os.ReadFile(ProbePath())
	Assert(t, err == nil, "read observation executable: %v", err)
	for _, name := range []string{"cargo", "rustc", "rustdoc"} {
		real, err := exec.LookPath(name)
		Assert(t, err == nil, "real %s unavailable: %v", name, err)
		real, err = filepath.Abs(real)
		Assert(t, err == nil, "resolve real %s: %v", name, err)
		observer := filepath.Join(bin, name+filepath.Ext(ProbePath()))
		Assert(t, os.WriteFile(observer, probe, 0o755) == nil, "create %s observer", name)
		raw, err := json.Marshal(M{"program": real, "ledger": r.NativeTools})
		Assert(t, err == nil && os.WriteFile(observer+".json", raw, 0o644) == nil, "bind actual %s observation", name)
	}
	r.Env["PATH"] = bin + string(os.PathListSeparator) + r.Env["PATH"]
}

func nativeToolCalls(t *testing.T, r *Rig, snapshot string, from int) []M {
	t.Helper()
	Assert(t, snapshot != "", "native observation needs the actual selected snapshot")
	rows := readWitnessRows(t, r.NativeTools)
	Assert(t, from <= len(rows), "native observation ledger lost prior events")
	var out []M
	for _, row := range rows[from:] {
		rel, err := filepath.Rel(snapshot, Text(row, "cwd"))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			out = append(out, row)
		}
	}
	return out
}

func nativeCompilerStarted(row M) bool {
	if Text(row, "label") != "rustc" && Text(row, "label") != "rustdoc" && Text(row, "label") != "clippy-driver" {
		return false
	}
	args := words(row["args"])
	for _, arg := range args {
		if arg == "-vV" || arg == "-V" || arg == "--version" || strings.HasPrefix(arg, "--print") {
			return false
		}
	}
	return true
}

// The valid Node step is still beneath the same valid Cargo ancestor. Observe
// only its selected execution/context snapshot after applicable Class A. A
// separately declared repository Cargo check is not forbidden by this oracle.
func nativeNodeScope(t *testing.T, r *Rig, node string) {
	t.Helper()
	r.Write("node/input.txt", "real Node product\n")
	r.Write("node/build.mjs", `import fs from 'node:fs';import path from 'node:path';
const out=path.join(process.env.GATE_TARGET_DIR,'node.txt');fs.mkdirSync(path.dirname(out),{recursive:true});fs.writeFileSync(out,fs.readFileSync('input.txt'));
`)
	r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{M{
		"id": "node", "dir": "node", "kind": "node", "reads": []string{"node"},
		"b": []any{M{"cmd": fmt.Sprintf("%q build.mjs", node), "reads": []string{"node"}, "outputs": []string{"node.txt"}}},
	}}})
	r.Commit("pure Node selected execution has an unrelated valid Cargo ancestor")
	before := len(readWitnessRows(t, r.NativeTools))
	_, results := mixedRun(t, r, "build")
	result := mixedOneResult(t, results)
	mixedOutput(t, r, Text(result, "target"), "node.txt", "real Node product\n")
	Assert(t, len(nativeToolCalls(t, r, Text(result, "snapshot"), before)) == 0,
		"pure Node selected execution/context invoked a native tool: %v", nativeToolCalls(t, r, Text(result, "snapshot"), before))

	// A script called node can intentionally launch Cargo. The earlier native
	// build used this wrapper successfully under kind:cargo. Here kind:node
	// denies that capability, with valid Rust input and a deliberately cold
	// source change so a warm compiler cache cannot mask the missing guard.
	r.Write("src/main.rs", "fn main() { println!(\"valid-node-wrapper-negative\"); }\n")
	r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{M{
		"id": "node", "dir": ".", "kind": "node", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "tools"},
		"build": []any{M{"cmd": fmt.Sprintf("%q tools/cargo.mjs --swallow", node), "reads": []string{"Cargo.toml", "Cargo.lock", "src", "tools"}, "outputs": []string{"release/rr_native{exe}"}}},
	}}})
	r.Commit("Node wrapper cannot swallow an undeclared native compilation")
	before = len(readWitnessRows(t, r.NativeTools))
	code, reply := r.Run("build")
	Assert(t, code == 0 || code == 1, "Node capability case failed before the actual selected command: %d %v", code, reply)
	results = r.Wait(reply)
	Assert(t, len(results) == 1 && Text(results[0], "status") == "fail", "non-native declaration admitted wrapped Cargo: %v", results)
	result = results[0]
	mixedStepStatus(t, result, "build:1", "fail")
	var failed M
	for _, step := range Rows(result["steps"]) {
		if Text(step, "name") == "build:1" {
			failed = step
		}
	}
	Assert(t, strings.Contains(Text(failed, "tail"), "compiler admission refused"), "wrapped Cargo failed for an unrelated prerequisite: %v", failed)
	cargo := 0
	for _, call := range nativeToolCalls(t, r, Text(result, "snapshot"), before) {
		if Text(call, "label") == "cargo" {
			cargo++
		}
		Assert(t, !nativeCompilerStarted(call), "undeclared wrapped Cargo reached the actual compiler: %v", call)
	}
	Assert(t, cargo == 1, "wrapper did not reach exactly its actual Cargo build, or implicit context ran Cargo: %d", cargo)
}
