package main

import (
	"testing"
)

// P030: a Class A result names the three slowest checks it ran, slowest first, so a slow gate can be read from its result.
// The checks sleep 0, 0.4, 0.8 and 1.2 seconds; the answer is the three longest, in order.
func TestP030SlowestThree(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}}, Checks: []Check{
		{ID: "d", Workspace: "app", Cmd: "sleep 0", Reads: []string{"."}},
		{ID: "c", Workspace: "app", Cmd: "sleep 0.4", Reads: []string{"."}},
		{ID: "b", Workspace: "app", Cmd: "sleep 0.8", Reads: []string{"."}},
		{ID: "a", Workspace: "app", Cmd: "sleep 1.2", Reads: []string{"."}},
	}}
	doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	slowest, _ := doc["slowest"].([]M)
	for _, row := range slowest {
		id, _ := row["id"].(string)
		got = append(got, id)
	}
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("slowest = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("slowest = %v, want %v", got, want)
		}
	}
}
