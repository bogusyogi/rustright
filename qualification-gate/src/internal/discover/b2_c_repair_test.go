package discover

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestP020 proves a plain library with tests gets no plain cargo build beside its test build, and a crate that links more than that keeps one.
func TestP020(t *testing.T) {
	const build = "cargo build -p one --locked --release"
	const lib = "#[test]\nfn t() {}\n"
	for _, row := range []struct {
		when, manifest, source string
		extra                  map[string]string
		keeps                  bool // the plain build stays in the build step
	}{
		{"a library with unit tests only", "", lib, nil, false},
		{"a library with a program beside it", "", lib, map[string]string{"src/main.rs": "fn main() {}\n"}, true},
		{"a library with a program in src/bin", "", lib, map[string]string{"src/bin/tool.rs": "fn main() {}\n"}, true},
		{"a library with a [[bin]] target", "[[bin]]\nname = \"tool\"\npath = \"tool.rs\"\n", lib, map[string]string{"tool.rs": "fn main() {}\n"}, true},
		{"a library with an example", "", lib, map[string]string{"examples/e.rs": "fn main() {}\n"}, true},
		{"a cdylib", "[lib]\ncrate-type = [\"cdylib\"]\n", lib, nil, true},
		{"a library with no tests", "", "pub fn f() {}\n", nil, true},
	} {
		files := kv("Cargo.toml", named("one")+row.manifest, "Cargo.lock", "\n", "src/lib.rs", row.source)
		maps.Copy(files, row.extra)
		doc, _, _ := run(t, files)
		ws := workspace(t, doc, "root")
		if kept := slices.Contains(strs(ws["build"]), build); kept != row.keeps {
			t.Errorf("%s: the plain build is kept %v, want %v: build = %v", row.when, kept, row.keeps, strs(ws["build"]))
		}
		if row.keeps == false {
			if b := strs(ws["b"]); len(b) != 2 || !strings.Contains(b[1], "--no-run") {
				t.Errorf("%s: the test build, which compiles the library, is not planned: b = %v", row.when, b)
			}
		}
	}
}
