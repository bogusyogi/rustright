//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestP188: a step ended by a signal from outside is infrastructure, not a failure of its code (P188, 26 December 2026).
func TestP188(t *testing.T) {
	isolatedGate(t)
	r := newRepo(t)
	r.write("a.txt", "a\n")
	sha := r.commit()
	report := runSteps(M{"id": "0001-job", "repo": r.dir}, []planStep{{Name: "build:1", Class: "build", Key: "cc33", Cmd: "kill -9 $$", Run: true}},
		false, r.dir, stepEnv(nil), t.TempDir(), &Workspace{ID: "ws", Kind: "go", TimeoutS: 60}, sha, t.TempDir())
	if outcome := outcomeOf(M{"status": "fail", "steps": report}); len(report) != 1 || outcome != "infrastructure" {
		t.Fatalf("a step ended by a signal was reported as %v, outcome %q", report, outcome)
	}
}

// TestP046: a git that gives no answer is ended at its limit, and the question is reported as not answered (P046, 26 December 2026).
func TestP046(t *testing.T) {
	isolatedGate(t)
	stub := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nsleep 1000\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := gitProgram
	gitProgram = func() string { return stub }
	t.Cleanup(func() { gitProgram = saved })
	t.Setenv("GATE_GIT_ANSWER_S", "1") // the limit a test may shorten; the real one is goAnswerS
	answered := make(chan error, 1)
	go func() {
		_, err := gitRun(t.TempDir(), nil, "", "probe-p046")
		answered <- err
	}()
	select {
	case err := <-answered:
		if err == nil || !strings.Contains(err.Error(), "did not answer") || !strings.Contains(err.Error(), "may be busy") {
			t.Fatalf("a git that gave no answer was reported as %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a git that gave no answer was still waiting after 5 s")
	}
}

// TestP040: a step whose owner record cannot be written does not start (P040, 26 December 2026).
func TestP040(t *testing.T) {
	isolatedGate(t)
	saved := stepsFile
	t.Cleanup(func() { stepsFile = saved })
	stepsFile = filepath.Join(t.TempDir(), "no-such-folder", "run.steps")
	marker := filepath.Join(t.TempDir(), "started")
	code, _, _ := runLogged(fmt.Sprintf("touch '%s'", marker), false, t.TempDir(), stepEnv(nil), filepath.Join(t.TempDir(), "step.log"), 30)
	if _, err := os.Stat(marker); err == nil || code == 0 {
		t.Fatalf("a step whose owner record could not be written was started (exit %d)", code)
	}
	// The record written before a start has no pid: the next start's reads of the file take it for nothing alive, and do not wait on it.
	t.Run("a pending line with no pid", func(t *testing.T) {
		const id = "0001-pending"
		if err := os.MkdirAll(p("runs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stepsOf(id), []byte("pending\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		done := make(chan string, 1)
		go func() {
			endOrphans(id)
			done <- stepsLeft(id)
		}()
		select {
		case left := <-done:
			if left != "" {
				t.Fatalf("a pending line was taken for a living process: %s", left)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a pending line held up the end of its run for more than 5 s")
		}
	})
}
