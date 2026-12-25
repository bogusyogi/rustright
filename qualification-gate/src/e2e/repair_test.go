package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// P110 (Legion, batch 3): the release checks of an app are asked on this system and on no other. The dry run on Linux names none
// (the first run answered an empty list there), so Linux is asserted to name none, not skipped. Break that turns it red:
// internal/discover/cargo.go:162, rightKitSystems gets a third system `{"lin", "linux"}` after `{"win", "windows"}`.
func TestP110ReleaseChecksOnThisSystemOnly(t *testing.T) {
	j := newJourney(t)
	j.step("the release checks of an app are asked on this system and on no other", func(t *testing.T) {
		j.clear()
		j.write("app/package.json", `{"devDependencies":{"@rightkit/release":"0.6.121"}}`)
		j.write("app/right-release.config.mjs", "export default {};\n")
		j.write("app/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
		j.write("app/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`)
		j.write("app/src-tauri/src/main.rs", "fn main() {}\n")
		j.write("tool/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		for dir, name := range map[string]string{"app/src-tauri": "shell", "tool": "tool"} {
			j.write(dir+"/Cargo.toml", crate(name))
			j.write(dir+"/Cargo.lock", "version = 4\n")
		}
		rows := 0
		for id, row := range checkRows(j.ask(0, "preflight", "--dry-run")) {
			if strings.HasPrefix(id, "release-") {
				rows++
				if row["workspace"] != "app" {
					t.Errorf("%s is asked of %q, not of the app alone", id, row["workspace"])
				}
			}
		}
		if (rows > 0) != (runtime.GOOS != "linux") {
			t.Errorf("%d release checks are asked on %s, want %v", rows, runtime.GOOS, runtime.GOOS != "linux")
		}
	})
}

// P168 (Legion, batch 3): gate version answers at once while another build holds the compile lane. Break that turns it red:
// cli.go, cmdVersion's first line gets `for !laneLock().acquire() { time.Sleep(100 * time.Millisecond) }`, so the query waits.
func TestP168VersionWhileTheLaneIsHeld(t *testing.T) {
	j := newJourney(t)
	j.step("a version query answers while another build holds the compile lane", func(t *testing.T) {
		release := holdLane(t, j.envBox)
		defer release()
		type answer struct {
			code int
			out  string
		}
		got := make(chan answer, 1)
		go func() {
			code, out, _ := j.gate("version")
			got <- answer{code, out}
		}()
		select {
		case a := <-got:
			if a.code != 0 || !strings.HasPrefix(a.out, "simple-gate ") {
				t.Errorf("gate version while the lane is held: exit %d, %q", a.code, a.out)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("gate version waited for the compile lane")
		}
	})
}

// P158 (Legion, batch 3): a changed package command reruns only its own package step: the build and the tests are kept.
// Break that turns it red: pipeline.go:132, after `inputs := ids[...]`, gets
// `inputs = append(inputs[:len(inputs):len(inputs)], [2]string{"whole-workspace", digestOf(ws)})`: every step's key then takes the whole workspace.
func TestP158ChangedPackageCommandReruns(t *testing.T) {
	j := newJourney(t)
	pkg := func(version string) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build":   []string{j.note("built")},
			"tests":   []string{j.note("tested")},
			"package": []any{makes(stepCmd("made", "pkg.txt", version)+" && "+j.note("packaged"), "pkg.txt")},
		})))
	}
	j.step("a changed package command runs its own package step, and not the build or the tests again", func(t *testing.T) {
		j.write("src.txt", "one\n")
		pkg("v1")
		j.commit("the package command, first")
		j.say(0, "build", "--workspace", "app", "--to", "package")
		_ = os.WriteFile(j.ledger, nil, 0o644)
		pkg("v2")
		j.commit("the package command, changed")
		j.say(0, "build", "--workspace", "app", "--to", "package")
		if got := j.noted(); got != "packaged" {
			t.Errorf("a changed package command ran %q, want only packaged", got)
		}
	})
}

