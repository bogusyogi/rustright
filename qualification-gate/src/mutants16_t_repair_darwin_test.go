package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Mutant 95 (cli.go codesignProblem): a codesign that outlasts its wait is a refusal that says so; a quick answer is the answer.
func TestMutant95CodesignThatHangsIsARefusal(t *testing.T) {
	savedWait := signatureWait
	t.Cleanup(func() { signatureWait = savedWait })
	signatureWait = 10 * time.Second
	if said := codesignProblem("/usr/bin/true"); strings.Contains(said, "ran out of time") {
		t.Fatalf("a quick answer was named as a timeout: %q", said)
	}
	// codesign opens a named pipe for reading and waits for a writer that never comes.
	fifo := filepath.Join(t.TempDir(), "fifo")
	if out, err := exec.Command("mkfifo", fifo).CombinedOutput(); err != nil {
		t.Fatalf("setup: mkfifo: %v %s", err, out)
	}
	signatureWait = 200 * time.Millisecond
	if said := codesignProblem(fifo); said != "codesign: ran out of time" {
		t.Errorf("a codesign that hangs: %q; want the timeout named", said)
	}
}
