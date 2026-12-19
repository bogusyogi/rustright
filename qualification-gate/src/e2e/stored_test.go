package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A commit's build stays stored after another commit is built in the same workspace (rustright#54): the shared target
// and setup move on, the commit's own record and stored outputs do not.
func TestStoredSurvivesALaterBuildOfAnotherCommit(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{
		"id": "root", "dir": ".", "reads": []string{"lock.txt"},
		"setup": []map[string]any{{"cmd": stepCmd("check", b.ledger, "setup"), "reads": []string{"lock.txt"}}},
		"b":     []string{stepCmd("pass")},
		"build": []any{map[string]any{"cmd": stepCmd("made", "out.txt", "built"), "outputs": []string{"out.txt"}, "reads": []string{"lock.txt"}}, stepCmd("check", b.ledger, "compile")},
	}}})
	b.write("lock.txt", "one\n")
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
	before := len(b.ledgerEvents("check"))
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
