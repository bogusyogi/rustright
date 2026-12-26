package main

import (
	"os"
	"path/filepath"
	"testing"
)

type setupStopFixture struct {
	run          func(func() float64) ([]M, bool)
	mark         string
	product      string
	markBytes    string
	productBytes []byte
	productMode  os.FileMode
	logPath      string
	logBytes     string
}

func newSetupStopFixture(t *testing.T) setupStopFixture {
	t.Helper()
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	enabled, stopped := endOnStop, stopping.Load()
	endOnStop = true
	stopping.Store(false)
	t.Cleanup(func() { endOnStop = enabled; stopping.Store(stopped) })
	r := newRepo(t)
	r.write(".gitignore", "/generated.txt\n")
	r.write("input", "selected input")
	sha := r.commit()
	marks, logs := t.TempDir(), t.TempDir()
	steps := []Step{{Cmd: "echo generated>generated.txt", Reads: []string{"input"}, Outputs: []string{"generated.txt"}}}
	run := func(left func() float64) ([]M, bool) {
		return setupRun(r.dir, sha, steps, r.dir, marks, stepEnv(nil), logs, left, "checks", Context{})
	}
	mark, product := filepath.Join(marks, "1.json"), filepath.Join(r.dir, "generated.txt")
	if rows, ok := run(func() float64 { return 30 }); !ok || len(rows) != 1 || rows[0]["status"] != "pass" {
		t.Fatalf("fixture must have a real earlier setup pass: %v, %v", ok, rows)
	}
	markBytes := readText(mark)
	if markBytes == "" || readText(product) == "" {
		t.Fatalf("fixture must have physical setup evidence: %q, %q", markBytes, readText(product))
	}
	logPath := filepath.Join(logs, "setup-1.log")
	logBytes := readText(logPath) + "old log remains evidence\n"
	if err := os.WriteFile(logPath, []byte(logBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	productBytes, err := os.ReadFile(product)
	if err != nil {
		t.Fatal(err)
	}
	productInfo, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(product); err != nil { // force a same-key attempt while preserving its last recorded evidence
		t.Fatal(err)
	}
	return setupStopFixture{run, mark, product, markBytes, productBytes, productInfo.Mode().Perm(), logPath, logBytes}
}

func TestUncancelledSetupRestoresAStaleTargetNormally(t *testing.T) {
	f := newSetupStopFixture(t)
	rows, ok := f.run(func() float64 { return 30 })
	if !ok || len(rows) != 1 || rows[0]["status"] != "pass" || readText(f.product) == "" || readText(f.mark) == "" || readText(f.logPath) == f.logBytes {
		t.Fatalf("ordinary setup did not actually run and retain proof: %v, %v", ok, rows)
	}
}

func TestStoppedSetupCanReadWarmProofWithoutStartingAnything(t *testing.T) {
	f := newSetupStopFixture(t)
	if err := os.WriteFile(f.product, f.productBytes, f.productMode); err != nil {
		t.Fatal(err)
	}
	stopping.Store(true)
	rows, ok := f.run(func() float64 {
		t.Error("cached-only proof unexpectedly checked a command's launch budget")
		return 0
	})
	if !ok || len(rows) != 1 || str(rows[0], "status") != "cached" ||
		readText(f.mark) != f.markBytes || readText(f.logPath) != f.logBytes || readText(f.product) != string(f.productBytes) {
		t.Fatalf("cached-only setup must report existing verified proof and leave bytes alone: %v (%v)", rows, ok)
	}
}
