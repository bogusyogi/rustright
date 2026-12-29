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
	if err := cfg.checkContext(true, "build", nil); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("expected fingerprint failure error, got %v", err)
	}
}

func TestSetupFailsWhenDeclaredOutputMissing(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "hi\n")
	sha := r.commit()
	steps := []Step{{Cmd: "echo ok", Reads: []string{"a.txt"}, Outputs: []string{"missing.out"}}}
	report, ok := setupRun(r.dir, sha, steps, r.dir, t.TempDir(), stepEnv(nil), t.TempDir(), func() float64 { return 30 }, "checks", Context{})
	if ok || len(report) != 1 || report[0]["status"] != "fail" || !strings.Contains(str(report[0], "tail"), "declared output") {
		t.Fatalf("missing setup output should fail closed: ok=%v report=%v", ok, report)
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
		(&Config{Fingerprints: []string{cmd}}).contextFor(".", "", true)
	}
	_ = os.WriteFile(answer, []byte("tool 1.1\n"), 0o644)
	for i := 0; i < 40; i++ {
		if got := (&Config{Fingerprints: []string{cmd}}).contextFor(".", "", true).Fingerprints[0][1]; got != "0:tool 1.1" {
			t.Fatalf("a request after the update saw the tool as it was: %q", got)
		}
	}
}

