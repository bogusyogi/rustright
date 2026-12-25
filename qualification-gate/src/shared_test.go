package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func isolateAccountCache(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "LOCALAPPDATA"} {
		t.Setenv(name, root)
	}
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
}

// The installed gate has one build folder on a machine, and nothing a session, a profile or a person sets changes it.
func TestTheBuildFolderIsFixedWhateverTheProfile(t *testing.T) {
	first, err := sharedRoot()
	if err != nil || !filepath.IsAbs(first) {
		t.Fatalf("the build folder: %q %v", first, err)
	}
	if real, err := filepath.EvalSymlinks(first); err == nil && real != first {
		t.Fatalf("Cargo is given %s, which is %s: two spellings of one folder build everything twice", first, real) // L218
	}
	for _, disk := range [][3]string{{"darwin", "/Volumes/D", "/Volumes/D/RustRight/cache"}, {"windows", `D:\`, `D:\RustRightGate\cache`}} {
		if _, err := os.Stat(disk[1]); disk[0] == runtime.GOOS && err == nil && first != disk[2] {
			t.Fatalf("the machine's build folder is %s, want %s", first, disk[2])
		}
	}
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "LOCALAPPDATA", "GATE_HOME", "GATE_CACHE_DIR", "CARGO_TARGET_DIR", "CARGO_BUILD_BUILD_DIR"} {
		t.Setenv(name, t.TempDir())
	}
	if again, err := sharedRoot(); again != first || err != nil {
		t.Fatalf("another profile has another build folder: %s, then %s (%v)", first, again, err)
	}
}

func TestRustupOwnershipAndDeadlineSurviveAnotherGateHome(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	t.Setenv("RUSTUP_HOME", t.TempDir())
	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	cfg := &Config{repo: r.dir, sha: r.commit(), probeOnly: true}
	where, pin, err := cfg.toolchainDir(".")
	if err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil).list()
	root, err := rustupLocation(env)
	if err != nil {
		t.Fatal(err)
	}
	lock := &OsLock{path: filepath.Join(root, ".rustright-install.lock")}
	if !lock.acquire() {
		t.Fatal("could not hold this fixture's installation lock")
	}
	defer lock.release()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	other, otherPin, err := cfg.toolchainDir(".")
	if err != nil || other != where || otherPin != pin {
		t.Fatalf("another gate home duplicated the same toolchain request: %q %q %v", where, other, err)
	}
	start := time.Now()
	// A broken lock implementation must fail this test without installing a
	// real toolchain. The valid path never attempts an executable at all.
	previousPATH := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if err := installPinned(other, stepEnv(nil).list(), now()+0.15); err == nil || !strings.Contains(err.Error(), "over-deadline") {
		t.Fatalf("the other home bypassed the held installation lock or lost its deadline: %v", err)
	}
	t.Setenv("PATH", previousPATH)
	if time.Since(start) > 2*time.Second || exists(filepath.Join(where, ".installed")) {
		t.Fatal("a lock wait outlived the request or wrote a successful installation marker")
	}
	lock.release()
	// A completion for one actual installation root cannot answer for another.
	key := digestOf([]string{readText(filepath.Join(where, "rust-toolchain")), readText(filepath.Join(where, "rust-toolchain.toml"))})
	if err := writeJSON(filepath.Join(where, ".installed"), M{"rustup_home": root, "pin": key}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTUP_HOME", t.TempDir())
	changed, _, err := cfg.toolchainDir(".")
	if err != nil || changed == where {
		t.Fatalf("another Rust installation reused the old request folder: %q %v", changed, err)
	}
	if err := installPinned(where, stepEnv(nil).list(), now()-1); err == nil || !strings.Contains(err.Error(), "over-deadline") {
		t.Fatalf("another Rust installation accepted the old success marker: %v", err)
	}
}

// L332: with the D disk away, a build went to a second build folder, compile lane and registry in the account's own folder, and the rule of one
// folder for each repository was off. Only a hosted runner has no such disk.
func TestAMachineWithoutItsDiskBuildsNothing(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	gone := filepath.Join(t.TempDir(), "D")
	if at, err := rootOn(gone, "RustRight/cache"); err == nil || !strings.Contains(err.Error(), gone) {
		t.Errorf("without its disk the machine builds in %q (%v)", at, err)
	}
	if at, err := rootOn("", ""); err != nil || !filepath.IsAbs(at) { // Linux
		t.Errorf("a system with no disk of its own for builds: %q %v", at, err)
	}
	sharedRoot = func() (string, error) { return rootOn(gone, "RustRight/cache") }
	defer func() { sharedRoot = fixedRoot }()
	if err := notBuiltHere(newRepo(t).dir); err == nil || !strings.Contains(err.Error(), gone) {
		t.Errorf("a build without the machine's disk is not refused for it: %v", err)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if at, err := rootOn(gone, "RustRight/cache"); err != nil || !filepath.IsAbs(at) {
		t.Errorf("a hosted runner has no such disk: %q %v", at, err)
	}
}
