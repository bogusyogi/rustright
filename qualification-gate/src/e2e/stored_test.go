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

// Every copy of the gate in every profile reads the one record of the account, and builds in the one folder. Until 22 December 2026 a
// copy read the record beside itself and a profile had a build folder of its own.
func TestEveryProfileHasTheAccountsHomeAndBuildFolder(t *testing.T) {
	root := t.TempDir()
	raw, err := os.ReadFile(gateBin)
	if err != nil {
		t.Fatal(err)
	}
	account := filepath.Join(root, "account")
	run := func(profile string, env []string, args ...string) (int, string) {
		bin := filepath.Join(root, profile, "RustRight", "bin", filepath.Base(gateBin)) // a copy of its own
		if !exists(bin) && (os.MkdirAll(filepath.Dir(bin), 0o755) != nil || os.WriteFile(bin, raw, 0o755) != nil) {
			t.Fatal("copying the gate")
		}
		c := exec.Command(bin, args...)
		c.Dir, c.Env = root, append(env, "GATE_TEST_ACCOUNT="+account, "PATH="+os.Getenv("PATH"), "SYSTEMROOT="+os.Getenv("SYSTEMROOT"))
		for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "XDG_CACHE_HOME", "GATE_CACHE_DIR"} {
			c.Env = append(c.Env, name+"="+filepath.Join(root, profile))
		}
		out, _ := c.CombinedOutput()
		return c.ProcessState.ExitCode(), string(out)
	}
	builds := "one build folder for this machine: " + filepath.Join(account, ".cache", "RustRight") + "\n"
	if _, out := run("one", nil, "doctor"); !strings.Contains(out, filepath.Join(account, ".simple-gate")) || !strings.Contains(out, builds) {
		t.Fatalf("with nothing recorded the home is the account's: %s", out)
	}
	if code, _ := run("one", nil, "doctor", "--set-home", "relative/home"); code != 2 {
		t.Fatalf("a relative home was recorded (exit %d)", code)
	}
	if code, _ := run("one", nil, "doctor", "--set-cache", filepath.Join(root, "elsewhere")); code != 2 {
		t.Fatalf("the build folder can be changed (exit %d)", code)
	}
	want := filepath.Join(root, "recorded-home")
	if code, out := run("one", nil, "doctor", "--set-home", want); code != 0 {
		t.Fatalf("--set-home: %d %s", code, out)
	}
	for _, profile := range []string{"one", "two"} {
		if _, out := run(profile, nil, "doctor"); !strings.Contains(out, "home "+want+" is writable") || !strings.Contains(out, builds) {
			t.Fatalf("profile %s does not use the account's home and build folder: %s", profile, out)
		}
	}
	if _, out := run("two", []string{"GATE_HOME=" + filepath.Join(root, "from-env")}, "doctor"); !strings.Contains(out, "from-env is writable (GATE_HOME)") || !strings.Contains(out, builds) {
		t.Fatalf("GATE_HOME did not win, or it changed the build folder: %s", out)
	}
}
