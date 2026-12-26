package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func retainW3CargoFixture(t *testing.T, target, cmd, kind, pkg string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"reason": "compiler-artifact", "package_id": pkg + " 0.1.0 (fixture)",
		"manifest_path": filepath.Join(target, "Cargo.toml"), "executable": self,
		"target":  map[string]any{"name": "fixture", "kind": []string{kind}},
		"profile": map[string]bool{"test": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatalf("fixture producer was not recognized: %s", cmd)
	}
	if why := keepTestExes(c, target, target, writeLog(t, string(body)+"\n"+cargoFinishedFixture), Env{}, func() float64 { return 30 }); why != "" {
		t.Fatal(why)
	}
}

func runW3CargoFixture(t *testing.T, target, cmd string) (int, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "stage3.log")
	code, _, timed, handled := runTestExes(cmd+" -- -test.run=TestAProgramOfAStep", target, target, Env{}, log, 30)
	if !handled || timed {
		t.Fatalf("Stage 3 %q handled=%t timed=%t: %s", cmd, handled, timed, readText(log))
	}
	return code, readText(log)
}

func TestW3CargoRetainedExecutablesRespectCompileEnvironment(t *testing.T) {
	target := t.TempDir()
	producerEnv, consumerEnv := "RUSTFLAGS='--cfg gate_fixture_a' ", "RUSTFLAGS='--cfg gate_fixture_b' "
	if runtime.GOOS == "windows" {
		producerEnv, consumerEnv = "set RUSTFLAGS=--cfg gate_fixture_a&& ", "set RUSTFLAGS=--cfg gate_fixture_b&& "
	}
	retainW3CargoFixture(t, target, producerEnv+"cargo test --release --tests --no-run", "test", "passes")
	for _, scope := range []string{"--tests", "--test fixture"} {
		if code, log := runW3CargoFixture(t, target, producerEnv+"cargo test --release "+scope); code != 0 || !strings.Contains(log, "test number") {
			t.Fatalf("matching prefix control %s: exit %d\n%s", scope, code, log)
		}
		if code, log := runW3CargoFixture(t, target, consumerEnv+"cargo test --release "+scope); code == 0 || strings.Contains(log, "test number") {
			t.Errorf("wrong compile environment was allowed for %s: exit %d\n%s", scope, code, log)
		}
	}
}

func TestW3CargoTestsScopeRunsRetainedUnitPrograms(t *testing.T) {
	for _, kind := range []string{"lib", "bin"} {
		t.Run(kind, func(t *testing.T) {
			target := t.TempDir()
			// Cargo --tests supplies unit programs along with integration programs.
			retainW3CargoFixture(t, target, "cargo test --release --tests --no-run", kind, "fails")
			code, log := runW3CargoFixture(t, target, "cargo test --release --tests")
			if code != 101 || !strings.Contains(log, "the shop is shut") {
				t.Fatalf("Cargo --tests omitted a failing %s unit program: exit %d\n%s", kind, code, log)
			}
		})
	}
}
