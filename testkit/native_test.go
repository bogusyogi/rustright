package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Native journeys may be selected alongside process journeys, but they share
// one managed gate home so every Cargo invocation receives one intermediate
// directory. The real gate still owns its account-wide compile lock; this
// mutex only prevents two fixtures from mutating shared gate state together.
var nativeJourneyMu sync.Mutex

// This is correctness qualification, not a race against Cargo. It observes
// Cargo's compiler-artifact messages, stored files, and the produced executable.
// Excluding the native lane is reported by the runner as partial qualification;
// selecting it with missing native tools is an error, never a successful skip.
func TestNativeFrontendRustInvalidation(t *testing.T) {
	RequireLane(t, "native")
	RequireCargo(t)
	t.Parallel()
	r := nativeRig(t)
	r.Write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\nprofile = \"minimal\"\n") // every app pins its Rust (standard P2); a machine's default stable may be older
	r.Write("Cargo.toml", "[package]\nname = \"rr_native\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[workspace]\n")
	r.Write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"rr_native\"\nversion = \"0.1.0\"\n")
	r.Write("src/main.rs", "fn main() { println!(\"rust:v1\"); }\n")
	r.Write("frontend/ui.txt", "ui:v1\n")
	config := func(embedded bool) M {
		reads := []string{"Cargo.toml", "Cargo.lock", "src"}
		if embedded {
			// include_str! makes this an actual Rust compiler input. Excluding
			// it would be an incorrect declaration, not a valid optimization.
			reads = append(reads, "frontend")
		}
		return M{
			"checks": r.FloorChecks(),
			"workspaces": []any{M{
				"id": "desktop", "dir": ".", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "frontend"},
				"b": []any{M{"cmd": r.Step("native-frontend", "frontend/ui.txt", "web/ui.txt"),
					"reads": []string{"frontend"}, "outputs": []string{"web/ui.txt"}}},
				"build": []any{M{"cmd": nativeCargoCommand,
					"reads": reads, "outputs": []string{"release/rr_native{exe}"}}},
			}},
		}
	}
	r.Config(config(false))
	r.Commit("frontend assets are independent of the tiny Rust executable")
	nativeServices(t, r)

	_, results := mixedRun(t, r, "build")
	result := mixedOneResult(t, results)
	artifacts := nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	binary := nativeExecutable(t, artifacts, "rr_native")
	nativeUnder(t, binary, Text(result, "target"))
	nativeRunBinary(t, r, binary, "rust:v1")
	rustBefore := mixedFileEvidence(t, binary)
	Assert(t, r.Count("native-frontend") == 1, "first frontend step did not execute exactly once")
	mixedWarm(t, r, "build")

	// An independent frontend edit must not even launch the Cargo build step.
	// Check its disposition, absence of Cargo artifact events, independent file
	// evidence, and actual executable behavior rather than one cache-hit flag.
	r.Write("frontend/ui.txt", "ui:v2\n")
	r.Commit("independent frontend-only edit")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "cached")
	Assert(t, len(nativeArtifacts(t, r, results)) == 0, "frontend-only request produced Cargo artifact events")
	Assert(t, r.Count("native-frontend") == 2, "changed frontend did not execute exactly once")
	Assert(t, mixedFileEvidence(t, binary) == rustBefore, "frontend-only edit rewrote the Rust executable")
	mixedOutput(t, r, Text(result, "target"), "web/ui.txt", "ui:v2\n")
	nativeRunBinary(t, r, binary, "rust:v1")

	r.Write("src/main.rs", "fn main() { println!(\"rust:v2\"); }\n")
	r.Commit("Rust-only source edit")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "cached")
	mixedStepStatus(t, result, "build:1", "pass")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	binary = nativeExecutable(t, artifacts, "rr_native")
	nativeRunBinary(t, r, binary, "rust:v2")
	Assert(t, mixedFileEvidence(t, binary).SHA256 != rustBefore.SHA256, "Rust edit left the old executable bytes")
	Assert(t, r.Count("native-frontend") == 2, "Rust-only edit reran the independent frontend")

	// Negative control: once Rust embeds the asset, a frontend edit is also a
	// Rust input edit. Both the declaration and executable behavior must reflect
	// that dependency; unconditional frontend exclusion would fail this phase.
	r.Write("src/main.rs", "fn main() { println!(\"rust:v2|{}\", include_str!(\"../frontend/ui.txt\").trim()); }\n")
	r.Config(config(true))
	r.Commit("Rust explicitly embeds the frontend asset")
	_, results = mixedRun(t, r, "build")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	nativeRunBinary(t, r, nativeExecutable(t, artifacts, "rr_native"), "rust:v2|ui:v2")

	r.Write("frontend/ui.txt", "ui:v3\n")
	r.Commit("embedded frontend input changes")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "pass")
	artifacts = nativeArtifacts(t, r, results)
	nativeCompiled(t, artifacts, "rr_native")
	nativeRunBinary(t, r, nativeExecutable(t, artifacts, "rr_native"), "rust:v2|ui:v3")
	Assert(t, r.Count("native-frontend") == 3, "embedded frontend edit did not run exactly once")
	mixedWarm(t, r, "build")
}

func TestNativeCrossWorkspaceReuse(t *testing.T) {
	RequireLane(t, "native")
	RequireCargo(t)
	t.Parallel()
	r := nativeRig(t)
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
	nativeServices(t, r)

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
	buildDir := filepath.Join(r.Home, "cargo-build")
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
	Assert(t, nativeCompileCount(changedArtifacts, "rr_shared") == 1, "shared dependency was compiled more than once across both jobs")
	nativeRunBinary(t, r, nativeExecutable(t, changedArtifacts, "rr_one"), "one:9")
	nativeRunBinary(t, r, nativeExecutable(t, changedArtifacts, "rr_two"), "two:9")
	mixedWarm(t, r, "build")
}

const nativeCargoCommand = "cargo build --offline --locked --release --message-format=json-render-diagnostics"

func nativeRig(t *testing.T) *Rig {
	t.Helper()
	nativeJourneyMu.Lock()
	// Register release before NewRig's cleanup so fixture cleanup completes
	// before another native journey can enter the shared gate home.
	t.Cleanup(nativeJourneyMu.Unlock)
	return newRig(t, "admitted", true)
}

func nativeServices(t *testing.T, r *Rig) {
	t.Helper()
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
	Fresh      bool     `json:"fresh"`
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
					out = append(out, artifact)
				}
			}
		}
	}
	return out
}

func nativeCompiled(t *testing.T, artifacts []nativeCargoArtifact, want ...string) {
	t.Helper()
	seen := map[string]bool{}
	for _, artifact := range artifacts {
		if !artifact.Fresh {
			seen[artifact.Target.Name] = true
		}
	}
	var got []string
	for name := range seen {
		got = append(got, name)
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	Assert(t, strings.Join(got, ",") == strings.Join(expected, ","),
		"Cargo compiler-artifact records: compiled=%v, want=%v; artifacts=%v", got, expected, artifacts)
}

func nativeCompileCount(artifacts []nativeCargoArtifact, crate string) int {
	n := 0
	for _, artifact := range artifacts {
		if artifact.Target.Name == crate && !artifact.Fresh {
			n++
		}
	}
	return n
}

func nativeFresh(t *testing.T, artifacts []nativeCargoArtifact, crate string) {
	t.Helper()
	for _, artifact := range artifacts {
		if artifact.Target.Name == crate && artifact.Fresh {
			return
		}
	}
	t.Fatalf("Cargo did not report %s reused: %v", crate, artifacts)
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
