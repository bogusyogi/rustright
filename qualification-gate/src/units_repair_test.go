package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// A test binary started as "plan-for-p109 <repo> <sha>" plans the checks of p109Config in a process of its own, where git is first
// looked up on the PATH that the test set. gitProgram is memoised per process, so a test cannot reach it in its own process (P109, 26 December 2026).
func init() {
	if len(os.Args) == 4 && os.Args[1] == "plan-for-p109" {
		planned, err := planChecks(os.Args[2], os.Args[3], p109Config(), nil, false)
		if err != nil {
			fmt.Println("plan:", err)
			os.Exit(1)
		}
		fmt.Println(len(planned))
		os.Exit(0)
	}
}

// p109Config is 400 checks over 20 folders: two per folder and index. It names the files only; the parent writes them.
func p109Config() *Config {
	cfg := &Config{}
	for i := 0; i < 200; i++ {
		dir := "d" + string(rune('a'+i%20))
		cfg.Checks = append(cfg.Checks, Check{ID: "whole" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, TimeoutS: 60})
		cfg.Checks = append(cfg.Checks, Check{ID: "each" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, Files: []string{"*.txt"}, TimeoutS: 60})
	}
	return cfg
}

// P109 (Legion, batch 3): planning 400 checks starts a fixed number of git processes on every system. Windows has no shell, so a
// batch file counts its calls there, where units_test.go skipped the check.
// Break that turns it red: classa.go, planChecks, the first statement of `for _, check := range cfg.Checks {` becomes `_ = trunkOf(repo)`:
// one git start per check (trunkOf runs git rev-parse).
func TestP109PlanningStartsFewGitProcesses(t *testing.T) {
	r := newRepo(t)
	t.Setenv("GATE_HOME", t.TempDir())
	for i := 0; i < 200; i++ {
		dir := "d" + string(rune('a'+i%20))
		r.write(dir+"/f.txt", "x\n")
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
	// The child is a process of its own, so its first git lookup happens under this PATH (appended later in the list, so it is the last value).
	child := exec.Command(os.Args[0], "plan-for-p109", r.dir, sha)
	child.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("planning in its own process failed: %v\n%s", err, out)
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(string(out))); n != 400 {
		t.Fatalf("plan: %d items, want 400", n)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("the git stand-in was never asked, so the count proves nothing: %v", err) // a stand-in that is not on PATH shows no calls at all
	}
	if used := strings.Count(string(log), "\n"); used < 1 || used > 25 {
		t.Fatalf("planning 400 checks started %d git processes; it should be a fixed number, one per distinct folder at most", used)
	}
}
