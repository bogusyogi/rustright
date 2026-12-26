package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCargoHumanFormatProducerStillKeepsArtifacts(t *testing.T) {
	for _, tc := range []struct {
		cmd, want string
		keep      bool
	}{
		{"cargo test --no-run --lib", "cargo test --no-run --lib " + messageFormat, true},
		{"cargo test --no-run --message-format=human --lib", "cargo test --no-run " + messageFormat + " --lib", true},
		{"cargo test --no-run --lib --message-format human -- --ignored", "cargo test --no-run --lib " + messageFormat + " -- --ignored", true},
		{"cargo test --no-run --lib --message-format=short", "cargo test --no-run --lib --message-format=short", false},
		{"cargo test --no-run --lib --message-format=json", "cargo test --no-run --lib --message-format=json", false},
	} {
		got, parsed, keep := noRunCommand(tc.cmd)
		if strings.Join(strings.Fields(got), " ") != tc.want || keep != tc.keep {
			t.Errorf("%q: retained=%v invocation=%q; want retained=%v invocation=%q", tc.cmd, keep, got, tc.keep, tc.want)
		}
		if !tc.keep {
			continue
		}
		defaultProducer, ok := parseCargoTest("cargo test --no-run --lib")
		if !ok || parsed.key() != defaultProducer.key() || parsed.docKey() != defaultProducer.docKey() {
			t.Errorf("%q: explicit human format changed test selection or doctest evidence", tc.cmd)
		}
	}
}

func TestCargoHumanProducerArtifactAndCacheAdmission(t *testing.T) {
	dir := t.TempDir()
	const record = `{"reason":"compiler-artifact","manifest_path":"Cargo.toml","package_id":"fixture 0.1.0 (path+file:///fixture)","executable":"fixture","target":{"kind":["lib"],"name":"fixture"},"profile":{"test":true}}`
	name, script := "cargo", "#!/bin/sh\n[ \"$3\" = "+messageFormat+" ] || exit 17\nprintf '%s\\n' '"+record+"' '"+strings.TrimSpace(cargoFinishedFixture)+"'\n"
	if runtime.GOOS == "windows" {
		name, script = "cargo.cmd", "@if not \"%*\"==\"test --no-run "+messageFormat+" --lib\" exit /b 17\r\n@echo "+record+"\r\n@echo "+strings.TrimSpace(cargoFinishedFixture)+"\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil)
	for key := range env {
		if strings.EqualFold(key, "PATH") {
			delete(env, key)
		}
	}
	env["PATH"] = dir
	const defaultCmd, humanCmd = "cargo test --no-run --lib", "cargo test --no-run --message-format=human --lib"
	if got := keyedCmd(defaultCmd, false); got != defaultCmd+"\x00retained-test-scope\x00doctests --locked" {
		t.Errorf("default producer cache identity changed: %q", got)
	}
	if got := keyedCmd(humanCmd, false); got == humanCmd {
		t.Error("new artifact-retaining producer would reuse old proof lacking artifacts")
	}
	cmd, c, ok := noRunCommand(humanCmd)
	if !ok {
		t.Fatal("human producer did not enter artifact collection")
	}
	logPath := filepath.Join(dir, "cargo.log")
	if code, _, timeout := runLogged(cmd, false, dir, env, logPath, 10); code != 0 || timeout {
		t.Fatalf("Cargo fixture did not receive machine-format argv: exit=%d timeout=%v log=%q", code, timeout, readText(logPath))
	}
	if problem := keepTestExes(c, dir, dir, logPath, env, func() float64 { return 10 }); problem != "" {
		t.Fatal(problem)
	}
	var sets map[string]testSet
	if readJSONInto(testExesFile(dir), &sets) == nil || len(sets[c.key()].Exes) != 1 || sets[c.key()].Exes[0].Exe != "fixture" {
		t.Fatalf("expected actual parsed and retained fixture artifact, got %+v", sets)
	}
}

const cargoFinishedFixture = `{"reason":"build-finished","success":true}` + "\n"
