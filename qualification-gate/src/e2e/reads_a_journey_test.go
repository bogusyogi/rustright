package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestJourneyWebStepFeedsCargo (26 December 2026): a web step makes dist/a.txt, which git ignores, and the crate's build script names it with
// rerun-if-changed and embeds it. A build with nothing changed takes every step from the store. A file the crate reads that is changed by
// hand compiles the crate again, and the build names it, while the web step's own pass stays stored: the build then ships the hand-made file.
// A file the crate reads that is deleted fails the crate's step. A file that nothing reads changes nothing.
func TestJourneyWebStepFeedsCargo(t *testing.T) {
	readsJourneyT(t, "cargo")
}

// TestJourneyWebStepFeedsANodeWorkspace is the same journey for a workspace of kind node with a cargo step, the shape of the desktop apps.
func TestJourneyWebStepFeedsANodeWorkspace(t *testing.T) {
	readsJourneyT(t, "node")
}

// readsJourneyT runs the journey for one workspace kind. The steps are one build of the crate, and the crate's own output is in its step's log.
func readsJourneyT(t *testing.T, kind string) {
	requireCargo(t)
	j := newJourney(t)
	r := j.project("reads")

	r.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"app\"]\n"+release)
	r.write("app/Cargo.toml", crate("jrn_dist"))
	r.write("app/build.rs", "fn main() {\n"+
		"    println!(\"cargo:rerun-if-changed=../dist/a.txt\");\n"+
		"    let text = std::fs::read_to_string(\"../dist/a.txt\").expect(\"read ../dist/a.txt\");\n"+
		"    println!(\"cargo:warning=read ../dist/a.txt: {}\", text.trim());\n"+
		"    println!(\"cargo:rustc-env=JRN_TEXT={}\", text.trim());\n}\n")
	r.write("app/src/lib.rs", "pub fn text() -> &'static str {\n    env!(\"JRN_TEXT\")\n}\n")
	r.write(".gitignore", "target/\ndist/\ncache/\n")
	r.write("README.md", "one\n")
	r.write("cache/junk.bin", "first\n") // ignored, and read by nothing
	cargoIn(r, r.repo, "generate-lockfile", "--offline")
	r.plan(planOf([]map[string]any{check("ok", stepCmd("pass"))}, map[string]any{"id": "app", "dir": ".", "kind": kind,
		"b":     []string{stepCmd("edit", "dist/a.txt", "built")},
		"build": []string{"cargo build --release --locked --offline --workspace"}}))

	// build runs the workspace's build as JSON and returns its steps by name, with the gate's stderr. A build that exits other than want ends the step.
	build := func(t *testing.T, want int) (map[string]map[string]any, string) {
		t.Helper()
		code, out, errOut := r.gateIn(r.repo, "build", "--workspace", "app", "--json")
		if code != want {
			t.Fatalf("build exit %d, want %d\n%s%s", code, want, out, errOut)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("build is not JSON: %v\n%s", err, out)
		}
		rows := map[string]map[string]any{}
		list, _ := at(doc, "build", "workspaces", "app", "steps").([]any)
		for _, s := range list {
			if row, ok := s.(map[string]any); ok {
				rows[fmt.Sprint(row["name"])] = row
			}
		}
		return rows, errOut
	}
	// compiled is the crate's own output: its log names the crate when Cargo compiled it.
	compiled := func(t *testing.T, row map[string]any) string {
		t.Helper()
		return readText(t, fmt.Sprint(row["log"]))
	}

	j.step("the first build makes dist, and compiles the crate once", func(t *testing.T) {
		rows, _ := build(t, 0)
		if rows["b:1"]["status"] == "cached" || rows["build:1"]["status"] == "cached" {
			t.Fatalf("a first build used a stored pass: %v", rows)
		}
		if got := fmt.Sprint(rows["build:1"]["crates"]); !strings.Contains(got, "crates: 1 built") {
			t.Errorf("the first build's crate figure is %q, want one crate built", got)
		}
		if log := compiled(t, rows["build:1"]); !strings.Contains(log, "Compiling jrn_dist") || !strings.Contains(log, "read ../dist/a.txt: built") {
			t.Errorf("the crate did not compile and read dist/a.txt:\n%s", log)
		}
	})

	j.step("a build with nothing changed takes every step from the store and compiles nothing", func(t *testing.T) {
		rows, errOut := build(t, 0)
		for _, id := range []string{"b:1", "build:1"} {
			if rows[id]["status"] != "cached" {
				t.Errorf("%s was not taken from the store: %v", id, rows[id])
			}
		}
		if strings.Contains(errOut, "runs again") {
			t.Errorf("a stored pass was said to run again: %s", errOut)
		}
	})

	j.step("dist/a.txt changed by hand: the web step stays stored, the crate compiles again and names the file", func(t *testing.T) {
		r.write("dist/a.txt", "hand\n")
		rows, errOut := build(t, 0)
		if rows["b:1"]["status"] != "cached" {
			t.Errorf("the web step ran again, so dist is not the hand-made file any more: %v", rows["b:1"])
		}
		if rows["build:1"]["status"] != "pass" {
			t.Errorf("the crate's step is %v, want a pass after the compile", rows["build:1"]["status"])
		}
		if !strings.Contains(errOut, "dist/a.txt") || !strings.Contains(errOut, "runs again") {
			t.Errorf("the build does not say that dist/a.txt changed:\n%s", errOut)
		}
		if log := compiled(t, rows["build:1"]); !strings.Contains(log, "Compiling jrn_dist") || !strings.Contains(log, "read ../dist/a.txt: hand") {
			t.Errorf("the crate did not compile with the hand-made file:\n%s", log)
		}
	})

	j.step("a changed file nothing reads takes every step from the store", func(t *testing.T) {
		r.write("cache/junk.bin", "second\n")
		rows, _ := build(t, 0)
		for _, id := range []string{"b:1", "build:1"} {
			if rows[id]["status"] != "cached" {
				t.Errorf("%s ran although nothing it reads changed: %v", id, rows[id])
			}
		}
	})

	j.step("dist/a.txt deleted by hand: the crate's step fails, and the build says why", func(t *testing.T) {
		if err := os.Remove(filepath.Join(r.repo, "dist", "a.txt")); err != nil {
			t.Fatal(err)
		}
		rows, errOut := build(t, 1)
		if rows["build:1"]["status"] != "fail" {
			t.Errorf("the crate's step is %v after its file was deleted, want fail: %v", rows["build:1"]["status"], rows["build:1"])
		}
		if !strings.Contains(errOut, "dist/a.txt") {
			t.Errorf("the build does not name dist/a.txt:\n%s", errOut)
		}
		if log := compiled(t, rows["build:1"]); !strings.Contains(log, "read ../dist/a.txt") {
			t.Errorf("the crate's log does not say it could not read dist/a.txt:\n%s", log)
		}
	})
}
