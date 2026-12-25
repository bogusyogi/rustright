package main

import (
	"os"
	"path/filepath"
	"testing"
)

// An integration-only Stage 2 can populate the same Cargo package/profile
// entry, without running any of that library's doctests. Stage 3 must not
// report pass for an explicit --doc step on the strength of that entry.
func TestExplicitDoctestRequiresRetainedStageTwoProof(t *testing.T) {
	target := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const command = "cargo test --release --doc"
	set := testSet{Exes: []testExe{{Name: "integration", Kind: "test", Exe: exe}}}
	if code, _, timed, handled := runTestExes(command, target, target, Env{}, filepath.Join(target, "doc.log"), 30); code == 0 || timed || !handled {
		t.Fatalf("absent evidence could reach Cargo: code=%d timeout=%t handled=%t", code, timed, handled)
	}
	for _, lib := range []bool{true, false} {
		set.Lib = lib
		if err := writeJSON(testExesFile(target), map[string]testSet{"--release": set}); err != nil {
			t.Fatal(err)
		}
		code, _, timeout, handled := runTestExes(command, target, target, Env{}, filepath.Join(target, "doc.log"), 30)
		if !handled || timeout || code == 0 {
			t.Errorf("Stage 2 legacy library signal=%t: code=%d timeout=%t handled=%t", lib, code, timeout, handled)
		}
	}
}