// B11 review, finding 3: a declared fingerprint was checked only at the repository's root. A workspace whose
// own rust-toolchain file pins another toolchain, under which the tool fails, had the failure put into its keys.
func TestAFingerprintThatFailsForOneWorkspaceStopsTheRequest(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("README.md", "root\n")
	r.write("app/rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	sha := r.commit()
	// The fingerprint runs in the gate's folder for the toolchain file in force: it fails only where one is.
	probe := either(runtime.GOOS == "windows", "if exist rust-toolchain.toml exit 3", "test ! -f rust-toolchain.toml")
	cfg := &Config{Fingerprints: []string{probe}, Workspaces: []Workspace{{ID: "app", Dir: "app"}}, repo: r.dir, sha: sha, probeOnly: true}
	if err := cfg.checkContext(true, "build", nil); err == nil || !strings.Contains(err.Error(), "app") {
		t.Fatalf("a fingerprint failing for the app workspace was let through: %v", err)
	}
}

// B11 review, findings 4 and 5: the gate's copy of a toolchain file that could not be written left rustc to the
// machine's default, under the commit's pin; and a repository whose key could not be made was keyed as no
// repository at all. Both fail the request now.
func TestAContextThatCannotBeMadeFailsTheRequest(t *testing.T) {
	isolateAccountCache(t)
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
	if err := (&Config{repo: r.dir, sha: sha, Workspaces: []Workspace{{ID: "w", Dir: "."}}}).checkContext(true, "build", nil); err == nil || !strings.Contains(err.Error(), "toolchain") {
		t.Fatalf("a toolchain file that could not be copied was let through: %v", err)
	}
	if err := (&Config{repo: filepath.Join(t.TempDir(), "not-a-repository"), sha: sha, Checks: []Check{{Dir: "."}}}).checkContext(false, "check", nil); err == nil {
		t.Fatal("a repository with no key was let through")
	}
}

// HeardRight, 11 December: two Class A checks under a pinned toolchain not yet fully on the machine each had rustup
// download it, at once, and one failed. No step downloads a toolchain now (RUSTUP_AUTO_INSTALL=0), and the gate
// asks rustup once, under one lock, with installing allowed, for each pinned file on the machine.
func TestAPinnedToolchainIsInstalledOnceAndNoStepInstallsOne(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("RUSTUP_HOME", t.TempDir())
	ensureHome()
	if got := stepEnv(nil)["RUSTUP_AUTO_INSTALL"]; got != "0" {
		t.Fatalf("a step may download a toolchain: RUSTUP_AUTO_INSTALL=%q", got)
	}
	t.Setenv("RUSTUP_AUTO_INSTALL", "1")
	if got := stepEnv([]string{"RUSTUP_AUTO_INSTALL"})["RUSTUP_AUTO_INSTALL"]; got != "1" {
		t.Fatalf("a step list that names the setting lost it: %q", got)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	sh := "echo \"auto=${RUSTUP_AUTO_INSTALL:-allowed}\" >> \"" + calls + "\"\nsleep 0.3\necho rustc 1.100.1\n"
	cmd := "if defined RUSTUP_AUTO_INSTALL (>>\"" + calls + "\" echo auto=%RUSTUP_AUTO_INSTALL%) else (>>\"" + calls + "\" echo auto=allowed)\r\n" +
		"for /L %%i in (1,1,10000) do @rem\r\necho rustc 1.100.1\r\n"
	writeFakeCompiler(t, bin, "rustc", sh, cmd)
	where := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := []string{"PATH=" + os.Getenv("PATH"), "RUSTUP_AUTO_INSTALL=0", "RUSTUP_HOME=" + os.Getenv("RUSTUP_HOME")}
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- installPinned(where, env, now()+30) }()
	}
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	if err := installPinned(where, env, now()+30); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(calls); strings.ReplaceAll(string(got), "\r\n", "\n") != "auto=allowed\n" {
		t.Fatalf("rustup was asked to install %q", got)
	}
	const failure = "rustup-fixture: permission denied while renaming the downloaded component"
	sh = "printf '%s\\n' '" + strings.Repeat("earlier download progress ", 2048) + failure + "' >&2\nexit 17\n"
	cmd = "for /L %%i in (1,1,2048) do @echo earlier download progress 1>&2\r\n" +
		"echo " + failure + " 1>&2\r\nexit /b 17\r\n"
	file := filepath.Join(bin, "rustc")
	body := "#!/bin/sh\n" + sh
	if runtime.GOOS == "windows" {
		file = filepath.Join(bin, "rustc.exe.gate-test-tool.cmd")
		body = "@echo off\r\n" + cmd
	}
	if err := os.WriteFile(file, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	failed := t.TempDir()
	err := installPinned(failed, env, now()+30)
	if err == nil || !strings.Contains(err.Error(), failure) || !strings.Contains(err.Error(), "exited 17") || len(err.Error()) > 20*1024 {
		t.Fatalf("the actual bounded installer stderr was lost: %v", err)
	}
	if exists(filepath.Join(failed, ".installed")) {
		t.Fatal("a failed installer wrote a successful completion marker")
	}
}

// The Dell, 11 December: lld-link was turned on in the machine's Cargo configuration and the gate kept the
// results of the old linker. That configuration is in every step's key now; the gate's own block in it is not.
func TestTheMachinesCargoConfigurationIsInTheKey(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	cargoHome := t.TempDir()
	t.Setenv("CARGO_HOME", cargoHome)
	ensureHome()
	key := func() string { return digestOf((&Config{}).contextFor(".", "", true)) }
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

// Old gate's verdict-cache tests: a record of a pass that was cut short, or is of another key, is no pass, and the next pass writes it whole.
func TestABrokenRecordOfAPassIsNoPass(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	key := cacheKey("check", "x", "true", nil, Extra{Dir: "."})
	put := func() { cachePut(key, "check", "x", "c", "", 1, "") }
	if put(); !cacheGet(key) {
		t.Fatal("a stored pass is not found")
	}
	whole, err := os.ReadFile(cachePath(key))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"", string(whole[:len(whole)/2]), strings.Replace(string(whole), key, "another", 1)} {
		if err := os.WriteFile(cachePath(key), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if cacheGet(key) {
			t.Errorf("a broken record is a pass: %q", text)
		}
	}
	if put(); !cacheGet(key) {
		t.Error("the next pass did not replace the broken record")
	}
}

// L336: what a release asks of the machine (the signing identity, the disk, the credentials, the registry) was answered from a pass of last week, since the files were the same.
func TestWhatAReleaseAsksOfTheMachineIsAskedAgain(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	ran := filepath.Join(t.TempDir(), "ran-") // a file for each: they run at once, and Windows lets one write at a time
	says := func(word string) string { return "echo " + word + " >> " + ran + word }
	fault := filepath.Join(t.TempDir(), "machine-probe-failed")
	machineCmd := says("machine") + ` && if test -f "` + fault + `"; then exit 9; fi`
	if runtime.GOOS == "windows" {
		machineCmd = says("machine") + ` && if exist "` + fault + `" exit /b 9`
	}
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}, {ID: "tool", Dir: "."}},
		Checks: []Check{{ID: "release-app", Workspace: "app", Cmd: machineCmd, Reads: []string{"."}}, {ID: "files", Cmd: says("files"), Reads: []string{"."}}}}
	defer func() { held = nil }()
	for range 2 {
		if doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
			t.Fatalf("the checks: %v %v", doc, err)
		}
	}
	if machine, files := readText(ran+"machine"), readText(ran+"files"); strings.Count(machine, "machine") != 2 || strings.Count(files, "files") != 1 {
		t.Errorf("asked twice, the checks ran:\n%s%s", machine, files)
	}
	if !classAPassed(r.dir, sha, cfg, []string{"app"}, false) { // `gate stored` still tells what passed
		t.Error("the pass of a release check is not on record")
	}

	if err := os.WriteFile(fault, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60)
	checked := false
	for _, row := range objs(doc["checks"]) {
		if exit, _ := num(row, "exit"); row["id"] == "release-app" && row["status"] == "fail" && exit == 9 {
			checked = true
		}
	}
	if err != nil || doc["status"] != "fail" || !checked || strings.Count(readText(ran+"machine"), "machine") != 3 {
		t.Fatalf("did not execute and fail the real machine check with unchanged committed files: %v %v", doc, err)
	}
	if classAPassed(r.dir, sha, cfg, []string{"app"}, false) {
		t.Error("the already-rejected machine property still passes the Class A query")
	}
	if !classAPassed(r.dir, sha, cfg, []string{"tool"}, false) {
		t.Error("the independent ordinary check lost its still-valid result")
	}
	if err := os.Remove(fault); err != nil {
		t.Fatal(err)
	}
	if doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60); err != nil ||
		doc["status"] != "pass" || !classAPassed(r.dir, sha, cfg, []string{"app"}, false) ||
		strings.Count(readText(ran+"machine"), "machine") != 4 || strings.Count(readText(ran+"files"), "files") != 1 {
		t.Errorf("fresh successful machine readiness should restore only its own verdict: %v %v", doc, err)
	}
	tree, _ := treeOf(r.dir, sha)
	_ = writeJSON(resultFile("k", tree, "preflight"), M{"schema": "rustright.preflight/1", "commit": sha, "status": "pass", "tree": tree, "named": []string{"app", "tool"}})
	for id, want := range map[string]bool{"app": false, "tool": true} {
		if got := (&stageRun{repo: r.dir, sha: sha, tree: tree, rkey: "k", cfg: cfg, named: []string{id}, asked: []string{id}}).preflightPassed(); got != want {
			t.Errorf("a build of %s stands on the stored preflight: %v, want %v", id, got, want)
		}
	}
}
