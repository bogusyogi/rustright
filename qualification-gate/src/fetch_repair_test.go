package main

import (
	"strings"
	"testing"
)

// P078: a go.mod whose replace names a folder outside the commit is refused before the fetch reads anything from it.
func TestP078(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("go.mod", "module example.com/app\n\ngo 1.22\n\nreplace example.com/lib => ../outside\n")
	sha := r.commit()
	ws := &Workspace{ID: "app", Dir: ".", Kind: "go", TimeoutS: 60}
	row, code := fetchWorkspace(r.dir, sha, "k", "p078", ws, stepEnv(nil), now()+60)
	if code == exitOK || !strings.Contains(str(row, "tail"), "outside the commit") {
		t.Errorf("a replace outside the commit was not refused: exit %d, %v", code, row)
	}
}
