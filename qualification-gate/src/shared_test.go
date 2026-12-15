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
}

func TestSharedCompilerDirectoryAcrossGateHomes(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	build, identities, use := buildDir(), identitiesFile(), unitUseFile("shared")
	lane, maintenance, users := laneLock().path, sharedRetentionLock(), sharedUseDir()
	private := outputsDir("repo", "app")
	if !filepath.IsAbs(build) || strings.HasPrefix(build, home()+string(os.PathSeparator)) {
		t.Fatalf("the compiler directory is not independent of the gate home: %s", build)
	}
	unit := filepath.Join(build, "release", "build", "shared", "0123")
	if err := os.MkdirAll(unit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(use, M{"name": "shared", "at": now() - 30*86400}); err != nil {
		t.Fatal(err)
	}
	pin, why := pinSharedBuild(M{"id": "testing", "deadline": now() + 30})
	if why != "" {
		t.Fatal(why)
	}
	defer pin.release()
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	if buildDir() != build || identitiesFile() != identities || unitUseFile("shared") != use ||
		laneLock().path != lane || sharedRetentionLock() != maintenance || sharedUseDir() != users {
		t.Fatal("another gate home chose another compiler directory or ownership record")
	}
	if outputsDir("repo", "app") == private {
		t.Fatal("independent homes share writable final outputs")
	}
	// Tests have released the compile lane but still hold the usage pin.
	available := laneLock()
	if !available.acquire() {
		t.Fatal("a usage pin held the compile lane")
	}
	available.release()
	if code := cmdTrim([]string{"--days", "14"}); code == 0 || !exists(unit) {
		t.Fatalf("another home trimmed a shared unit while a job still used it: %d", code)
	}
	pin.release()
	if code := cmdTrim([]string{"--days", "14"}); code != 0 || exists(unit) || exists(use) {
		t.Fatalf("unused shared units did not become trimmable after the user ended: %d", code)
	}
	if entries, err := os.ReadDir(users); err != nil || len(entries) != 0 {
		t.Fatalf("an abandoned unlocked usage pin was not retired: %v %v", entries, err)
	}
}

func TestSharedPathsRefuseAnUnknownAccount(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, "")
	}
	t.Setenv("XDG_CACHE_HOME", "relative-cache-is-not-an-account-root")
	t.Setenv("GATE_HOME", t.TempDir())
	if _, err := sharedCacheRoot(); err == nil {
		t.Fatal("missing account identity selected a shared temporary directory")
	}
	if code := cmdPaths([]string{"--json"}); code != exitFailed {
		t.Fatalf("paths did not refuse an unknown account: %d", code)
	}
	if pin, why := pinSharedBuild(M{}); pin != nil || why == "" {
		t.Fatalf("an unknown account acquired shared compiler authority: %v %q", pin, why)
	}
	if code := cmdTrim(nil); code == 0 {
		t.Fatal("trim accepted an unknown account")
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
