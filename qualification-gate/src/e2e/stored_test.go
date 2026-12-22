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

// Two builds of one commit, each naming other workspaces, both count. The second one's records replaced the first's, so crates built apart
// could not be published (MailRight, HeardRight), and what a release still needed was said only at signing, after 20 minutes (22 December 2026).
func TestStoredCountsEveryBuildOfTheCommit(t *testing.T) {
	b := newBox(t)
	space := func(id, step string) map[string]any {
		return map[string]any{"id": id, "dir": ".", "reads": []string{id + ".txt"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}, "tests": []string{step}}
	}
	b.write("one.txt", "1\n")
	b.write("two.txt", "2\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{space("one", stepCmd("pass")), space("two", stepCmd("pass")), space("broken", stepCmd("fail", "1"))}})
	b.write("broken.txt", "3\n")
	b.commit("three workspaces")
	if code, out, said := b.gate("build", "--workspace", "one", "--to", "package"); code != 0 || !strings.Contains(said, "a release of this commit also needs, not named here and with no stored pass: broken, two") {
		t.Fatalf("the first build does not say what a release still needs: %d\n%s%s", code, out, said)
	}
	if code, out, said := b.gate("build", "--workspace", "two", "--to", "package"); code != 0 || !strings.Contains(said, "no stored pass: broken\n") {
		t.Fatalf("the second build: %d\n%s%s", code, out, said)
	}
	for _, id := range []string{"one", "two"} {
		if code, out, _ := b.gate("stored", "--workspace", id, "--to", "build"); code != 0 || !strings.Contains(out, `"tests_status": "pass"`) {
			t.Fatalf("%s is not stored after two builds of its commit: %d %s", id, code, out)
		}
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "broken", "--json"); code != 1 {
		t.Fatalf("the broken workspace: %d %v", code, doc)
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "one", "--json"); code != 0 { // and what failed before is not taken for a pass, nor blamed on this build
		t.Fatalf("a passing build after another workspace failed: %d %v", code, doc)
	}
	if code, out, _ := b.gate("stored", "--to", "build"); code == 0 || !strings.Contains(out, `"build_status": "pass"`) || !strings.Contains(out, `"tests_status": "fail"`) {
		t.Fatalf("a commit with a failed workspace is stored as passing: %d %s", code, out)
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
	run := func(profile, home string, args ...string) (int, string) {
		bin := filepath.Join(root, profile, "RustRight", "bin", filepath.Base(gateBin)) // a copy of its own
		if !exists(bin) && (os.MkdirAll(filepath.Dir(bin), 0o755) != nil || os.WriteFile(bin, raw, 0o755) != nil) {
			t.Fatal("copying the gate")
		}
		c := exec.Command(bin, args...)
		c.Dir, c.Env = root, []string{"GATE_HOME=" + home, "PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
		for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "XDG_CACHE_HOME", "GATE_CACHE_DIR"} {
			c.Env = append(c.Env, name+"="+filepath.Join(root, profile))
		}
		out, _ := c.CombinedOutput()
		return c.ProcessState.ExitCode(), string(out)
	}
	line := func(out, with string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, with) {
				return strings.TrimSpace(l)
			}
		}
		t.Fatalf("gate doctor has no line with %q: %s", with, out)
		return ""
	}
	_, one := run("one", "", "doctor")
	_, two := run("two", "", "doctor")
	for _, with := range []string{"is writable", "one build folder for this machine: "} {
		if a, b := line(one, with), line(two, with); a != b || strings.Contains(a, root) {
			t.Fatalf("two profiles differ, or one has a folder of its own:\n%s\n%s", a, b)
		}
	}
	own := filepath.Join(root, "from-env")
	if _, out := run("two", own, "doctor"); !strings.Contains(line(out, "is writable"), own) || line(out, "one build folder") != line(one, "one build folder") {
		t.Fatalf("GATE_HOME did not win, or it changed the build folder: %s", out)
	}
	for _, args := range [][]string{{"doctor", "--set-home", "relative/home"}, {"doctor", "--set-cache", own}} {
		if code, out := run("one", "", args...); code != 2 {
			t.Fatalf("gate %v was taken (exit %d): %s", args, code, out)
		}
	}
}
