package main

import (
	"path/filepath"
	"testing"
)

func TestRealEmptySetupInventoryDoesNotMeanInfrastructureFailure(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("seed", "committed inputs")
	sha := r.commit()
	marks, logs := t.TempDir(), t.TempDir()
	for range 2 {
		rows, ok := setupRun(r.dir, sha, []Step{{Cmd: "echo harmless", Reads: []string{"seed"}}},
			r.dir, marks, stepEnv(nil), logs, func() float64 { return 30 }, "empty-inventory-fixture", Context{})
		if !ok || len(rows) != 1 || rows[0]["status"] != "pass" {
			t.Fatalf("empty inventory is neither a fault nor a reusable success: %v (%v)", rows, ok)
		}
		mark := readJSON(filepath.Join(marks, "1.json"))
		made, _ := mark["made"].(M)
		if mark == nil || len(strs(mark["produced"])) != 0 || len(made) != 0 {
			t.Fatalf("empty inventory must not forge produced files: %v", mark)
		}
	}
}
