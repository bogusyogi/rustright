package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPackagePlanBindsSealedProducerBytes(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := newRepo(t)
	repo.write("src.txt", "payload\n")
	sha := repo.commit()
	ws := &Workspace{ID: "app", Dir: ".", Kind: "node", Reads: []string{"src.txt"}, Build: []Step{{Cmd: "echo build", Outputs: []string{"payload"}}}, Tests: []Step{{Cmd: "echo test"}}, Package: []Step{{Cmd: "echo package"}}}
	plan := func() map[string]planStep {
		t.Helper()
		steps, err := workspacePlan(repo.dir, sha, &Config{}, ws, "package", false)
		if err != nil {
			t.Fatal(err)
		}
		byClass := map[string]planStep{}
		for _, step := range steps {
			byClass[step.Class] = step
		}
		for _, class := range []string{"build", "test", "package"} {
			if byClass[class].Key == "" {
				t.Fatalf("no %s key planned", class)
			}
		}
		return byClass
	}
	before := plan()
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "payload"), []byte("produced bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if why := copyOutputs(target, before["build"]); why != "" {
		t.Fatal(why)
	}
	if !outputsStored(before["build"].Key, []string{"payload"}) {
		t.Fatal("producer output was not sealed")
	}
	after := plan()
	if before["build"].Key != after["build"].Key || before["test"].Key == after["test"].Key ||
		before["package"].Key == after["package"].Key {
		t.Fatal("sealed producer bytes change the test and package keys, but not the build key")
	}
	if after["package"].Extra.BuildProof == "" || after["package"].Extra.BuildProof != after["test"].Extra.BuildProof {
		t.Fatal("planning package and test must use exactly the same producer seal")
	}
	ws.Tests[0].Cmd = "echo replacement test"
	if next := plan(); next["test"].Key == after["test"].Key || next["package"].Key != after["package"].Key {
		t.Fatal("changing only the test command must change its verdict key, not the package artifact key")
	}
}
