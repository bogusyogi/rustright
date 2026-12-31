package discover

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The old cross-product of every retained sibling with every other read
// allocated a fresh path prefix even when neither path could cover the other.
func TestCollapseReadsBoundedByInputs(t *testing.T) {
	const n = 160
	var input, want []string
	for i := range n {
		root := fmt.Sprintf("crates/long-unique-prefix-for-workspace-%04d", i)
		input = append(input, root+"/src/lib.rs", root, root+"/tests", root, root+"-other/a.rs")
		want = append(want, root, root+"-other/a.rs")
	}
	input = append(input, "", ".", "私/中", "私", "私有/a", "私/中/子")
	want = append(want, "私", "私有/a")
	slices.Sort(want)
	work := slices.Clone(input)
	var got []string
	a := testing.AllocsPerRun(3, func() {
		copy(work, input)
		got = collapse(work)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("lost a sibling or retained a child: %d reads, want %d", len(got), len(want))
	}
	t.Logf("collapse reads=%d kept=%d allocations=%.0f", len(input), len(got), a)
	if a > float64(len(input)) {
		t.Errorf("ancestor comparison allocated %.0f times for %d paths", a, len(input))
	}
}

func TestDiscoveryPrefiltersPreserveImplicitInputs(t *testing.T) {
	f := sourceFinder(1)
	source := "cratea/src/lib.rs"
	for _, body := range []string{"#[cfg_attr(feature = \"foo\", test)]", "quickcheck! { }", "include!(\"bench.rs\");", "#[path=\"missing.rs\"] mod other;", "#[tokio::test]"} {
		f.read = func(string) string { return body }
		if !f.testIn("cratea", source) {
			t.Fatalf("lost inferred test from %q", body)
		}
	}
	for _, kind := range []string{"include_bytes!", "include_str!"} {
		f.names = map[string][]string{}
		f.read = func(file string) string {
			if file == source {
				return kind + " (\n   \"shared.rs\")"
			}
			return ""
		}
		if !strings.Contains(strings.Join(f.named("cratea"), ","), "cratea/src/shared.rs") {
			t.Errorf("%s lost workspace input", kind)
		}
	}
}
