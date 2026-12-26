package main

import (
	"testing"
)

// P248: a panic in one check is that check's fail, and the other checks still run. Seam: beforeCheck, nil in the gate, is
// called at the start of each check's goroutine. Red today: the panic is not recovered there and ends the test binary.
func TestP248PanicInACheckIsItsOwnFail(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}}, Checks: []Check{
		{ID: "boom", Workspace: "app", Cmd: "echo never", Reads: []string{"."}},
		{ID: "fine", Workspace: "app", Cmd: "echo ok", Reads: []string{"."}},
	}}
	beforeCheck = func(item *planItem) {
		if item.check.ID == "boom" {
			panic("injected")
		}
	}
	defer func() { beforeCheck = nil }()
	doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60)
	if err != nil {
		t.Fatalf("a panic in one check became an error of the run: %v", err)
	}
	rows, _ := doc["checks"].([]M)
	statuses := map[string]any{}
	for _, row := range rows {
		statuses[str(row, "id")] = row["status"]
	}
	if statuses["boom"] != "fail" {
		t.Errorf("the panicking check's status = %v; want fail", statuses["boom"])
	}
	if statuses["fine"] != "pass" {
		t.Errorf("the other check's status = %v; want pass: it must still run", statuses["fine"])
	}
}
