package main

import (
	"os"
	"path/filepath"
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
	t.Setenv("GATE_CACHE_DIR", "")
}

// GATE_CACHE_DIR is the machine's one shared folder: a session with another $HOME (a Claude profile) or another
// GATE_HOME finds the same one, and a relative value is refused rather than resolved against a working directory.
func TestGateCacheDirIsOneFolderWhateverTheHome(t *testing.T) {
	isolateAccountCache(t)
	fallback := sharedPath("cargo-build")
	if filepath.Base(filepath.Dir(fallback)) != "RustRight" {
		t.Fatalf("without GATE_CACHE_DIR the shared folder is RustRight in the account cache folder, got %q", fallback)
	}
	machine := t.TempDir()
	t.Setenv("GATE_CACHE_DIR", machine)
	first := sharedPath("cargo-build")
	if first != filepath.Join(machine, "cargo-build") {
		t.Fatalf("GATE_CACHE_DIR was not the shared folder: %q", first)
	}
	other := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "LOCALAPPDATA", "GATE_HOME"} {
		t.Setenv(name, other)
	}
	if again := sharedPath("cargo-build"); again != first {
		t.Fatalf("another HOME split the machine's shared folder: %q then %q", first, again)
	}
	t.Setenv("GATE_CACHE_DIR", "relative/cache")
	if _, err := sharedRoot(); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("a relative GATE_CACHE_DIR was accepted: %v", err)
	}
	if got := sharedPath("cargo-build"); !strings.HasPrefix(got, os.DevNull) {
		t.Fatalf("a refused shared folder still resolved to a usable path: %q", got)
	}
}

// A session that loads no shell profile (ssh, a cron job) has no GATE_CACHE_DIR: the recorded cache keeps it in the
// machine's one compile lane and build folder. Recording the cache keeps the recorded home.
func TestGateCacheRecordedForEverySession(t *testing.T) {
	isolateAccountCache(t)
	t.Cleanup(func() { _ = os.Remove(homeFile()) })
	gateHome, cache := t.TempDir(), t.TempDir()
	if cmdDoctor([]string{"--set-home", gateHome}) != exitOK || cmdDoctor([]string{"--set-cache", cache}) != exitOK {
		t.Fatal("the home and the cache were not recorded")
	}
	if recorded("home") != gateHome || sharedPath("compile-lane.lock") != filepath.Join(cache, "compile-lane.lock") {
		t.Fatalf("recorded home %q, compile lane %q", recorded("home"), sharedPath("compile-lane.lock"))
	}
	if cmdDoctor([]string{"--set-cache", "relative/cache"}) == exitOK || recorded("cache") != cache {
		t.Fatal("a relative cache was recorded")
	}
}

func TestRustupOwnershipAndDeadlineSurviveAnotherGateHome(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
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
