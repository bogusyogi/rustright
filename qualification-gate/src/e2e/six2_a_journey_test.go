package e2e_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestJourneyChangedAfterTheLink (26 December 2026): the step's own command builds the crate and then rewrites dist/a.txt, which the crate's
// build script read and names with rerun-if-changed. The file was rewritten after the program was linked, so it was changed under the step's
// hands: the step is changed, its pass is not kept, and the next build compiles the crate again. Not run yet.
func TestJourneyChangedAfterTheLink(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	r := j.project("after")

	r.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"app\"]\n"+release)
	r.write("app/Cargo.toml", crate("jrn_after"))
	r.write("app/build.rs", "fn main() {\n"+
		"    println!(\"cargo:rerun-if-changed=../dist/a.txt\");\n"+
		"    let text = std::fs::read_to_string(\"../dist/a.txt\").expect(\"read ../dist/a.txt\");\n"+
		"    println!(\"cargo:rustc-env=JRN_TEXT={}\", text.trim());\n}\n")
	r.write("app/src/lib.rs", "pub fn text() -> &'static str {\n    env!(\"JRN_TEXT\")\n}\n")
	r.write(".gitignore", "target/\ndist/\n")
	r.write("dist/a.txt", "built\n") // ignored, and made by no step before the first build
	cargoIn(r, r.repo, "generate-lockfile", "--offline")
	r.plan(planOf([]map[string]any{check("ok", stepCmd("pass"))}, map[string]any{"id": "app", "dir": ".", "kind": "cargo",
		"build": []string{"cargo build --release --locked --offline --workspace && " + stepCmd("edit", "dist/a.txt", "after")}}))

	// build runs the workspace's build as JSON and returns its steps by name, with the gate's stderr. The exit code is not asserted: a
	// changed step is the case under test.
	build := func(t *testing.T) (map[string]map[string]any, string) {
		t.Helper()
		_, out, errOut := r.gateIn(r.repo, "build", "--workspace", "app", "--json")
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("build is not JSON: %v\n%s%s", err, out, errOut)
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

	j.step("a file the step rewrote after the link: the step is changed, its pass is not kept, and the build names the file", func(t *testing.T) {
		rows, errOut := build(t)
		if rows["build:1"]["status"] != "changed" {
			t.Errorf("the step is %v, want changed under its hands: %v", rows["build:1"]["status"], rows["build:1"])
		}
		if !strings.Contains(errOut, "dist/a.txt") {
			t.Errorf("the build does not name dist/a.txt:\n%s", errOut)
		}
	})

	j.step("the next build compiles the crate again, because the file is newer than the program", func(t *testing.T) {
		rows, _ := build(t)
		if rows["build:1"]["status"] == "cached" {
			t.Fatalf("the step was taken from the store after a changed pass: %v", rows["build:1"])
		}
		if log := readText(t, fmt.Sprint(rows["build:1"]["log"])); !strings.Contains(log, "Compiling jrn_after") {
			t.Errorf("the crate was not compiled again:\n%s", log)
		}
	})
}
