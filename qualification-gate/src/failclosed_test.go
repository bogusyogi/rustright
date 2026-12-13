package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGitFileModeChangesObjectIDsAndLsFiles(t *testing.T) {
	r := newRepo(t)
	r.write("script.sh", "#!/bin/sh\necho hi\n")
	sha1 := r.commit()
	r.git("update-index", "--chmod=+x", "script.sh")
	r.git("commit", "-q", "-m", "chmod +x")
	sha2 := r.git("rev-parse", "HEAD")
	ids1, err := objectIDs(r.dir, sha1, []string{"script.sh"})
	if err != nil {
		t.Fatal(err)
	}
	ids2, err := objectIDs(r.dir, sha2, []string{"script.sh"})
	if err != nil {
		t.Fatal(err)
	}
	if ids1[0][1] == ids2[0][1] {
		t.Fatalf("executable bit change did not change objectIDs: %v vs %v", ids1, ids2)
	}
	files1, err := lsFiles(r.dir, sha1, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	files2, err := lsFiles(r.dir, sha2, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if files1[0][1] == files2[0][1] {
		t.Fatalf("executable bit change did not change lsFiles: %v vs %v", files1, files2)
	}
}

func TestFingerprintCheckFailsClosed(t *testing.T) {
	cfg := &Config{Fingerprints: []string{"exit 7"}}
	if err := cfg.checkContext(); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("expected fingerprint failure error, got %v", err)
	}
}

func TestClassAGoPin(t *testing.T) {
	r := newRepo(t)
	r.write("qa/go.mod", "module qa\n\ngo 1.24\n")
	sha := r.commit()
	for _, tc := range []struct {
		version, cmd string
		reject       bool
	}{
		{"0:go1.27.5\r\nC:\\Go", "go vet ./...", false},
		{"0:go1.27.50\n/go", "go vet ./...", true},
		{"1:go1.27.5\n/go", "go vet ./...", true},
		{"error:could not run", "go vet ./...", true},
		{"0:go1.25.1\n/go", "go run ./selfcheck", true},
		{"0:go1.25.1\n/go", "node lint.mjs", false},
	} {
		cfg := &Config{
			Checks:     []Check{{ID: "qa-check", Dir: "qa", Cmd: tc.cmd, Reads: []string{"qa"}}},
			Workspaces: []Workspace{{ID: "qa", Dir: "qa", Kind: "go", Toolchain: "go1.27.5"}},
			ctxFor:     map[string]Context{"qa": {Go: []string{"go1.27.5", tc.version, "stand-in"}}},
		}
		_, err := planChecks(r.dir, sha, cfg)
		for _, got := range []error{cfg.checkContext(), err} {
			if (got != nil) != tc.reject || got != nil && !strings.Contains(got.Error(), "go1.27.5") {
				t.Errorf("%s, %q: want rejection %v, got %v", tc.cmd, tc.version, tc.reject, got)
			}
		}
	}
}

func TestSetupFailsWhenDeclaredOutputMissing(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "hi\n")
	sha := r.commit()
	steps := []Step{{Cmd: "echo ok", Reads: []string{"a.txt"}, Outputs: []string{"missing.out"}}}
	report, ok := setupRun(r.dir, sha, steps, r.dir, t.TempDir(), stepEnv(nil), t.TempDir(), func() float64 { return 30 }, "checks", Context{}, nil, nil)
	if ok || len(report) != 1 || report[0]["status"] != "fail" || !strings.Contains(str(report[0], "tail"), "declared output") {
		t.Fatalf("missing setup output should fail closed: ok=%v report=%v", ok, report)
	}
}

func TestNoteAnomalyWritesGitHubStepSummaryInActions(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GITHUB_ACTIONS", "true")
	summary := t.TempDir() + "/summary.md"
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	noteAnomalyGitHub(t.TempDir(), "deadbeef123456", "main", "build:1", "job1", "0123456789abcdef", []M{{"crate": "foo v1.0.0", "reason": "mystery"}})
	got := readText(summary)
	if !strings.Contains(got, "Gate cache anomaly") || !strings.Contains(got, "foo v1.0.0") || !strings.Contains(got, "0123456789abcdef") {
		t.Fatalf("GITHUB_STEP_SUMMARY missing anomaly line: %q", got)
	}
}

// rustright#15, B11 review, finding 1: what a tool answered was kept for the life of the process, and the gate's
// service lives for days. A tool updated in place between two requests was still the old one to the service.
// Each request asks again; within one request a question is asked once.
func TestAToolUpdatedBetweenTwoRequestsIsSeenByTheSecond(t *testing.T) {
	answer := filepath.Join(t.TempDir(), "version.txt")
	cmd := either(runtime.GOOS == "windows", "type ", "cat ") + answer
	_ = os.WriteFile(answer, []byte("tool 1.0\n"), 0o644)
	for i := 0; i < 40; i++ { // many requests, as a service sees
		(&Config{Fingerprints: []string{cmd}}).context(".")
	}
	_ = os.WriteFile(answer, []byte("tool 1.1\n"), 0o644)
	for i := 0; i < 40; i++ {
		if got := (&Config{Fingerprints: []string{cmd}}).context(".").Fingerprints[0][1]; got != "0:tool 1.1" {
			t.Fatalf("a request after the update saw the tool as it was: %q", got)
		}
	}
}

