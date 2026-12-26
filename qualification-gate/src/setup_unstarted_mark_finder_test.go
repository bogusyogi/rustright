package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestExpiredSetupDoesNotEraseEarlierValidEvidence(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write(".gitignore", "generated.txt\n")
	r.write("input.txt", "fixture\n")
	sha := r.commit()
	steps := []Step{
		// No declared or generated files: this step will be asked again.
		{Cmd: "echo uncached", Reads: []string{"input.txt"}},
		{Cmd: "echo generated > generated.txt", Reads: []string{"input.txt"}, Outputs: []string{"generated.txt"}},
	}
	marks, logs := t.TempDir(), t.TempDir()
	run := func(capS func() float64) ([]M, bool) {
		return setupRun(r.dir, sha, steps, r.dir, marks, stepEnv(nil), logs, capS, "checks", Context{})
	}
	if report, ok := run(func() float64 { return 30 }); !ok || len(report) != 2 || report[1]["status"] != "pass" {
		t.Fatalf("control: setup did not produce an earlier pass: ok=%v report=%v", ok, report)
	}
	mark := filepath.Join(marks, "2.json")
	before, err := os.ReadFile(mark)
	if err != nil || len(before) == 0 {
		t.Fatalf("control: no earlier setup evidence: %s %v", before, err)
	}
	keys, err := setupKeys(r.dir, sha, steps, "checks", Context{})
	if err != nil || !markValid(readJSON(mark), keys[1], r.dir, steps[1].Outputs) {
		t.Fatalf("control: prior mark does not actually validate: %v", err)
	}

	remaining := 1
	report, ok := run(func() float64 {
		if remaining > 0 {
			remaining--
			return 30
		}
		return 0
	})
	if ok || len(report) != 2 || report[0]["status"] != "pass" || report[1]["status"] != "not-run" || report[1]["reason"] != "over-deadline" || report[1]["timed_out"] == true {
		t.Fatalf("expected first setup to pass and second to stop before execution: ok=%v report=%v", ok, report)
	}
	after, err := os.ReadFile(mark)
	if err != nil || !bytes.Equal(before, after) || !markValid(readJSON(mark), keys[1], r.dir, steps[1].Outputs) {
		t.Errorf("a setup step that never ran erased its earlier verified mark: %v", err)
	}
}
