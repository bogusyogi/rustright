//go:build !windows

package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

// #25: a crate named as the one that failed in a shared run is a failure of its own, not a timeout.
func TestMutantsNamedCrateInASharedRunIsNotATimeout(t *testing.T) {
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
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := doc["checks"].([]M)
	for _, row := range rows {
		if row["id"] == "fmt-b" {
			if row["status"] != "fail" {
				t.Errorf("fmt-b status = %v; want fail", row["status"])
			}
			if row["timed_out"] == true {
				t.Errorf("fmt-b, named by its own file in the shared run, is recorded as timed out")
			}
		}
	}
}

// #73, #76: a copy whose bytes cannot be written is an error, not a staged file. The file size limit stops the write.
func TestMutantsStageBinaryWriteFailureIsAnError(t *testing.T) {
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, make([]byte, 8192), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "bin", "gate")
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1024, Max: old.Max}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old) }()
	if tmp, err := stageBinary(src, dst); err == nil {
		t.Errorf("a copy that could not be written was staged as %q with no error", tmp)
	}
}

// #85: Windows PowerShell's signature answer: a bad status is the problem named, and a good one is no problem. The stand-in
// powershell.exe is a script under a fake SystemRoot.
func TestMutantsAuthenticodeAnswer(t *testing.T) {
	root := t.TempDir()
	ps := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if err := os.MkdirAll(filepath.Dir(ps), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SystemRoot", root)
	exe := filepath.Join(t.TempDir(), "gate.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ps, []byte("#!/bin/sh\necho 'status Invalid'\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := authenticodeProblem(exe); got != "status Invalid" {
		t.Errorf("a bad signature was given the problem %q; want %q", got, "status Invalid")
	}
	if err := os.WriteFile(ps, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := authenticodeProblem(exe); got != "" {
		t.Errorf("a good signature was given the problem %q", got)
	}
}
