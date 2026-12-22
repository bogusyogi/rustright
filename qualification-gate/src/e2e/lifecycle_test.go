package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The lifecycle of a detached run: how it ends, what wait says of it, and what cancel may touch.

func TestLifecycleWaitGivesTheWorstExitCodeOfTheRunsItWaitsOn(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "bad", "cmd": stepCmd("fail", "1")}}})
	b.commit("a failing check")
	failed := detached(t, b, "preflight")
	if code, out, errOut := b.gate("wait", failed, "--timeout", "2400"); code != 1 {
		t.Fatalf("wait on a failed run: %d %s %s", code, out, errOut)
	}
	if doc := runStatusOf(t, b, failed); doc["state"] != "fail" || doc["exit_code"] != float64(1) {
		t.Fatalf("a failed run: %v", doc)
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "good", "cmd": stepCmd("pass")}}})
	b.commit("a passing check")
	passed := detached(t, b, "preflight")
	if code, _, _ := b.gate("wait", passed, "--timeout", "2400"); code != 0 {
		t.Fatalf("wait on a passed run: %d", code)
	}
	if code, _, _ := b.gate("wait", passed, failed, "no-such-run", "--timeout", "2400"); code != 2 {
		t.Fatalf("wait on a passed, a failed and an unknown run: exit %d, not the worst (2)", code)
	}
	if code, _, _ := b.gate("wait", passed, failed, "--timeout", "2400"); code != 1 {
		t.Fatalf("wait on a passed and a failed run: exit %d, not 1", code)
	}
}

func TestLifecycleCancelOfARunThatEndedChangesNothing(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "good", "cmd": stepCmd("pass")}}})
	b.commit("a passing check")
	id := detached(t, b, "preflight")
	if code, _, _ := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("wait: %d", code)
	}
	if code, out, _ := b.gate("cancel", id); code != 1 || !strings.Contains(out, "nothing to cancel") {
		t.Fatalf("cancel of an ended run: %d %s", code, out)
	}
	if doc := runStatusOf(t, b, id); doc["state"] != "pass" {
		t.Fatalf("the ended run was changed: %v", doc)
	}
}

func TestLifecycleStatusInWordsNamesTheRunItsRouteAndItsEnd(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "good", "cmd": stepCmd("pass")}}})
	sha := b.commit("a passing check")
	id := detached(t, b, "preflight")
	if code, _, _ := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("wait: %d", code)
	}
	code, out, _ := b.gate("status", id)
	if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "preflight") || !strings.Contains(out, sha[:10]) {
		t.Fatalf("gate status: %d\n%s", code, out)
	}
}

func TestLifecycleADetachedBuildStoresTheSameFilesAsAForegroundOne(t *testing.T) {
	requireCargo(t)
	b := stageBuildBox(t)
	id := detached(t, b, "build", "--workspace", "app")
	if code, out, errOut := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("wait on a detached build: %d %s %s", code, out, errOut)
	}
	dir := stageDir(t, b, b.git("rev-parse", "HEAD"))
	for _, name := range []string{"snapshot", "preflight", "build", "test"} {
		if doc := readResult(t, dir, name); name != "snapshot" && doc["status"] != "pass" {
			t.Fatalf("%s.json: %v", name, doc)
		}
	}
}

// Disk: a build is refused, with nothing run, when the disk is under the floor.
func TestLifecycleABuildUnderTheDiskFloorIsRefusedAndRunsNothing(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"b": []string{stepCmd("check", b.ledger, "built")}, "build": []string{stepCmd("check", b.ledger, "built")}}}})
	b.commit("a build")
	b.env["GATE_DISK_FLOOR_MB"] = "999999999999"
	code, out, errOut := b.gate("build", "--workspace", "app", "--json")
	if code == 0 || !strings.Contains(out+errOut, "floor") {
		t.Fatalf("a build under the floor: %d %s %s", code, out, errOut)
	}
	if ran := b.ledgerEvents("check"); len(ran) != 0 {
		t.Fatalf("the build ran under the floor: %v", ran)
	}
}

// The standard: the rules the gate keeps for every app, named by id and held at exit 1.

func standardApp(b *envBox, reads ...string) {
	b.t.Helper()
	if reads == nil {
		reads = []string{"Cargo.toml", "Cargo.lock", "src"}
	}
	flags := "--workspace --locked --offline --release"
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": reads,
		"b":     []string{"cargo clippy " + flags + " --all-targets -- -D warnings", "cargo test " + flags + " --no-run"},
		"build": []string{"cargo build " + flags},
		"tests": []string{"cargo test " + flags + " --no-fail-fast --bins --tests"}}}})
	b.write("Cargo.toml", "[package]\nname = \"std_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("Cargo.lock", "version = 4\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
}

func TestStandardAnAppThatMeetsItIsAdmittedAndEachBrokenRuleIsNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rule   string
		change func(b *envBox)
	}{
		"P1 no release profile": {"P1", func(b *envBox) {
			b.write("Cargo.toml", "[package]\nname = \"std_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
		}},
		"P5 another profile": {"P5", func(b *envBox) {
			b.write("Cargo.toml", "[package]\nname = \"std_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n\n[profile.dev]\nopt-level = 1\n")
		}},
		"P2 no toolchain pin": {"P2", func(b *envBox) { _ = os.Remove(filepath.Join(b.repo, "rust-toolchain.toml")) }},
		"P2 another toolchain": {"P2", func(b *envBox) {
			b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.50.0\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
		}},
		"R1 no Cargo.lock": {"R1", func(b *envBox) { // the config may not read a file the commit lacks, so it stops reading it
			standardApp(b, "Cargo.toml", "src")
			_ = os.Remove(filepath.Join(b.repo, "Cargo.lock"))
		}},
		"W1 a compiler wrapper": {"W1", func(b *envBox) { b.write(".cargo/config.toml", "[build]\nrustc-wrapper = \"sccache\"\n") }},
		"P6 compiler flags in a config": {"P6", func(b *envBox) {
			b.write(".cargo/config.toml", "[build]\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
		}},
	} {
		name, tc := name, tc // go 1.21 shares the loop variables, and newBox runs each subtest in parallel
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			standardApp(b)
			b.git("add", "-A")
			b.git("commit", "-q", "-m", "an app")
			if code, out, _ := b.gate("standard"); code != 0 || !strings.Contains(out, "met") {
				t.Fatalf("the app that meets the standard: %d %s", code, out)
			}
			tc.change(b)
			b.git("add", "-A")
			b.git("commit", "-q", "-m", "breaks "+tc.rule)
			code, out, errOut := b.gate("standard")
			if code != 1 || !strings.Contains(out, tc.rule+" ") {
				t.Fatalf("%s: exit %d\n%s%s", tc.rule, code, out, errOut)
			}
			if code, _, _ = b.gate("preflight", "--json"); code != 1 {
				t.Fatalf("preflight admitted a commit that breaks %s: exit %d", tc.rule, code)
			}
		})
	}
}
