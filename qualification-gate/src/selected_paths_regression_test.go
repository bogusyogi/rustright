package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// All cache inputs must match exactly the paths selected before indexing,
// including when a workspace uses a Windows spelling in a manifest.
func TestIndexedWorkspaceReads(t *testing.T) {
	entries := map[string][3]string{
		"pkg": {"tree", "tree", "040000"}, "pkg/src/lib.rs": {"blob", "lib", "100644"},
		"pkg/src/next/other.rs": {"blob", "other", "100755"}, "pkg/build.rs": {"blob", "script", "100644"},
		"pkg-tools/a": {"blob", "tools", "100644"}, "pkg/srcx": {"blob", "near", "120000"},
		".env": {"blob", "env", "100644"}, "src": {"blob", "root", "100644"},
	}
	for _, reads := range [][]string{nil, {"."}, {"/"}, {"pkg"}, {"pkg/src"}, {"pkg/srcx", "pkg/src"}, {"pkg-tools"}, {"pkg/src/lib.rs"}, {"./pkg/src/", "pkg/src/lib.rs", "pkg/src"}, {"src"}, {"pkg/s"}, {` .\pkg\src\ `}, {"pkg/../pkg"}, {"no-such-file"}} {
		want := [][2]string{}
		for name, e := range entries {
			if e[0] == "blob" && slices.ContainsFunc(reads, func(p string) bool {
				p = cleanOrDot(p)
				return p == "." || name == p || strings.HasPrefix(name, p+"/")
			}) {
				want = append(want, [2]string{name, e[2] + ":" + e[1]})
			}
		}
		slices.SortFunc(want, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
		if got, err := indexedFiles(entries, reads, true); err != nil || !slices.Equal(got, want) {
			t.Fatalf("reads=%q got %v, %v want %v", reads, got, err, want)
		}
	}
	entries["pkg/vendor/sub"] = [3]string{"commit", "foreign", "160000"}
	for _, collect := range []bool{true, false} {
		for _, path := range []string{"pkg", "pkg/vendor", "pkg/vendor/sub", "."} {
			if _, err := indexedFiles(entries, []string{path}, collect); err == nil || !strings.Contains(err.Error(), "submodule") {
				t.Fatalf("accepted gitlink under %s", path)
			}
		}
		if _, err := indexedFiles(entries, []string{"pkg/src"}, collect); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkspaceReadCost(t *testing.T) {
	entries := map[string][3]string{}
	var reads []string
	for i := range 128 {
		name := fmt.Sprintf("crates/long-package-name-with-a-common-prefix-%04d", i)
		reads = append(reads, name)
		for k := range 6 {
			entries[fmt.Sprintf("%s/src/%d.rs", name, k)] = [3]string{"blob", "sample", "100644"}
		}
	}
	measure := func() {
		if got, err := indexedFiles(entries, reads, true); err != nil || len(got) != len(entries) {
			t.Fatal("missing selected inputs")
		}
	}
	start := time.Now()
	allocations := testing.AllocsPerRun(2, measure)
	t.Logf("workspace paths=%d reads=%d elapsed_us=%d allocations=%.0f", len(entries), len(reads), time.Since(start).Microseconds(), allocations)
	if allocations > 3*float64(len(entries)) {
		t.Fatalf("workspace selection allocated %.0f times for %d files", allocations, len(entries))
	}
}
