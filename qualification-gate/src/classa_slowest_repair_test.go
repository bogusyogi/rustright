package main

import (
	"runtime"
	"testing"
)

// P030: a Class A result names the three slowest checks it ran, slowest first, so a slow gate can be read from its result.
// The checks take about 0, 1, 2 and 3 seconds; the answer is the three longest, in order.
func TestP030SlowestThree(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	leaveFolder(t)
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	waits := func(seconds string) string { // cmd has no sleep; ping waits a second between two of its calls
		return either(runtime.GOOS == "windows", "ping -n "+map[string]string{"0": "1", "1": "2", "2": "3", "3": "4"}[seconds]+" 127.0.0.1", "sleep "+seconds)
	}
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}}, Checks: []Check{
		{ID: "d", Workspace: "app", Cmd: waits("0"), Reads: []string{"."}},
		{ID: "c", Workspace: "app", Cmd: waits("1"), Reads: []string{"."}},
		{ID: "b", Workspace: "app", Cmd: waits("2"), Reads: []string{"."}},
		{ID: "a", Workspace: "app", Cmd: waits("3"), Reads: []string{"."}},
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
