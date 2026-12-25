package discover

import (
	"fmt"
	"strings"
	"testing"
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

// P009: each crate follows all crates it needs, and read their manifests again for itself: with 300 crates in a chain the first manifest was read
// hundreds of times, and planning RightKit took 4.3 s (26 December 2026). However many crates stand above it, a manifest is read a few times.
func TestPlanningReadsAManifestAFewTimes(t *testing.T) {
	files, text, reads := map[string]bool{}, map[string]string{}, map[string]int{}
	add := func(name, body string) { files[name], text[name] = true, body }
	for i := range 300 {
		dir := fmt.Sprintf("crates/c%03d", i)
		manifest := fmt.Sprintf("[package]\nname = \"c%03d\"\nversion = \"0.1.0\"\n\n[dependencies]\n", i)
		if i > 0 {
			manifest += fmt.Sprintf("c%03d = { path = \"../c%03d\" }\n", i-1, i-1)
		}
		add(dir+"/Cargo.toml", manifest)
		add(dir+"/src/lib.rs", "pub fn f() {}\n")
	}
	add("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n")
	add("Cargo.lock", "version = 4\n")
	if _, _, found, err := Discover(files, func(rel string) string { reads[rel]++; return text[rel] }); err != nil || !found {
		t.Fatalf("the repository was not planned: %v %v", found, err)
	}
	most, name := 0, ""
	for rel, n := range reads {
		if strings.HasSuffix(rel, "/Cargo.toml") && n > most {
			most, name = n, rel
		}
	}
	if most > 20 {
		t.Errorf("%s was read %d times in one plan", name, most)
	}
}
