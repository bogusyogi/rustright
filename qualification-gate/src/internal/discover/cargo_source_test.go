package discover

import (
	"path"
	"sort"
	"strings"
	"testing"
)

func sourceFinder(n int) *finder {
	files := map[string]bool{}
	for i := 0; i < n; i++ {
		crate := "crate" + string(rune('a'+i))
		files[path.Join(crate, "Cargo.toml")] = true
		files[path.Join(crate, "src/lib.rs")] = true
		files[path.Join(crate, "src/shared.rs")] = true
	}
	all := make([]string, 0, len(files))
	for name := range files {
		all = append(all, name)
	}
	sort.Strings(all)
	return &finder{files: files, all: all, names: map[string][]string{}, read: func(name string) string {
		if strings.HasSuffix(name, "lib.rs") {
			return `include_str!("shared.rs");`
		}
		return ""
	}}
}

func TestNamedIndexesSourcesWithoutChangingResults(t *testing.T) {
	f := sourceFinder(4)
	for _, crate := range []string{"cratea", "crateb", "cratec", "crated"} {
		got := f.named(crate)
		want := []string{path.Join(crate, "src", "shared.rs")}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("named(%q) = %v, want %v", crate, got, want)
		}
	}
	// A nested Cargo manifest owns its tests. Neither its include paths
	// nor its test markers may leak into the parent.
	nested := "cratea/nested"
	f = sourceFinder(1)
	for _, file := range []string{"Cargo.toml", "tests/child.rs", "src/lib.rs", "src/shared.rs"} {
		name := path.Join(nested, file)
		f.files[name] = true
		f.all = append(f.all, name)
	}
	if f.hasTests("cratea", "") || !f.hasTests(nested, "") {
		t.Fatal("nested tests attributed to the wrong owner")
	}
	for _, name := range []string{"cratea", nested, "absent"} {
		if got, want := f.named(name), namedBaseline(f, name); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("nested owner %s got %v want %v", name, got, want)
		}
	}
}

func namedBaseline(f *finder, crate string) []string {
	out := []string{}
	for _, name := range f.all {
		if !strings.HasSuffix(name, ".rs") || crate != "." && !strings.HasPrefix(name, crate+"/") || f.owner(name) != crate {
			continue
		}
		src := f.read(name)
		for _, m := range included.FindAllStringSubmatch(src, -1) {
			out = append(out, f.inside(path.Join(path.Dir(name), m[1]))...)
		}
	}
	return out
}

func BenchmarkNamedIndexed(b *testing.B) {
	for i := 0; i < b.N; i++ {
		f := sourceFinder(26)
		for j := 0; j < 26; j++ {
			f.named("crate" + string(rune('a'+j)))
		}
	}
}

func BenchmarkNamedBaseline(b *testing.B) {
	for i := 0; i < b.N; i++ {
		f := sourceFinder(26)
		for j := 0; j < 26; j++ {
			namedBaseline(f, "crate"+string(rune('a'+j)))
		}
	}
}