// rustHost is the host triple rustc reports.
func rustHost(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("rustc", "-vV").Output()
	if err != nil {
		t.Fatal(err)
	}
	_, host, _ := strings.Cut(string(out), "host: ")
	host, _, _ = strings.Cut(host, "\n")
	return strings.TrimSpace(host)
}

// clippyLint is the Class B step of a Rust workspace the crates journey gets from discovery: Class B is not optional.
const clippyLint = "cargo clippy --all-targets --no-deps --locked --release --offline -- -D warnings"

// writeThreeCrates is a chain core, mid and top of one workspace, with the pinned toolchain and a lockfile.
func writeThreeCrates(j *journey) {
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"core\", \"mid\", \"top\"]\n\n[profile.release]\nincremental = true\n")
	j.write("rust-toolchain.toml", pin)
	j.write("core/Cargo.toml", crate("jrn_core"))
	j.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	j.write("mid/Cargo.toml", crate("jrn_mid", `jrn_core = { path = "../core" }`))
	j.write("mid/src/lib.rs", "pub fn three() -> u32 {\n    jrn_core::two() + 1\n}\n")
	j.write("top/Cargo.toml", crate("jrn_top", `jrn_mid = { path = "../mid" }`))
	j.write("top/src/lib.rs", "pub fn four() -> u32 {\n    jrn_mid::three() + 1\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
}

// P141 (Legion, batch 3): with incremental release set, a comment-only edit to a crate rebuilds it and every crate that reads it,
// and reuses none. Break that turns it red: not named yet (a change that stops cargo rebuilding the edited crate would do it).
func TestP141CommentOnlyEditUnderIncrementalRelease(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a comment-only edit rebuilds every crate that reads the one edited, with incremental release", func(t *testing.T) {
		writeThreeCrates(j)
		j.plan(planOf(nil, space("app", map[string]any{
			"reads": []string{"core", "mid", "top", "Cargo.toml", "Cargo.lock"},
			"b":     []string{clippyLint},
			"build": []map[string]any{makes("cargo build --release --locked --offline", "release/libjrn_top.rlib")},
		})))
		j.commit("the crates")
		j.say(0, "build", "--workspace", "app")
		j.write("core/src/lib.rs", "// a comment only\npub fn two() -> u32 {\n    2\n}\n")
		j.commit("a comment")
		said := j.say(0, "build", "--workspace", "app")
		contains(t, "a comment-only edit under incremental release", said, "crates: 3 built, 0 reused (0%)")
	})
}

// P140 (Legion, batch 3): a release build for the host triple lands under that triple in the build folder, and an edit to the leaf
// crate rebuilds only it. Break that turns it red: a build command that drops --target, so the output is not under the triple.
func TestP140NamedTargetReleaseBuild(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a release build for the host triple lands under its triple and reuses what it made", func(t *testing.T) {
		host := rustHost(t)
		writeThreeCrates(j)
		j.plan(planOf(nil, space("app", map[string]any{
			"reads": []string{"core", "mid", "top", "Cargo.toml", "Cargo.lock"},
			"b":     []string{clippyLint},
			"build": []map[string]any{makes("cargo build --release --locked --offline --target "+host, host+"/release/libjrn_top.rlib")},
		})))
		j.commit("the crates")
		j.say(0, "build", "--workspace", "app")
		if _, err := os.Stat(filepath.Join(j.buildDir(), host, "release", "libjrn_top.rlib")); err != nil {
			t.Errorf("the release library is not under its triple %s: %v", host, err)
		}
		j.write("top/src/lib.rs", "pub fn four() -> u32 {\n    jrn_mid::three() + 2\n}\n")
		j.commit("a leaf edit")
		said := j.say(0, "build", "--workspace", "app")
		contains(t, "one leaf edited", said, "crates: 1 built, 2 reused")
	})
}
