package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A commit's build stays stored after another commit is built in the same workspace (rustright#54): the shared target
// and setup move on, the commit's own record and stored outputs do not.
func TestStoredSurvivesALaterBuildOfAnotherCommit(t *testing.T) {
	b := newBox(t)
	install := []map[string]any{{"cmd": stepCmd("install", b.ledger, "setup"), "reads": []string{"lock.txt"}, "outputs": []string{"node_modules"}}}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "beside", "dir": ".", "reads": []string{"lock.txt"}, "setup": install,
		"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}, {
		"id": "root", "dir": ".", "reads": []string{"lock.txt"}, "setup": install,
		"b":     []string{stepCmd("pass")},
		"build": []any{map[string]any{"cmd": stepCmd("made", "out.txt", "built"), "outputs": []string{"out.txt"}, "reads": []string{"lock.txt"}}, stepCmd("check", b.ledger, "compile")},
	}}})
	b.write("lock.txt", "one\n")
	b.write(".gitignore", "node_modules\n") // setup makes it in the folder itself
	a := b.commit("commit A")
	build := func() {
		t.Helper()
		if code, doc := gateJSON(t, b, "build", ".", "--workspace", "root", "--json"); code != 0 || doc["status"] != "pass" {
			t.Fatalf("gate build: %d %v", code, doc)
		}
	}
	stored := func(sha string) (int, string) {
		t.Helper()
		code, out, _ := b.gate("stored", ".", "--commit", sha, "--workspace", "root", "--to", "build")
		return code, out
	}
	build()
	b.write("lock.txt", "two\n") // a file setup and the build read
	b2 := b.commit("commit B")
	build()
	shared := len(b.ledgerEvents("check"))
	if code, doc := gateJSON(t, b, "build", ".", "--workspace", "beside", "--json"); code != 0 {
		t.Fatalf("the workspace beside it: %d %v", code, doc)
	}
	build() // pnpm wrote the time of its last install into the node_modules both use: that alone makes no setup stale
	before := len(b.ledgerEvents("check"))
	if before != shared+1 {
		t.Fatalf("two workspaces with one node_modules ran %d setups and builds, want the second's setup only", before-shared)
	}
	for _, sha := range []string{a, b2} {
		if code, out := stored(sha); code != 0 || !strings.Contains(out, `"not_stored": []`) || !strings.Contains(out, `"out.txt"`) {
			t.Fatalf("%s stored after both were built: %d %s", sha, code, out)
		}
	}
	if len(b.ledgerEvents("check")) != before {
		t.Fatal("asking what is stored ran a step")
	}
	b.git("checkout", "-q", a)
	build() // the shared target and setup hold B: building A again must run both
	if got := len(b.ledgerEvents("check")); got != before+2 {
		t.Fatalf("building A again ran %d steps, want setup and compile", got-before)
	}
	b.git("checkout", "-q", "-")
	var doc struct {
		Workspaces map[string]struct {
			Stored []struct{ Folder string }
		}
	}
	if _, out := stored(a); json.Unmarshal([]byte(out), &doc) != nil || len(doc.Workspaces["root"].Stored) != 1 {
		t.Fatalf("A is not stored once: %s", out)
	}
	folder := doc.Workspaces["root"].Stored[0].Folder
	if err := os.WriteFile(filepath.Join(folder, "out.txt"), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := stored(a); code == 0 || !strings.Contains(out, `"build:1"`) || strings.Contains(out, `"not_stored": []`) {
		t.Fatalf("a tampered output is still stored: %d %s", code, out)
	}
}

// The gate's home is GATE_HOME, else the one recorded in config.json beside the installed bin folder, else ~/.simple-gate
// (rustright#53): a process with no login profile finds the same store.
func TestHomeComesFromTheRecordedConfigWhenGateHomeIsUnset(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "RustRight", "bin", filepath.Base(gateBin))
	raw, err := os.ReadFile(gateBin)
	if err != nil || os.MkdirAll(filepath.Dir(bin), 0o755) != nil || os.WriteFile(bin, raw, 0o755) != nil {
		t.Fatalf("copying the gate: %v", err)
	}
	run := func(args ...string) (int, string) {
		c := exec.Command(bin, args...)
		c.Dir, c.Env = root, []string{"HOME=" + filepath.Join(root, "user"), "USERPROFILE=" + filepath.Join(root, "user"), "PATH=" + os.Getenv("PATH")}
		out, _ := c.CombinedOutput()
		return c.ProcessState.ExitCode(), string(out)
	}
	if _, out := run("doctor"); !strings.Contains(out, filepath.Join(root, "user", ".simple-gate")) || !strings.Contains(out, "(default)") {
		t.Fatalf("with nothing recorded the home is the default: %s", out)
	}
	if code, _ := run("doctor", "--set-home", "relative/home"); code != 2 || exists(filepath.Join(root, "RustRight", "config.json")) {
		t.Fatalf("a relative home was recorded (exit %d)", code)
	}
	want := filepath.Join(root, "recorded-home")
	if code, out := run("doctor", "--set-home", want); code != 0 {
		t.Fatalf("--set-home: %d %s", code, out)
	}
	if _, out := run("doctor"); !strings.Contains(out, "home "+want+" is writable") || !strings.Contains(out, "config.json") {
		t.Fatalf("the recorded home was not used: %s", out)
	}
	cache := filepath.Join(root, "recorded-cache") // a session without GATE_CACHE_DIR (ssh) had a second cache and a second compile lane
	if code, out := run("doctor", "--set-cache", cache); code != 0 {
		t.Fatalf("--set-cache: %d %s", code, out)
	}
	if code, _ := run("doctor", "--set-cache", "relative/cache"); code == 0 {
		t.Fatal("a relative cache was recorded")
	}
	if _, out := run("doctor"); !strings.Contains(out, "shared cache "+cache) || !strings.Contains(out, "home "+want+" is writable") {
		t.Fatalf("the recorded cache was not used, or it cost the recorded home: %s", out)
	}
	rotated := filepath.Join(root, "RustRight", "release", "current", "bin", filepath.Base(gateBin)) // install.ps1's layout shares RustRight\config.json
	if err := os.MkdirAll(filepath.Dir(rotated), 0o755); err != nil || os.WriteFile(rotated, raw, 0o755) != nil {
		t.Fatal("copying the gate to release/current/bin")
	}
	c0 := exec.Command(rotated, "doctor")
	c0.Dir, c0.Env = root, []string{"HOME=" + filepath.Join(root, "user"), "PATH=" + os.Getenv("PATH")}
	if out, _ := c0.CombinedOutput(); !strings.Contains(string(out), "home "+want+" is writable") {
		t.Fatalf("the release/current copy did not read RustRight/config.json: %s", out)
	}
	c := exec.Command(bin, "doctor")
	c.Dir, c.Env = root, []string{"GATE_HOME=" + filepath.Join(root, "from-env"), "PATH=" + os.Getenv("PATH")}
	if out, _ := c.CombinedOutput(); !strings.Contains(string(out), "from-env is writable (GATE_HOME)") {
		t.Fatalf("GATE_HOME did not win: %s", out)
	}
}
