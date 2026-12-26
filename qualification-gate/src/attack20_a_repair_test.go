package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Attack 20, fault 1: a go.mod that is not in the commit is read as having no replace, so one on disk that points outside
// the commit is not refused. The fetch must refuse it as it refuses a committed one.
func TestAttack20UncommittedGoModReplaceIsRefused(t *testing.T) {
	r := newRepo(t)
	r.write("ws/main.go", "package main\n")
	sha := r.commit()
	r.write("ws/go.mod", "module x\n\nreplace x => ../outside\n") // on disk after the commit: not in it
	if why := goReplaceOutside(r.dir, sha, "ws"); why == "" {
		t.Errorf("a go.mod that is not in the commit was read as having no replace outside the commit")
	}
}

// Attack 20, fault 2: a message of Cargo that does not decode is dropped, and with it the test program it names. The set
// of programs is then short, and a step that runs nothing answers as a pass. The read must refuse instead.
func TestAttack20UnreadableCargoMessageIsNotSilent(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "build.log")
	line := `{"reason":"compiler-artifact","profile":{"test":true},"target":{"name":"x","kind":["test"]},"executable":5}`
	if err := os.WriteFile(logPath, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readNoRunLog(logPath, t.TempDir()); err == nil {
		t.Errorf("a test program named by a message of Cargo that could not be read was dropped with no error")
	}
}
