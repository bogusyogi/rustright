package discover

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Guard (row 1 and 2 of the planning repair): on a made-up repository, what a crate names and whether it has tests are
// what they are today. The expected values were taken from reading the code: a crate at "." and crates in folders, a nested
// package, include_str!, include!, #[path], and a build.rs with rerun-if-changed and OUT_DIR.
func TestCrateNamesAndTestsOfAMadeUpRepository(t *testing.T) {
	text := map[string]string{
		"Cargo.toml":           "[package]\nname = \"root\"\n",
		"src/root.rs":          `include_str!("../data/root.txt")`,
		"data/root.txt":        "",
		"app/Cargo.toml":       "[package]\nname = \"app\"\n",
		"app/src/lib.rs":       "include_str!(\"../data/a.txt\")\ninclude!(\"gen.rs\")\n#[path = \"other.rs\"]\nmod m;\n",
		"app/src/main.rs":      "",
		"app/build.rs":         "println!(\"cargo:rerun-if-changed=assets/x.txt\");\nprintln!(\"cargo:rerun-if-changed=$OUT_DIR/gen.rs\");\n",
		"app/assets/x.txt":     "",
		"app/data/a.txt":       "",
		"app/tests/t.rs":       "fn t() {}\n",
		"app/inner/Cargo.toml": "[package]\nname = \"inner\"\n",
		"app/inner/src/i.rs":   `include_str!("../../assets/x.txt")`,
	}
	files := map[string]bool{}
	for name := range text {
		files[name] = true
	}
	f := &finder{files: files, read: func(rel string) string { return text[rel] }, dirs: map[string]bool{}, used: map[string]bool{},
		all: sortedKeys(files), names: map[string][]string{}}
	for _, c := range []struct{ file, owner string }{
		{"src/root.rs", "."}, {"app/src/lib.rs", "app"}, {"app/inner/src/i.rs", "app/inner"}, {"data/root.txt", "."},
	} {
		if got := f.owner(c.file); got != c.owner {
			t.Errorf("owner(%s) = %q, want %q", c.file, got, c.owner)
		}
	}
	want := map[string][]string{
		".":         {"data/root.txt"},
		"app":       {"app/assets/x.txt", "app/data/a.txt"},
		"app/inner": {"app/assets/x.txt"},
	}
	for crate, names := range want {
		if got := f.named(crate); fmt.Sprint(got) != fmt.Sprint(names) {
			t.Errorf("named(%s) = %v, want %v", crate, got, names)
		}
	}
	if !f.hasTests("app", "") {
		t.Error("hasTests(app): the crate has tests/t.rs, which is a test")
	}
	if f.hasTests("app/inner", "") || f.hasTests(".", "") {
		t.Error("hasTests: a crate with no test file and no [[test]] has tests")
	}
}

// P009: planning RightKit took 4.3 s, and a profile of it (26 December 2026) showed 69 % of that in one pattern looking for include_str! in every
// source file. Planning may take at most thirty times what a plain look for the word in the same text takes.
func TestPlanningLooksThroughSourcesQuickly(t *testing.T) {
	source := strings.Repeat("    let value = compute(first, second).map(|x| x + 1); // a line like any other in a source file\n", 200)
	files, text, sources := map[string]bool{}, map[string]string{}, []string{}
	add := func(name, body string) { files[name], text[name] = true, body }
	for i := range 60 {
		add(fmt.Sprintf("crates/c%03d/Cargo.toml", i), fmt.Sprintf("[package]\nname = \"c%03d\"\nversion = \"0.1.0\"\n", i))
		for _, name := range []string{"lib", "a", "b", "c", "d", "e", "f", "g", "h", "j"} {
			file := fmt.Sprintf("crates/c%03d/src/%s.rs", i, name)
			add(file, source)
			sources = append(sources, file)
		}
	}
	add("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n")
	add("Cargo.lock", "version = 4\n")
	quickest := func(run func()) time.Duration {
		best := time.Hour
		for range 3 {
			began := time.Now()
			run()
			best = min(best, time.Since(began))
		}
		return best
	}
	plain := quickest(func() {
		for _, name := range sources {
			if strings.Contains(text[name], "include_") {
				t.Fatal("the made-up source has no such word")
			}
		}
	})
	planned := quickest(func() {
		if _, _, found, err := Discover(files, func(rel string) string { return text[rel] }); err != nil || !found {
			t.Fatalf("the repository was not planned: %v %v", found, err)
		}
	})
	t.Logf("a plain look: %v, planning: %v", plain, planned)
	if planned > 30*plain {
		t.Errorf("planning took %v where a plain look through the same sources takes %v: more than thirty times", planned, plain)
	}
}

// TestP226 proves a package.json that does not parse is named and refused, not skipped, so its lint and typecheck cannot go
// silently absent; a package.json that parses is accepted.
func TestP226(t *testing.T) {
	files := map[string]bool{"package.json": true, "pnpm-lock.yaml": true}
	read := func(text string) func(string) string {
		return func(rel string) string {
			if rel == "package.json" {
				return text
			}
			return ""
		}
	}
	if _, _, _, err := Discover(files, read(`{"scripts":{"lint":"eslint ."}}`)); err != nil {
		t.Fatalf("a package.json that parses: Discover refused it: %v", err)
	}
	if _, _, _, err := Discover(files, read("\ufeff{\"scripts\":{}}")); err != nil {
		t.Fatalf("a package.json that begins with a byte order mark: Discover refused it: %v", err)
	}
	if _, _, _, err := Discover(files, read(`{"scripts":{"lint":"eslint .",}}`)); err == nil || !strings.Contains(err.Error(), "package.json") {
		t.Fatalf("a package.json with a trailing comma: Discover gave %v, wanted a refusal naming package.json", err)
	}
}
