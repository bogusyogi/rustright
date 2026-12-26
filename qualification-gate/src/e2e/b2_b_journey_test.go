package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// compileCountB is how many times Cargo compiled a crate in the build steps of one workspace. A step that ran has its log's path under
// "log"; a step that did not run, or was stored, has none.
func compileCountB(t *testing.T, doc map[string]any, ws, crate string) int {
	t.Helper()
	steps, _ := at(doc, "build", "workspaces", ws, "steps").([]any)
	n := 0
	for _, s := range steps {
		if log, _ := at(s, "log").(string); log != "" {
			n += strings.Count(readText(t, log), "Compiling "+crate+" v")
		}
	}
	return n
}

// sharedCrateB writes one crate outside every repository, so that each repository names it by the same path.
func sharedCrateB(t *testing.T, j *journey, core string) string {
	t.Helper()
	dir := filepath.Join(j.tmp, "shared", core)
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte(crate(core)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "lib.rs"), []byte("pub fn two() -> u32 {\n    2\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// appB is a repository of one workspace and one crate, which uses the shared crate by its path and has a Cargo root of its own.
func appB(t *testing.T, b *envBox, app, core, shared string) {
	t.Helper()
	b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"app\"]\n"+release)
	b.write("rust-toolchain.toml", pin)
	b.write(".gitignore", "target/\n")
	b.write("app/Cargo.toml", crate(app, core+" = { path = "+tomlString(filepath.ToSlash(shared))+" }"))
	b.write("app/src/lib.rs", "pub fn three() -> u32 {\n    "+core+"::two() + 1\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
}

// TestJourneyP035SharedCrateCompilesOnce: three jobs in three repositories, each with its own Cargo root, use one crate by one path. Cargo compiles it once.
func TestJourneyP035SharedCrateCompilesOnce(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a crate that three jobs share compiles once", func(t *testing.T) {
		core := j.ownCrate("jrn_core")
		shared := sharedCrateB(t, j, core)
		boxes := []*envBox{j.envBox, j.project("second"), j.project("third")}
		total := 0
		for i, b := range boxes {
			app := j.ownCrate(fmt.Sprintf("jrn_app%d", i))
			appB(t, b, app, core, shared)
			doc := b.ask(0, "build", "--workspace", app)
			total += compileCountB(t, doc, app, core)
		}
		if total != 1 {
			t.Errorf("the shared crate was compiled %d times over three jobs and three Cargo roots, want once", total)
		}
	})
}

// TestJourneyP139InputOfAProducerThatHasNotPassedIsRefused: a QA workspace whose input the producer never stored is refused, and is told what to build first.
func TestJourneyP139InputOfAProducerThatHasNotPassedIsRefused(t *testing.T) {
	j := newJourney(t)
	j.step("a QA input whose producer has not passed and been stored is refused at run time", func(t *testing.T) {
		j.write(".gate.toml", "[workspace.tool]\ndir = \".\"\nkind = \"node\"\nbuild = [{ cmd = "+tomlString(stepCmd("pass"))+", outputs = [\"tool\"] }]\n\n"+
			"[workspace.qa]\ndir = \".\"\nkind = \"node\"\nbuild = [{ cmd = "+tomlString(stepCmd("pass"))+" }]\ninputs = [{ workspace = \"tool\", output = \"tool\" }]\n")
		j.commit("a QA input whose producer never ran")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "qa", "--json")
		if code == 0 || !strings.Contains(fmt.Sprint(doc), "has not passed and been stored") {
			t.Errorf("a QA input whose producer never stored it: exit %d, want a refusal that says so: %v", code, doc)
		}
	})
}
