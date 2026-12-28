package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// These are inert stand-ins, not replacement programs. This exercises only
// whether the stored Cargo artifact proof notices a same-path byte change.
func TestCargoRetainedOutputProofRequiresUnchangedBytes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GATE_HOME", filepath.Join(dir, "gate-home"))
	artifact := filepath.Join(dir, "retained.fixture")
	const good, changed = "fixture evidence A", "fixture evidence B"
	if err := os.WriteFile(artifact, []byte(good), 0o755); err != nil {
		t.Fatal(err)
	}
	const command = "cargo test --release --no-run --lib"
	c, ok := parseCargoTest(command)
	if !ok {
		t.Fatal("producer did not parse")
	}
	m := cargoMessage{Reason: "compiler-artifact", Executable: artifact, ManifestPath: filepath.Join(dir, "Cargo.toml"), PackageID: "fixture 0.1.0"}
	m.Profile.Test = true
	m.Target.Name, m.Target.Kind = "fixture", []string{"lib"}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil).with("PATH", dir)
	if reason := keepTestExes(c, dir, dir, writeLog(t, string(b)+"\n"+cargoFinishedFixture), env, func() float64 { return 10 }); reason != "" {
		t.Fatal(reason)
	}
	if !testExesKept(dir, command) {
		t.Fatal("original retained output was not reusable")
	}
	if err := os.WriteFile(artifact, []byte(changed), 0o755); err != nil {
		t.Fatal(err)
	}
	if testExesKept(dir, command) {
		t.Error("a same-size rewritten file is not the retained Cargo output")
	}
	if err := os.WriteFile(artifact, []byte(good), 0o755); err != nil {
		t.Fatal(err)
	}
	if !testExesKept(dir, command) {
		t.Error("the exact original bytes should still qualify")
	}
}
