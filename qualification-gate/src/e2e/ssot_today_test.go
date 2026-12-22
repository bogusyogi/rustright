package e2e_test

import (
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// L240
func TestStepsRunAtTheCallersPriority(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	standardStub(b.write)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"},
		"b": []string{stepCmd("priority", b.ledger, "b")}, "build": []string{stepCmd("priority", b.ledger, "build")}, "tests": []string{stepCmd("priority", b.ledger, "tests")}}}})
	b.commit("steps that say their priority")
	own := exec.Command(testStepBin, "priority", b.ledger, "caller")
	own.Env = b.envList()
	if out, err := own.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("build: %d %s%s", code, out, errOut)
	}
	said := b.ledgerEvents("priority")
	if len(said) != 4 {
		t.Fatalf("want the caller and three steps: %v", said)
	}
	for _, step := range said[1:] {
		if step["value"] != said[0]["value"] {
			t.Fatalf("%v runs at priority %v, its caller at %v", step["where"], step["value"], said[0]["value"])
		}
	}
}

// L280: the app's own compile sets MACOSX_DEPLOYMENT_TARGET, and the steps beside it did not, so each rebuilt the other's crates.
func TestAnAppBuildAndTheStepsBesideItShareTheirCrates(t *testing.T) {
	t.Parallel()
	requireCargo(t)
	for name, want := range map[string]string{"14.0": "14.0", "": "10.13"} { // Tauri's own default is 10.13
		want, conf := want, `{"bundle":{"macOS":{"minimumSystemVersion":"`+name+`"}}}`
		t.Run("minimum "+want, func(t *testing.T) {
			b := newBox(t)
			crate := "gate_toy_target_" + strings.ReplaceAll(want, ".", "_")
			b.write("Cargo.toml", "[package]\nname = \""+crate+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
			b.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-env-changed=MACOSX_DEPLOYMENT_TARGET\");\n}\n")
			b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
			b.write("src-tauri/tauri.conf.json", conf)
			b.write(".gitignore", "target/\n")
			standardStub(b.write)
			b.write("Cargo.toml", "[package]\nname = \""+crate+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
			cargoIn(b, b.repo, "generate-lockfile", "--offline")
			app := "MACOSX_DEPLOYMENT_TARGET=" + want + " cargo build --release --locked --offline"
			if exeExt != "" {
				app = `set "MACOSX_DEPLOYMENT_TARGET=` + want + `" && cargo build --release --locked --offline`
			}
			b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo",
				"reads": []string{"src", "src-tauri", "build.rs", "Cargo.toml", "Cargo.lock"},
				"b":     []string{"cargo build --release --locked --offline"}, "build": []string{app},
				"tests": []string{stepCmd("envdump", b.ledger, "tests", "MACOSX_DEPLOYMENT_TARGET")}}}})
			b.commit("an app and a check beside it")
			code, out, errOut := b.gate("build", "--workspace", "app")
			at := regexp.MustCompile(`app build:1 runs, log (.+)`).FindStringSubmatch(errOut)
			if code != 0 || at == nil {
				t.Fatalf("build: %d %s%s", code, out, errOut)
			}
			if log := readText(t, strings.TrimSpace(at[1])); strings.Contains(log, "Compiling "+crate) || !strings.Contains(log, "Fresh "+crate) {
				t.Fatalf("the app's build compiled again what the step before it had built:\n%s", log)
			}
			if env := b.ledgerEvents("env"); len(env) != 1 || env[0]["env"].(map[string]any)["MACOSX_DEPLOYMENT_TARGET"] != want {
				t.Fatalf("the tests were given another target than the app: %v, want %s", env, want)
			}
		})
	}
}

// L242: the suite that guarded these failures was deleted, and nothing failed. testdata/failures.csv is the list of the SSOT
// (orthic RUSTRIGHT-GATE-ARCHITECTURE-SSOT.md §2): every row names its test, and every test it names is in this module.
func TestEveryFailureOnTheListHasItsTest(t *testing.T) {
	file, err := os.Open(filepath.Join("testdata", "failures.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows) < 361 { // 292 of the old list and 68 of 22 December 2026, under a header: a row is added, never taken out
		t.Fatalf("the list of failures: %d rows, %v", len(rows), err)
	}
	have, source := map[string]bool{}, regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
	for _, dir := range []string{".", "..", filepath.Join("..", "internal", "discover")} {
		files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
		for _, name := range files {
			for _, m := range source.FindAllStringSubmatch(readText(t, name), -1) {
				have[m[1]] = true
			}
		}
	}
	seen := map[string]bool{}
	for _, row := range rows[1:] {
		id, owner, tests := row[0], row[1], strings.Split(row[len(row)-1], "; ")
		if id == "" || seen[id] {
			t.Errorf("failure %q is listed twice or has no id", id)
		}
		seen[id] = true
		for _, name := range tests {
			if name, _, _ = strings.Cut(name, "/"); strings.TrimSpace(name) == "" || owner == "gate" && !have[name] {
				t.Errorf("failure %s (%s) has no test: %q is not in Gate's tests", id, row[2], name)
			}
		}
	}
}
