package testkit

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// This is a real CLI/service/step-selection journey. Its Rust-labelled step is
// deliberately a probe, not rustc. The native frontend phase supplies
// the separate native compiler proof when the native lane is selected.
func TestMixedStepSelectionAndArtifactReuse(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	r.Write("frontend/ui.txt", "frontend:v1\n")
	r.Write("rust/source.txt", "rust:v1\n")
	r.Write("packaging/format.txt", "package:v1\n")
	r.Config(M{
		"checks": r.FloorChecks(),
		"workspaces": []any{M{
			"id": "desktop", "dir": ".", "reads": []string{"frontend", "rust", "packaging"},
			// Frontend work is an ordinary step. Putting it in workspace setup
			// would make it a dependency of every step, including Rust.
			"b": []any{M{"cmd": r.Step("frontend", "frontend/ui.txt", "web/ui.txt"),
				"reads": []string{"frontend"}, "outputs": []string{"web/ui.txt"}}},
			"build": []any{M{"cmd": r.Step("rust-selection-probe", "rust/source.txt", "rust/app.txt"),
				"reads": []string{"rust"}, "outputs": []string{"rust/app.txt"}}},
			"package": []any{M{"cmd": r.Probe("bundle", r.Ledger, "package", "packaging/format.txt", mixedBundle, "web/ui.txt", "rust/app.txt"),
				"reads": []string{"frontend", "rust", "packaging"}, "outputs": []string{mixedBundle}}},
		}},
	})
	r.Commit("independent frontend, Rust selection probe, and package inputs")
	r.StartServices()

	_, results := mixedRun(t, r, "package")
	result := mixedOneResult(t, results)
	target := Text(result, "target")
	mixedCounts(t, r, 1, 1, 1)
	mixedPackage(t, r, target, result, "package:v1\nfrontend:v1\nrust:v1\n")
	mixedOutput(t, r, target, "web/ui.txt", "frontend:v1\n")
	mixedOutput(t, r, target, "rust/app.txt", "rust:v1\n")
	rustFile := filepath.Join(target, "rust", "app.txt")
	rustBefore := mixedFileEvidence(t, rustFile)

	warm := mixedWarm(t, r, "package")
	mixedCounts(t, r, 1, 1, 1)
	mixedPackage(t, r, target, warm, "package:v1\nfrontend:v1\nrust:v1\n")

	r.Write("frontend/ui.txt", "frontend:v2\n")
	r.Commit("frontend-only edit")
	_, results = mixedRun(t, r, "package")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "cached")
	mixedStepStatus(t, result, "package:1", "pass")
	mixedCounts(t, r, 2, 1, 2)
	mixedPackage(t, r, target, result, "package:v1\nfrontend:v2\nrust:v1\n")
	mixedOutput(t, r, target, "web/ui.txt", "frontend:v2\n")
	Assert(t, mixedFileEvidence(t, rustFile) == rustBefore,
		"frontend-only edit changed the unrelated Rust probe artifact")

	frontendBefore := mixedFileEvidence(t, filepath.Join(target, "web", "ui.txt"))
	r.Write("rust/source.txt", "rust:v2\n")
	r.Commit("Rust-only edit")
	_, results = mixedRun(t, r, "package")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "cached")
	mixedStepStatus(t, result, "build:1", "pass")
	mixedStepStatus(t, result, "package:1", "pass")
	mixedCounts(t, r, 2, 2, 3)
	mixedPackage(t, r, target, result, "package:v1\nfrontend:v2\nrust:v2\n")
	mixedOutput(t, r, target, "rust/app.txt", "rust:v2\n")
	Assert(t, mixedFileEvidence(t, filepath.Join(target, "web", "ui.txt")) == frontendBefore,
		"Rust-only edit changed the frontend artifact")

	rustBefore = mixedFileEvidence(t, rustFile)
	r.Write("packaging/format.txt", "package:v2\n")
	r.Commit("packaging-only edit")
	_, results = mixedRun(t, r, "package")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "cached")
	mixedStepStatus(t, result, "build:1", "cached")
	mixedStepStatus(t, result, "package:1", "pass")
	mixedCounts(t, r, 2, 2, 4)
	mixedPackage(t, r, target, result, "package:v2\nfrontend:v2\nrust:v2\n")
	Assert(t, mixedFileEvidence(t, rustFile) == rustBefore,
		"packaging-only edit changed the Rust probe artifact")

	// An irrelevant committed edit and a dirty relevant edit cannot create work
	// or change the admitted outputs. The gate consumes the committed snapshot.
	r.Write("notes/readme.txt", "not an input of these steps\n")
	r.Commit("unrelated notes")
	r.Write("frontend/ui.txt", "uncommitted frontend edit\n")
	warm = mixedWarm(t, r, "package")
	mixedCounts(t, r, 2, 2, 4)
	mixedPackage(t, r, target, warm, "package:v2\nfrontend:v2\nrust:v2\n")
	mixedOutput(t, r, target, "web/ui.txt", "frontend:v2\n")
}

