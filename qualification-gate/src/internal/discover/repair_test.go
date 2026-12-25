package discover

import (
	"fmt"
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

// Benchmark guard (row 1 of the planning repair): planning 300 crates of 80 files each takes less than ten times what
// planning 30 crates takes. Today each crate scans every file of the repository, so the time grows faster than the crates.
func TestPlanningGrowsLessThanTheSquareOfTheCrates(t *testing.T) {
	small := planAll(30, 80).NsPerOp()
	large := planAll(300, 80).NsPerOp()
	if small <= 0 || large >= 10*small {
		t.Errorf("planning 300 crates took %d ns and 30 crates %d ns: more than ten times", large, small)
	}
}

// planAll is the benchmark of Discover on a made-up repository of crates, each with perCrate source files.
func planAll(crates, perCrate int) testing.BenchmarkResult {
	files, text := map[string]bool{}, map[string]string{}
	for i := range crates {
		dir := fmt.Sprintf("c%03d", i)
		files[dir+"/Cargo.toml"], text[dir+"/Cargo.toml"] = true, fmt.Sprintf("[package]\nname = \"c%03d\"\n", i)
		for j := range perCrate {
			name := fmt.Sprintf("%s/src/f%02d.rs", dir, j)
			files[name], text[name] = true, "fn f() {}\n"
		}
	}
	return testing.Benchmark(func(b *testing.B) {
		for range b.N {
			if _, _, _, err := Discover(files, func(rel string) string { return text[rel] }); err != nil {
				b.Fatal(err)
			}
		}
	})
}
