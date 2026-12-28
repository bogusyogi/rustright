package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func markerRollbackFixture(t *testing.T) (planStep, string, func() M) {
	t.Helper()
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("source.txt", "unchanged selected input\n")
	sha := r.commit()
	target, logs := t.TempDir(), t.TempDir()
	product := filepath.Join(target, "app")
	bin := t.TempDir()
	writeFakeTool(t, bin, "gate-fixture-package", "printf replacement > \""+product+"\"\n", "echo replacement>\""+product+"\"\r\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	step := planStep{Class: "package", Name: "package:1", Key: "target-marker-rollback", Cmd: "gate-fixture-package", Outputs: []string{"app"}, Run: true}
	if err := os.WriteFile(product, []byte("last good"), 0o644); err != nil {
		t.Fatal(err)
	}
	if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("could not establish known good artifact: %q", why)
	}
	run := func() M {
		rows := runSteps(M{"repo": r.dir, "id": "package-fixture", "repo_key": "package-fixture"}, []planStep{step},
			false, r.dir, stepEnv(nil), logs, &Workspace{ID: "app", Kind: "node", TimeoutS: 30}, sha, target)
		if len(rows) != 1 {
			t.Fatalf("expected exactly one package step: %v", rows)
		}
		return rows[0]
	}
	return step, target, run
}

func TestOutputPublicationWithWritableMarkerReplacesAndSeals(t *testing.T) {
	step, target, run := markerRollbackFixture(t)
	oldSeal := readText(sumsFile(step.Key))
	if row := run(); row["status"] != "pass" {
		t.Fatalf("valid output and marker did not succeed: %v", row)
	}
	if got, err := os.ReadFile(p("artifacts", step.Key, "app")); err != nil || !strings.Contains(string(got), "replacement") {
		t.Fatalf("successful publication did not retain candidate bytes: %q, %v", got, err)
	}
	if readText(sumsFile(step.Key)) == oldSeal || !outputsStored(step.Key, step.Outputs) ||
		str(readJSON(filepath.Join(target, ".gate-last-built.json")), step.Name) != step.Key {
		t.Fatal("successful publication did not bind new bytes and target marker")
	}
}