// This diagnoses the current conservative workspace-setup contract and then
// proves the configuration correction in the same fixture. The first half's
// unwanted rebuild is not a pass for the frontend-isolation requirement. It is
// not native compiler proof. Silently dropping setup from all keys would allow
// stale reuse; a future scoped-setup contract must update this diagnostic.
func TestMixedWorkspaceSetupInvalidation(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	r.Write("frontend/ui.txt", "frontend:v1\n")
	r.Write("rust/source.txt", "rust:v1\n")
	r.Config(M{
		"checks": r.FloorChecks(),
		"workspaces": []any{M{
			"id": "desktop", "dir": ".", "reads": []string{"frontend", "rust"},
			"setup": []any{M{"cmd": r.Probe("copy", "frontend/ui.txt", "generated/ui.txt"),
				"reads": []string{"frontend"}, "outputs": []string{"generated/ui.txt"}}},
			"b": []any{M{"cmd": r.Probe("pass"), "reads": []string{"rust"}}},
			"build": []any{M{"cmd": r.Step("setup-dependent-rust-probe", "rust/source.txt", "rust/app.txt"),
				"reads": []string{"rust"}, "outputs": []string{"rust/app.txt"}}},
		}},
	})
	r.Commit("frontend as shared workspace setup")
	r.StartServices()
	_, results := mixedRun(t, r, "build")
	result := mixedOneResult(t, results)
	target := Text(result, "target")
	Assert(t, r.Count("setup-dependent-rust-probe") == 1, "cold Rust probe did not execute once")
	mixedWarm(t, r, "build")

	r.Write("frontend/ui.txt", "frontend:v2\n")
	r.Commit("frontend setup input changes, Rust input stays identical")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "setup:1", "pass")
	mixedStepStatus(t, result, "build:1", "pass")
	Assert(t, r.Count("setup-dependent-rust-probe") == 2,
		"workspace setup no longer invalidates every step; review the declared setup dependency contract")
	mixedOutput(t, r, target, "rust/app.txt", "rust:v1\n")
	Assert(t, r.Read(filepath.Join(Text(result, "snapshot"), "generated", "ui.txt")) == "frontend:v2\n",
		"setup did not publish the changed frontend input")
	mixedWarm(t, r, "build")

	// Correct the configuration, keeping the Rust command and declared Rust
	// inputs identical. The configuration transition needs one new baseline;
	// subsequent independent frontend changes must leave that baseline intact.
	r.Config(M{
		"checks": r.FloorChecks(),
		"workspaces": []any{M{
			"id": "desktop", "dir": ".", "reads": []string{"frontend", "rust"},
			"b": []any{M{"cmd": r.Step("corrected-frontend", "frontend/ui.txt", "web/ui.txt"),
				"reads": []string{"frontend"}, "outputs": []string{"web/ui.txt"}}},
			"build": []any{M{"cmd": r.Step("setup-dependent-rust-probe", "rust/source.txt", "rust/app.txt"),
				"reads": []string{"rust"}, "outputs": []string{"rust/app.txt"}}},
		}},
	})
	r.Commit("move independent frontend work from shared setup to an ordinary step")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	Assert(t, r.Count("setup-dependent-rust-probe") == 3, "corrected dependency boundary did not establish its baseline")
	Assert(t, r.Count("corrected-frontend") == 1, "corrected frontend baseline did not run once")
	baseline := mixedFileEvidence(t, filepath.Join(Text(result, "target"), "rust", "app.txt"))

	r.Write("frontend/ui.txt", "frontend:v3\n")
	r.Commit("frontend-only edit with corrected dependency scope")
	_, results = mixedRun(t, r, "build")
	result = mixedOneResult(t, results)
	mixedStepStatus(t, result, "b:1", "pass")
	mixedStepStatus(t, result, "build:1", "cached")
	Assert(t, r.Count("setup-dependent-rust-probe") == 3, "corrected frontend-only edit still reran the Rust step")
	Assert(t, r.Count("corrected-frontend") == 2, "corrected frontend edit did not execute once")
	Assert(t, mixedFileEvidence(t, filepath.Join(Text(result, "target"), "rust", "app.txt")) == baseline,
		"corrected frontend-only edit changed the Rust artifact")
	mixedOutput(t, r, Text(result, "target"), "web/ui.txt", "frontend:v3\n")
	mixedWarm(t, r, "build")
}

