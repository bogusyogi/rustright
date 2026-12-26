package e2e_test

import (
	"strings"
	"testing"
)

// TestJourneyWebStepFeedsCargo (26 December 2026): a step makes dist/a.txt, which is ignored by git, and the crate's build script names it with
// rerun-if-changed and embeds it. A build with nothing changed compiles nothing. Changing the file a web step rebuilt compiles the crate
// again, though the crate's own sources did not change. The layout this relies on (one <name>.d beside the finished library in the profile
// folder) was read from the Mac's workspace folder by the lead on 26 December 2026; the Cargo version was not recorded with it. Not run yet.
func TestJourneyWebStepFeedsCargo(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	r := j.project("reads")

	r.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"app\"]\n"+release)
	r.write("app/Cargo.toml", crate("jrn_dist"))
	r.write("app/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=../dist/a.txt\");\n"+
		"    let text = std::fs::read_to_string(\"../dist/a.txt\").unwrap();\n"+
		"    println!(\"cargo:rustc-env=JRN_TEXT={}\", text.trim());\n}\n")
	r.write("app/src/lib.rs", "pub fn text() -> &'static str {\n    env!(\"JRN_TEXT\")\n}\n")
	r.write(".gitignore", "target/\ndist/\n")
	r.write("input.txt", "first\n")
	r.write("make-dist.sh", "mkdir -p dist && cp input.txt dist/a.txt\n")
	cargoIn(r, r.repo, "generate-lockfile", "--offline")
	r.plan(planOf([]map[string]any{check("ok", stepCmd("pass"))}, map[string]any{"id": "app", "dir": ".", "kind": "cargo",
		"b":     []string{"sh make-dist.sh"},
		"build": []string{"cargo build --release --locked --offline --workspace"}}))

	build := func(t *testing.T) string {
		t.Helper()
		b := r.startWith(j.asProfile("one"), nil, r.repo, "build", "--workspace", "app")
		if code := b.ends(); code != 0 {
			t.Fatalf("build exit %d\n%s%s", code, b.out(), b.err())
		}
		return b.out() + b.err()
	}

	j.step("the first build compiles the crate once", func(t *testing.T) {
		if out := build(t); !strings.Contains(out, "Compiling jrn_dist") {
			t.Errorf("the first build did not compile the crate:\n%s", out)
		}
	})

	j.step("a build with nothing changed compiles nothing", func(t *testing.T) {
		if out := build(t); strings.Contains(out, "Compiling jrn_dist") {
			t.Errorf("an unchanged build compiled the crate again:\n%s", out)
		}
	})

	j.step("a changed file the web step rebuilt compiles the crate again", func(t *testing.T) {
		r.write("input.txt", "second\n")
		if out := build(t); !strings.Contains(out, "Compiling jrn_dist") {
			t.Errorf("the crate did not compile after the file it embeds changed:\n%s", out)
		}
	})
}
