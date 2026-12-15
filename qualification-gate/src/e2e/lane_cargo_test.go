package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Revision 3 §2, reviewer 7650614004 (4): with one build folder for the machine, a running `cargo test` must not
// hold Cargo's lock on it while another repository compiles (G11). One repository's test waits on a file; the
// other's compile must finish while it waits. Every home has the compiler guard installed, so the test step may
// compile nothing, not even for doctests: its `b` step builds the tests and the step runs them alone.
func TestACompileGoesOnWhileAnotherRepositorysCargoTestRuns(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	hold, started := filepath.Join(b.tmp, "hold"), filepath.Join(b.tmp, "started")
	_ = os.WriteFile(hold, nil, 0o644)
	repo := func(name, lib string, ws map[string]any) string {
		dir := filepath.Join(b.tmp, name)
		_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
		for rel, text := range map[string]string{
			"Cargo.toml": "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"src/lib.rs": lib,
			".gitignore": "target/\n",
		} {
			_ = os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644)
		}
		cargoIn(b, dir, "generate-lockfile", "--offline")
		b.gitIn(dir, "init", "-q")
		b.gitIn(dir, "config", "user.email", "e2e@orthic.local")
		b.gitIn(dir, "config", "user.name", "E2E")
		b.gitIn(dir, "config", "core.autocrlf", "false")
		b.gitIn(dir, "config", "commit.gpgsign", "false")
		ws["id"], ws["dir"], ws["reads"] = "app", ".", []string{"src", "Cargo.toml", "Cargo.lock"}
		cfg, _ := json.Marshal(withStandard(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": []map[string]any{ws}}))
		_ = os.WriteFile(filepath.Join(dir, "gate.json"), cfg, 0o644)
		b.gitIn(dir, "add", "-A")
		b.gitIn(dir, "commit", "-q", "-m", name)
		return dir
	}
	quote := func(path string) string { return strings.ReplaceAll(filepath.ToSlash(path), `"`, `\"`) }
	waiting := repo("waits", "#[test]\nfn waits() {\n    std::fs::write(\""+quote(started)+"\", \"\").unwrap();\n"+
		"    for _ in 0..1200 {\n        if !std::path::Path::new(\""+quote(hold)+"\").exists() { return; }\n"+
		"        std::thread::sleep(std::time::Duration::from_millis(100));\n    }\n    panic!(\"held\");\n}\n",
		map[string]any{"b": []string{"cargo build --release --locked --offline --tests"}, "tests": []string{"cargo test --release --locked --offline --lib --bins --tests"}})
	compiling := repo("compiles", "pub fn one() -> u32 { 1 }\n", map[string]any{"b": []string{"cargo build --release --locked --offline"}})
	b.startServices()

	first := jobIDs(askIn(t, b, waiting, "b"))
	waitFor(t, "the first repository's cargo test to start", func() bool { _, err := os.Stat(started); return err == nil })
	second := jobIDs(askIn(t, b, compiling, "b"))
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("jobs: %v %v", first, second)
	}
	begun := time.Now()
	_, _, _ = b.gate("wait", "--timeout", "240", second[0])
	if got := jobResult(b, second[0]); got["status"] != "pass" {
		_ = os.Remove(hold)
		t.Fatalf("the compile beside a running cargo test: %v", got)
	}
	if _, err := os.Stat(hold); err != nil {
		t.Fatal("the hold was gone before the compile finished: the test did not run beside it")
	}
	t.Logf("the compile finished in %s while the other repository's cargo test ran", time.Since(begun).Round(time.Second))
	_ = os.Remove(hold)
	_, _, _ = b.gate("wait", "--timeout", "240", first[0])
	if got := jobResult(b, first[0]); got["status"] != "pass" {
		t.Fatalf("the waiting test's job: %v", got)
	}
}