func mixedRun(t *testing.T, r *Rig, stage string, args ...string) (M, []M) {
	t.Helper()
	code, reply := r.Run(stage, args...)
	Assert(t, code == 0 && (Text(reply, "status") == "queued" || Text(reply, "status") == "pass"),
		"gate run %s failed: code=%d reply=%v", stage, code, reply)
	results := r.Wait(reply)
	for _, result := range results {
		Assert(t, Text(result, "status") == "pass", "workspace did not pass: %v", result)
	}
	return reply, results
}

func mixedOneResult(t *testing.T, results []M) M {
	t.Helper()
	Assert(t, len(results) == 1, "want exactly one executed workspace, got %v", results)
	return results[0]
}

func mixedWarm(t *testing.T, r *Rig, stage string, args ...string) M {
	t.Helper()
	code, reply := r.Run(stage, args...)
	Assert(t, code == 0 && Text(reply, "status") == "pass" && len(Rows(reply["jobs"])) == 0,
		"identical/irrelevant request queued work: code=%d reply=%v", code, reply)
	return reply
}

func mixedStepStatus(t *testing.T, result M, name, want string) {
	t.Helper()
	for _, step := range Rows(result["steps"]) {
		if Text(step, "name") == name {
			Assert(t, Text(step, "status") == want, "%s: want %s, got %v", name, want, step)
			return
		}
	}
	t.Fatalf("missing step %s in result %v", name, result)
}

func mixedCounts(t *testing.T, r *Rig, frontend, rust, packaging int) {
	t.Helper()
	for label, want := range map[string]int{"frontend": frontend, "rust-selection-probe": rust, "package": packaging} {
		Assert(t, r.Count(label) == want, "%s executed %d times, want %d", label, r.Count(label), want)
	}
}

const mixedBundle = "bundle/app.txt"

// An executed step identifies its stored folder by key. A warm request has no
// job and must supply the same bytes and digest through its stored receipt.
func mixedPackage(t *testing.T, r *Rig, target string, receipt M, want string) {
	t.Helper()
	mixedOutput(t, r, target, mixedBundle, want)
	rows := Rows(receipt["steps"])
	if stored, ok := receipt["stored"].(M); ok {
		rows = Rows(stored["desktop"])
	}
	found := false
	for _, row := range rows {
		if Text(row, "name") != "package:1" && Text(row, "step") != "package:1" {
			continue
		}
		Assert(t, !found, "duplicate package receipt: %v", rows)
		found = true
		folder := Text(row, "folder")
		if key := Text(row, "key"); key != "" {
			folder = filepath.Join(r.Home, "artifacts", key)
		}
		digests, _ := row["sha256"].(M)
		Assert(t, len(digests) == 1 && Text(digests, mixedBundle) == fmt.Sprintf("%x", sha256.Sum256([]byte(want))),
			"wrong package digest: %v", row)
		mixedOutput(t, r, folder, mixedBundle, want)
	}
	Assert(t, found, "missing package receipt: %v", receipt)
}

func mixedOutput(t *testing.T, r *Rig, target, rel, want string) {
	t.Helper()
	Assert(t, target != "", "result omitted its target directory")
	path := filepath.Join(target, filepath.FromSlash(rel))
	Assert(t, r.Read(path) == want, "artifact %s did not contain the admitted input", rel)
}

type mixedFileState struct {
	SHA256 [32]byte
	Size   int64
	Mtime  int64
	Mode   os.FileMode
}

func mixedFileEvidence(t *testing.T, path string) mixedFileState {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact %s: %v", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat artifact %s: %v", path, err)
	}
	return mixedFileState{sha256.Sum256(raw), info.Size(), info.ModTime().UnixNano(), info.Mode()}
}
