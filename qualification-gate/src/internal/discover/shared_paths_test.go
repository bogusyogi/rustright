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
		"shared/Cargo.toml": "[package]\nname='shared'\n[dependencies]\nleaf={path='../leaf'}\n",
		"leaf/Cargo.toml":   "[package]\nname='leaf'\n[dependencies]\nshared={path='../shared'}\n",
		"unused/Cargo.toml": "[package]\nname='unused'\n",
		"leaf/src/lib.rs":   "pub fn leaf() {}",
		"shared/src/lib.rs": "pub fn shared() {}",
	}
	for i := range 24 {
		prefix := fmt.Sprintf("members/m%d/", i)
		files[prefix+"Cargo.toml"] = fmt.Sprintf("[package]\nname='m%d'\n", i)
		files[prefix+"src/lib.rs"] = "pub fn run() {}"
	}
	root := "[workspace]\nmembers=['members/*']\n[workspace.dependencies]\nshared={path='shared'}\n# shadow={path='unused'}\n"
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
	t.Logf("shared paths=180 members=24 base=%.0f expanded=%.0f", base, expanded)
	if expanded-base > 6000 {
		t.Errorf("shared manifest added %.0f allocations for 180 paths", expanded-base)
	}
}
