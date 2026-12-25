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

// P009: planning looks through every source file, 4.3 s on RightKit (26 December 2026), because a slow pattern read all of them. It may take
// at most thirty times what a plain look for one word in the same text takes; the pattern took several hundred times that.
func TestPlanningReadsSourcesQuickly(t *testing.T) {
	line := "    let value = compute(first, second).map(|x| x + 1); // a line like any other in a source file\n"
	source := strings.Repeat(line, 200)
	files, text, all := map[string]bool{}, map[string]string{}, []string{}
	for i := range 300 {
		dir := fmt.Sprintf("c%03d", i)
		files[dir+"/Cargo.toml"], text[dir+"/Cargo.toml"] = true, fmt.Sprintf("[package]\nname = \"c%03d\"\n", i)
		for j := range 20 {
			name := fmt.Sprintf("%s/src/f%02d.rs", dir, j)
			files[name], text[name] = true, source
			all = append(all, name)
		}
	}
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
		for _, name := range all {
			if strings.Contains(text[name], "include_") {
				t.Fatal("the made-up source has no such word")
			}
		}
	})
	planned := quickest(func() {
		if _, _, _, err := Discover(files, func(rel string) string { return text[rel] }); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("a plain look: %v, planning: %v", plain, planned)
	if planned > 30*plain {
		t.Errorf("planning took %v where a plain look through the same sources takes %v: more than thirty times", planned, plain)
	}
}
