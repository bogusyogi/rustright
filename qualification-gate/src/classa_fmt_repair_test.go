//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P003: the fmt checks of three crates in one folder run as one cargo fmt, not one cargo fmt per crate (the stand-in counts its calls).
func TestP003(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	for _, c := range []string{"a", "b", "c"} {
		r.write(c+"/lib.rs", "pub fn f() {}\n")
	}
	sha := r.commit()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Checks: []Check{
		{ID: "fmt-a", Dir: ".", Cmd: "cargo fmt -p a -- --check", Reads: []string{"a"}},
		{ID: "fmt-b", Dir: ".", Cmd: "cargo fmt -p b -- --check", Reads: []string{"b"}},
		{ID: "fmt-c", Dir: ".", Cmd: "cargo fmt -p c -- --check", Reads: []string{"c"}},
	}}
	defer func() { held = nil }()
	if doc, err := classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
		t.Fatalf("the fmt checks: %v %v", doc, err)
	}
	if got := strings.Count(readText(calls), "\n"); got != 1 {
		t.Errorf("three crates of one folder asked cargo %d times, want 1:\n%s", got, readText(calls))
	}
}

// P003: the shared run ends 1 and names b's file: b is red with its own lines, a and c pass, and cargo was called once.
func TestP003NamedCrateRedOthersPass(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	for _, c := range []string{"a", "b", "c"} {
		r.write(c+"/lib.rs", "pub fn f() {}\n")
	}
	sha := r.commit()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + calls + "\necho 'Diff in " + r.dir + "/b/lib.rs:1:'\necho '-old'\necho '+new'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Checks: []Check{
		{ID: "fmt-a", Dir: ".", Cmd: "cargo fmt -p a -- --check", Reads: []string{"a"}},
		{ID: "fmt-b", Dir: ".", Cmd: "cargo fmt -p b -- --check", Reads: []string{"b"}},
		{ID: "fmt-c", Dir: ".", Cmd: "cargo fmt -p c -- --check", Reads: []string{"c"}},
	}}
	defer func() { held = nil }()
	doc, err := classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()+60)
	if err != nil || doc["status"] != "fail" {
		t.Fatalf("the fmt checks: %v %v", doc, err)
	}
	want := map[string]string{"fmt-a": "pass", "fmt-b": "fail", "fmt-c": "pass"}
	for _, row := range doc["checks"].([]M) {
		if row["status"] != want[str(row, "id")] {
			t.Errorf("%s: %v, want %s", str(row, "id"), row["status"], want[str(row, "id")])
		}
		if str(row, "id") == "fmt-b" && !strings.Contains(readText(str(row, "log")), "+new") {
			t.Errorf("fmt-b keeps none of its own lines")
		}
	}
	if got := strings.Count(readText(calls), "\n"); got != 1 {
		t.Errorf("cargo was called %d times, want 1", got)
	}
}
