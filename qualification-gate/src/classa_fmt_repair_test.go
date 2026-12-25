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
	leaveFolder(t)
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

// fmtStandIn is a cargo that answers red for each crate in bad whose -p is among its arguments, names only that crate's file, and
// stops at the first one (as cargo fmt may). It records every call in calls.
func fmtStandIn(t *testing.T, repo string, calls string, bad ...string) string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$@\" >> " + calls + "\n"
	for _, c := range bad {
		script += "case \" $* \" in *\" -p " + c + " \"*) echo 'Diff in " + repo + "/" + c + "/lib.rs:1:'; echo '+new'; exit 1;; esac\n"
	}
	script += "exit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// P003: a red run names b; the crates it does not name are asked again together, without b, and pass: two calls.
func TestP003NamedCrateRedOthersPass(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	for _, c := range []string{"a", "b", "c"} {
		r.write(c+"/lib.rs", "pub fn f() {}\n")
	}
	sha := r.commit()
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("PATH", fmtStandIn(t, r.dir, calls, "b")+string(os.PathListSeparator)+os.Getenv("PATH"))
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
	if got := strings.Count(readText(calls), "\n"); got != 2 {
		t.Errorf("cargo was called %d times, want 2:\n%s", got, readText(calls))
	}
}

// P003: the run names b and never reaches c; the second run names c, the third ends 0 for a: a passes, b and c are red, three calls.
func TestP003CrateNeverReachedIsRedWhenItsRunNamesIt(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	for _, c := range []string{"a", "b", "c"} {
		r.write(c+"/lib.rs", "pub fn f() {}\n")
	}
	sha := r.commit()
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("PATH", fmtStandIn(t, r.dir, calls, "b", "c")+string(os.PathListSeparator)+os.Getenv("PATH"))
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
	want := map[string]string{"fmt-a": "pass", "fmt-b": "fail", "fmt-c": "fail"}
	for _, row := range doc["checks"].([]M) {
		if row["status"] != want[str(row, "id")] {
			t.Errorf("%s: %v, want %s", str(row, "id"), row["status"], want[str(row, "id")])
		}
	}
	if got := strings.Count(readText(calls), "\n"); got != 3 {
		t.Errorf("cargo was called %d times, want 3:\n%s", got, readText(calls))
	}
}

// P003: a check with a time limit of its own is not shared: it runs alone under that limit. Here b runs alone and a and c share one run: two calls.
func TestP003OwnTimeLimitRunsAlone(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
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
		{ID: "fmt-b", Dir: ".", Cmd: "cargo fmt -p b -- --check", Reads: []string{"b"}, TimeoutS: 900},
		{ID: "fmt-c", Dir: ".", Cmd: "cargo fmt -p c -- --check", Reads: []string{"c"}},
	}}
	defer func() { held = nil }()
	if doc, err := classARun(r.dir, sha, cfg, nil, false, "k", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
		t.Fatalf("the fmt checks: %v %v", doc, err)
	}
	if got := strings.Count(readText(calls), "\n"); got != 2 {
		t.Errorf("cargo was called %d times, want 2 (a and c together, b alone):\n%s", got, readText(calls))
	}
}
