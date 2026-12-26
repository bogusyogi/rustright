package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// compileCountB is how many times Cargo compiled a crate in the build steps of one workspace: each step's log holds Cargo's lines.
func compileCountB(t *testing.T, doc map[string]any, ws, crate string) int {
	t.Helper()
	steps, _ := at(doc, "build", "workspaces", ws, "steps").([]any)
	n := 0
	for _, s := range steps {
		log, _ := at(s, "log").(string)
		n += strings.Count(readText(t, log), "Compiling "+crate+" v")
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

// TestJourneyP138QaReusesTheDevCompile: a job of the dev repository compiles the shared crate, and the QA repository built after it compiles none of it.
func TestJourneyP138QaReusesTheDevCompile(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("QA compiles none of the crate that dev compiled", func(t *testing.T) {
		core := j.ownCrate("jrn_core")
		shared := sharedCrateB(t, j, core)
		dev := j.envBox
		qa := j.project("qa")
		appB(t, dev, j.ownCrate("jrn_dev"), core, shared)
		appB(t, qa, j.ownCrate("jrn_qa"), core, shared)
		if n := compileCountB(t, dev.ask(0, "build", "--workspace", j.ownCrate("jrn_dev")), j.ownCrate("jrn_dev"), core); n != 1 {
			t.Errorf("dev compiled the shared crate %d times, want once", n)
		}
		if n := compileCountB(t, qa.ask(0, "build", "--workspace", j.ownCrate("jrn_qa")), j.ownCrate("jrn_qa"), core); n != 0 {
			t.Errorf("QA compiled the shared crate %d times after dev, want none", n)
		}
	})
}

// TestJourneyP107LongFolderStillBuilds: a repository whose folder is about 300 characters long on Windows builds, and its workspace passes. Windows decides it.
func TestJourneyP107LongFolderStillBuilds(t *testing.T) {
	j := newJourney(t)
	j.step("a repository about 300 characters from the root builds", func(t *testing.T) {
		long := j.project(strings.Repeat("a-long-folder-name-", 12))
		if len(long.repo) < 280 {
			t.Fatalf("the repository folder is %d characters long, want about 300", len(long.repo))
		}
		long.writeConfig(planOf(nil, map[string]any{"id": "tool", "dir": ".", "build": []string{stepCmd("pass")}}))
		long.commit("a long folder")
		if doc := long.ask(0, "build", "--workspace", "tool"); at(doc, "build", "workspaces", "tool", "status") != "pass" {
			t.Errorf("a build in a folder of %d characters did not pass: %v", len(long.repo), doc)
		}
	})
}

// TestJourneyP139InputOfAProducerThatHasNotPassedIsRefused: a QA workspace whose input the producer never stored is refused, and is told what to build first.
func TestJourneyP139InputOfAProducerThatHasNotPassedIsRefused(t *testing.T) {
	j := newJourney(t)
	j.step("a QA input whose producer has not passed and been stored is refused at run time", func(t *testing.T) {
		producer := map[string]any{"id": "tool", "dir": ".", "build": []any{makes(stepCmd("pass"), "tool")}}
		qa := map[string]any{"id": "qa", "dir": ".", "build": []string{stepCmd("pass")}, "inputs": []any{map[string]any{"workspace": "tool", "output": "tool"}}}
		j.plan(planOf(nil, producer, qa))
		j.commit("a QA input whose producer never ran")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "qa", "--json")
		if code == 0 || !strings.Contains(fmt.Sprint(doc), "has not passed and been stored") {
			t.Errorf("a QA input whose producer never stored it: exit %d, want a refusal that says so: %v", code, doc)
		}
	})
}
