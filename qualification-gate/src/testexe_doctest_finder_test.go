package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestRetainedDoctestEvidenceWrittenOnlyAfterPassing(t *testing.T) {
	target := t.TempDir()
	var cargo, failure, success string
	if runtime.GOOS == "windows" {
		cargo, failure, success = "cargo.cmd", "@exit /b 101\r\n", "@exit /b 0\r\n"
	} else {
		cargo, failure, success = "cargo", "#!/bin/sh\nexit 101\n", "#!/bin/sh\nexit 0\n"
	}
	env := stepEnv(nil)
	for k := range env {
		if strings.EqualFold(k, "PATH") {
			delete(env, k)
		}
	}
	env["PATH"] = target
	c, ok := parseCargoTest("cargo test --release --no-run")
	if !ok {
		t.Fatal("build command did not parse")
	}
	docLog := filepath.Join(target, "doc.log")
	for _, script := range []string{failure, success, failure} {
		if err := os.WriteFile(filepath.Join(target, cargo), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		buildLog := filepath.Join(target, "build.log")
		message := `{"reason":"compiler-artifact","profile":{"test":true},"target":{"name":"sample","kind":["lib"],"doctest":true},"executable":"sample","package_id":"sample 0.1.0 (path+file:///fixture)"}` + "\n"
		if err := os.WriteFile(buildLog, []byte(message+cargoFinishedFixture), 0o644); err != nil {
			t.Fatal(err)
		}
		pass := script == success
		if got := keepTestExes(c, target, target, buildLog, env, func() float64 { return 30 }); (got == "") != pass {
			t.Fatalf("Stage 2 pass=%t, got %q", pass, got)
		}
		for _, cmd := range []string{"cargo test --release --doc", "cargo test --release --doc --message-format=human", "cargo test --release --doc --message-format=json", "cargo test --release --doc -- --ignored", "cargo test --release --doc --lib", "cargo test --doc"} {
			want := pass && (cmd == "cargo test --release --doc" || cmd == "cargo test --release --doc --message-format=human")
			if code, _, timed, handled := runTestExes(cmd, target, target, Env{}, docLog, 30); (code == 0) != want || timed || !handled {
				t.Errorf("Stage 2 pass=%t: %q: code=%d timeout=%t handled=%t", pass, cmd, code, timed, handled)
			}
		}
	}
}
