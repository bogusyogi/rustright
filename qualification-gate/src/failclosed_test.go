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
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in rustc here is a shell script")
	}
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
	script := "#!/bin/sh\necho \"auto=${RUSTUP_AUTO_INSTALL:-allowed}\" >> " + calls + "\nsleep 0.3\necho rustc 1.100.1\n"
	if err := os.WriteFile(filepath.Join(bin, "rustc"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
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
	if got, _ := os.ReadFile(calls); string(got) != "auto=allowed\n" {
		t.Fatalf("rustup was asked to install %q", got)
	}
	const failure = "rustup-fixture: permission denied while renaming the downloaded component"
	script = "#!/bin/sh\nprintf '%s\\n' '" + strings.Repeat("earlier download progress ", 2048) + failure + "' >&2\nexit 17\n"
	if err := os.WriteFile(filepath.Join(bin, "rustc"), []byte(script), 0o755); err != nil {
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

// Old gate's verdict-cache tests: a record of a pass that was cut short, or is of another key, is no pass, and the next pass writes it whole.
func TestABrokenRecordOfAPassIsNoPass(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	key := cacheKey("check", "x", "true", nil, Extra{Dir: "."})
	put := func() { cachePut(key, "check", "x", "c", "", 1, "true", nil, Extra{Dir: "."}) }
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
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}, {ID: "tool", Dir: "."}},
		Checks: []Check{{ID: "release-app", Workspace: "app", Cmd: says("machine"), Reads: []string{"."}}, {ID: "files", Cmd: says("files"), Reads: []string{"."}}}}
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
	tree, _ := treeOf(r.dir, sha)
	_ = writeJSON(resultFile("k", tree, "preflight"), M{"status": "pass", "tree": tree, "named": []string{"app", "tool"}})
	for id, want := range map[string]bool{"app": false, "tool": true} {
		if got := (&stageRun{repo: r.dir, sha: sha, tree: tree, rkey: "k", cfg: cfg, named: []string{id}, asked: []string{id}}).preflightPassed(); got != want {
			t.Errorf("a build of %s stands on the stored preflight: %v, want %v", id, got, want)
		}
	}
}

// A set-up that failed marked every check "not-run", those too that need none: the format error beside it was seen one build later (audits of 26 December 2026).
func TestAFailedSetUpHidesNoCheckThatNeedsNone(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	defer func() { held = nil }()
	for setup, want := range map[string][2]string{"exit 1": {"not-run", "fail"}, "exit 0": {"pass", "fail"}} {
		cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}}, Setup: []Step{{Cmd: setup}},
			Checks: []Check{{ID: "types", Cmd: "echo types", Reads: []string{"."}}, {ID: "fmt-app", Cmd: "exit 1", Reads: []string{"."}}, {ID: "lock-root", Cmd: "echo lock", Reads: []string{"."}}}}
		doc, err := classARun(r.dir, sha, cfg, nil, false, "k"+setup[5:], t.TempDir(), now()+60)
		if err == nil && setup == "exit 1" { // with nothing asked that needs it, it does not run at all
			cfg.Checks = []Check{{ID: "lock-alone", Cmd: "echo alone", Reads: []string{"."}}}
			if doc, err := classARun(r.dir, sha, cfg, nil, false, "alone", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" || len(objs(doc["setup"])) != 0 {
				t.Errorf("a lock check alone ran the set-up: %v %v", err, doc)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, row := range objs(doc["checks"]) {
			got[str(row, "id")] = str(row, "status")
		}
		if got["types"] != want[0] || got["fmt-app"] != want[1] || got["lock-root"] != "pass" && got["lock-root"] != "cached" || doc["status"] != "fail" {
			t.Errorf("set-up %q: %v, in all %v", setup, got, doc["status"])
		}
	}
}

