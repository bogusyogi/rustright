package discover

import (
	"fmt"
	"strings"
	"testing"
)

// Shared declarations need one traversal even in workspaces with many members.
// These patches name unselected, absent paths. They cannot add a build input.
func TestSharedCargoPathsStayBounded(t *testing.T) {
	files := map[string]string{
		"Cargo.lock":          "# lock\n",
		"rust-toolchain.toml": "[toolchain]\nchannel = \"1.100.1\"\n",
		"shared/Cargo.toml":   named("shared") + "[dependencies]\nleaf = { path = \"../leaf\" }\n",
		"leaf/Cargo.toml":     named("leaf"),
		"unused/Cargo.toml":   named("unused"),
		"leaf/src/lib.rs":     "pub fn leaf() {}",
		"shared/src/lib.rs":   "pub fn shared() {}",
		"unused/src/lib.rs":   "pub fn unused() {}",
	}
	for i := range 24 {
		prefix := fmt.Sprintf("members/m%d/", i)
		files[prefix+"Cargo.toml"] = named(fmt.Sprintf("m%d", i))
		files[prefix+"src/lib.rs"] = "pub fn run() {}"
	}
	root := "[workspace]\nmembers = [\"members/*\", \"shared\", \"leaf\", \"unused\"]\n[workspace.dependencies]\nshared={path='shared'}\n# shadow={path='unused'}\n"
	measure := func(body string) float64 {
		files["Cargo.toml"] = body
		set, read := repo(files)
		return testing.AllocsPerRun(2, func() {
			if _, _, ok, err := Discover(set, read); err != nil || !ok {
				t.Fatalf("discovery: %v", err)
			}
		})
	}
	base := measure(root)
	var paths strings.Builder
	for i := range 180 {
		fmt.Fprintf(&paths, "p%d={path='unselected/m%d'}\n", i, i)
	}
	expanded := measure(root + paths.String())
	t.Logf("shared paths=180 members=24 base=%.0f expanded=%.0f", base, expanded)
	doc, _, _ := run(t, files)
	for i := range 24 {
		reads := strs(workspace(t, doc, fmt.Sprintf("m%d", i))["reads"])
		wantIn(t, "transitive inputs", reads, "shared", "leaf", "Cargo.toml")
		wantOut(t, "unselected inputs", reads, "unused", "unselected", "unselected/m0")
	}
	files["Cargo.toml"] = strings.Replace(root, "path='shared'", "path='unused'", 1)
	doc, _, _ = run(t, files)
	reads := strs(workspace(t, doc, "m0")["reads"])
	wantIn(t, "edited inputs", reads, "unused")
	wantOut(t, "obsolete inputs", reads, "shared", "leaf")
	if expanded-base > 6000 {
		t.Errorf("shared manifest added %.0f allocations for 180 paths", expanded-base)
	}
}
