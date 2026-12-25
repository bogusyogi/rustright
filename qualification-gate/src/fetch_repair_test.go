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

// A9-2: the folder of a replace is judged as it is written, for a workspace in a subfolder and in Windows' spelling too.
func TestReplaceOutsideInEverySpelling(t *testing.T) {
	r := newRepo(t)
	for spelling, outside := range map[string]bool{
		"../lib": false, "./own": false, `..\lib`: false, "example.com/other v1.2.3": false,
		"../../lib": true, "/abs/lib": true, `..\..\lib`: true, `C:\lib`: true, "D:/lib": true, `\\server\lib`: true, `"/abs/lib"`: true,
	} {
		r.write("app/go.mod", "module example.com/app\n\ngo 1.22\n\nreplace example.com/lib => "+spelling+"\n")
		if why := goReplaceOutside(r.dir, r.commit(), "app"); (why != "") != outside {
			t.Errorf("replace => %s from app/: %q, outside the commit: %v", spelling, why, outside)
		}
	}
}