// A check the request's time did not reach was started with a thousandth of a second and reported as failed. It is not run, and that is no pass.
func TestACheckTheTimeDidNotReachIsNotRunAndNoPass(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	defer func() { held = nil }()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Checks: []Check{{ID: "files", Cmd: "echo files", Reads: []string{"."}}}}
	doc, err := classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()-1)
	if err != nil {
		t.Fatal(err)
	}
	if rows := objs(doc["checks"]); len(rows) != 1 || rows[0]["status"] != "not-run" || rows[0]["reason"] != "over-deadline" || doc["status"] != "fail" {
		t.Errorf("a check that was never started: %v", doc)
	}
	if doc, err = classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
		t.Errorf("with time: %v %v", doc, err)
	}
}

// A step that is ended because the request's time is up says nothing of the code. One that runs over its own limit may hang: that is the code's.
func TestAStepEndedByTheRequestsTimeIsNoCodeFailure(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	long := either(runtime.GOOS == "windows", "ping -n 30 127.0.0.1 >nul", "sleep 30")
	for name, c := range map[string]struct {
		left, own float64
		cmd, want string
	}{
		"the request's time": {1.5, 60, long, "over-limit"},
		"its own limit":      {60, 1, long, "code-failure"},
		"a real failure":     {60, 60, "exit 1", "code-failure"},
	} {
		steps := runSteps(M{"id": "j", "repo": r.dir, "deadline": now() + c.left}, []planStep{{Name: "test:1", Class: "test", Key: "a-step", Cmd: c.cmd, Run: true}}, false, r.dir, stepEnv(nil),
			t.TempDir(), &Workspace{ID: "ws", Kind: "node", TimeoutS: int(c.own)}, sha, t.TempDir())
		if got := outcomeOf(M{"status": "fail", "steps": steps}); len(steps) != 1 || steps[0]["status"] != "fail" || got != c.want {
			t.Errorf("%s: %s, want %s: %v", name, got, c.want, steps)
		}
	}
}

// Waiting for the compile line ends in three ways, and only one of them is a fault of anything.
func TestAStopInLineIsNoCodeFailure(t *testing.T) {
	for reason, want := range map[string]string{"over-deadline: waited too long": "over-limit", "cancelled while it waited": "cancelled", "lock-fault: the disk": "infrastructure", "": "code-failure"} {
		if got := outcomeOf(M{"status": "fail", "steps": []M{{"name": "lane", "status": "fail", "reason": reason}, {"name": "b:1", "status": "not-run"}}}); got != want {
			t.Errorf("%q: %s, want %s", reason, got, want)
		}
	}
}

// A pass that could not be written was reported as a pass, and `gate stored` then knew nothing of it (audits of 25 December 2026).
func TestAPassThatCouldNotBeStoredIsSaid(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	defer func() { held = nil }()
	step := func(key string) []M {
		return runSteps(M{"id": "j", "repo": r.dir, "deadline": now() + 60}, []planStep{{Name: "test:1", Class: "test", Key: key, Cmd: "echo ok", Run: true}, {Name: "test:2", Class: "test", Key: key + "-2", Cmd: "echo ok", Run: true}},
			false, r.dir, stepEnv(nil), t.TempDir(), &Workspace{ID: "ws", Kind: "node", TimeoutS: 60}, sha, t.TempDir())
	}
	check := func() M {
		cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Checks: []Check{{ID: "files", Cmd: "echo files", Reads: []string{"."}}}}
		doc, err := classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()+60)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	if got := step("aa-good"); got[0]["status"] != "pass" || got[1]["status"] != "pass" {
		t.Fatalf("with a store: %v", got)
	}
	if err := os.RemoveAll(p("cache")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p("cache"), nil, 0o644); err != nil { // a file where the folder goes: nothing can be written there, on any system
		t.Fatal(err)
	}
	got := step("aa-lost")
	if got[0]["status"] != "fail" || got[0]["reason"] != "not-stored" || !strings.Contains(str(got[0], "tail"), "passed, but") || got[1]["status"] != "not-run" {
		t.Errorf("a step whose pass could not be stored: %v", got)
	}
	if kind := outcomeOf(M{"status": "fail", "steps": got}); kind != "infrastructure" {
		t.Errorf("it is called %s", kind)
	}
	doc := check()
	if row := objs(doc["checks"])[0]; doc["status"] != "fail" || row["status"] != "fail" || row["reason"] != "not-stored" {
		t.Errorf("a check whose pass could not be stored: %v", doc)
	}
}
