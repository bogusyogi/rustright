package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// P109 (Legion, batch 3): planning 400 checks starts a fixed number of git processes on every system. Windows has no shell, so a
// batch file counts its calls there, where units_test.go skipped the check.
// Break that turns it red: classa.go, planChecks, the first statement of `for _, check := range cfg.Checks {` becomes `_ = trunkOf(repo)`:
// one git start per check (trunkOf runs git rev-parse).
func TestP109PlanningStartsFewGitProcesses(t *testing.T) {
	r := newRepo(t)
	t.Setenv("GATE_HOME", t.TempDir())
	cfg := &Config{}
	for i := 0; i < 200; i++ {
		dir := "d" + string(rune('a'+i%20))
		r.write(dir+"/f.txt", "x\n")
		cfg.Checks = append(cfg.Checks, Check{ID: "whole" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, TimeoutS: 60})
		cfg.Checks = append(cfg.Checks, Check{ID: "each" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, Files: []string{"*.txt"}, TimeoutS: 60})
	}
	sha := r.commit()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	name, script := "git", fmt.Sprintf("#!/bin/sh\necho >> '%s'\nexec '%s' \"$@\"\n", calls, real)
	if runtime.GOOS == "windows" {
		name, script = "git.cmd", fmt.Sprintf("@echo off\r\necho.>> \"%s\"\r\n\"%s\" %%*\r\n", calls, real)
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	planned, err := planChecks(r.dir, sha, cfg, nil, false)
	if err != nil || len(planned) != 400 {
		t.Fatalf("plan: %d items, %v", len(planned), err)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("the git stand-in was never asked, so the count proves nothing: %v", err) // a stand-in that is not on PATH shows no calls at all
	}
	if used := strings.Count(string(log), "\n"); used < 1 || used > 25 {
		t.Fatalf("planning 400 checks started %d git processes; it should be a fixed number, one per distinct folder at most", used)
	}
}