// B11 review, finding 3: a declared fingerprint was checked only at the repository's root. A workspace whose
// own rust-toolchain file pins another toolchain, under which the tool fails, had the failure put into its keys.
func TestAFingerprintThatFailsForOneWorkspaceStopsTheRequest(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("README.md", "root\n")
	r.write("app/rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	sha := r.commit()
	// The fingerprint runs in the gate's folder for the toolchain file in force: it fails only where one is.
	probe := either(runtime.GOOS == "windows", "if exist rust-toolchain.toml exit 3", "test ! -f rust-toolchain.toml")
	cfg := &Config{Fingerprints: []string{probe}, Workspaces: []Workspace{{ID: "app", Dir: "app"}}, repo: r.dir, sha: sha}
	if err := cfg.checkContext(); err == nil || !strings.Contains(err.Error(), "app") {
		t.Fatalf("a fingerprint failing for the app workspace was let through: %v", err)
	}
}

// B11 review, findings 4 and 5: the gate's copy of a toolchain file that could not be written left rustc to the
// machine's default, under the commit's pin; and a repository whose key could not be made was keyed as no
// repository at all. Both fail the request now.
func TestAContextThatCannotBeMadeFailsTheRequest(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("rust-toolchain", "1.100.1\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha}
	where, _, _ := cfg.toolchainDir(".")
	_ = os.RemoveAll(where)
	if err := os.WriteFile(where, []byte("a file where the folder goes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&Config{repo: r.dir, sha: sha}).checkContext(); err == nil || !strings.Contains(err.Error(), "toolchain") {
		t.Fatalf("a toolchain file that could not be copied was let through: %v", err)
	}
	if err := (&Config{repo: filepath.Join(t.TempDir(), "not-a-repository"), sha: sha}).checkContext(); err == nil {
		t.Fatal("a repository with no key was let through")
	}
}

// HeardRight, 11 December: two Class A checks under a pinned toolchain not yet fully on the machine each had rustup
// download it, at once, and one failed. No step downloads a toolchain now (RUSTUP_AUTO_INSTALL=0), and the gate
// asks rustup once, under one lock, with installing allowed, for each pinned file on the machine.
func TestAPinnedToolchainIsInstalledOnceAndNoStepInstallsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in rustc here is a shell script")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	if got := stepEnv(nil)["RUSTUP_AUTO_INSTALL"]; got != "0" {
		t.Fatalf("a step may download a toolchain: RUSTUP_AUTO_INSTALL=%q", got)
	}
	t.Setenv("RUSTUP_AUTO_INSTALL", "1")
	if got := stepEnv([]string{"RUSTUP_AUTO_INSTALL"})["RUSTUP_AUTO_INSTALL"]; got != "1" {
		t.Fatalf("a step list that names the setting lost it: %q", got)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\necho \"auto=${RUSTUP_AUTO_INSTALL:-allowed}\" >> " + calls + "\nsleep 0.3\necho rustc 1.100.1\n"
	if err := os.WriteFile(filepath.Join(bin, "rustc"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	where := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := []string{"PATH=" + os.Getenv("PATH"), "RUSTUP_AUTO_INSTALL=0"}
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- installPinned(where, env) }()
	}
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	if err := installPinned(where, env); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(calls); string(got) != "auto=allowed\n" {
		t.Fatalf("rustup was asked to install %q", got)
	}
}

// The Dell, 11 December: lld-link was turned on in the machine's Cargo configuration and the gate kept the
// results of the old linker. That configuration is in every step's key now; the gate's own block in it is not.
func TestTheMachinesCargoConfigurationIsInTheKey(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	cargoHome := t.TempDir()
	t.Setenv("CARGO_HOME", cargoHome)
	ensureHome()
	key := func() string { return digestOf((&Config{}).context(".")) }
	none := key()
	config := filepath.Join(cargoHome, "config.toml")
	_ = os.WriteFile(config, []byte(blockBegin+"\n[build]\nrustc-wrapper = \"gate-rustc\"\n"+blockEnd+"\n"), 0o644)
	if key() != none {
		t.Fatal("the gate's own block in the Cargo configuration changed the key")
	}
	_ = os.WriteFile(config, []byte("[target.x86_64-pc-windows-msvc]\nlinker = \"lld-link.exe\"\n"), 0o644)
	linked := key()
	if linked == none {
		t.Fatal("a linker set in the machine's Cargo configuration left the key as it was")
	}
	_ = os.WriteFile(config, []byte("[target.x86_64-pc-windows-msvc]\nlinker = \"link.exe\"\n"), 0o644)
	if key() == linked {
		t.Fatal("another linker gave the same key")
	}
}
