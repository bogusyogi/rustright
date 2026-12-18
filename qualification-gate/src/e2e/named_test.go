package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Adrian, 18 December 2026: "it should not even be allowed unless each and everything is individually listed so it only
// builds what is listed if nothing is listed it builds nothing ... If all have to be built, each and every one has to be
// listed." gate build and gate ci build only the workspaces named with --workspace; naming none is refused with the list.
func namedBox(t *testing.T) (*envBox, string) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	ws := func(id string) map[string]any {
		return map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
			"build": []string{stepCmd("check", b.ledger, id+"-built")}}
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{ws("alpha"), ws("beta")}})
	return b, b.commit("two workspaces")
}

func TestNamedBuildWithNoWorkspaceBuildsNothingAndListsThem(t *testing.T) {
	b, sha := namedBox(t)
	for _, verb := range []string{"build", "ci"} {
		code, out, errOut := b.gate(verb, "--json")
		if code != 2 || !strings.Contains(out, `"refused"`) || !strings.Contains(out, "--workspace ID") ||
			!strings.Contains(out, "alpha, beta") {
			t.Fatalf("gate %s with no --workspace: %d %s %s", verb, code, out, errOut)
		}
	}
	if built := b.ledgerEvents("check"); len(built) != 0 {
		t.Fatalf("a workspace was built though none was named: %v", built)
	}
	if _, err := os.Stat(filepath.Join(stageDir(t, b, sha), "build.json")); err == nil {
		t.Fatal("build.json was written though no workspace was named")
	}
}

func TestNamedBuildBuildsOnlyWhatIsNamedAndAllOnlyWhenAllAreNamed(t *testing.T) {
	b, _ := namedBox(t)
	if code, doc := gateJSON(t, b, "build", "--workspace", "beta", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("gate build --workspace beta: %d %v", code, doc)
	}
	built := func() (names []string) {
		for _, e := range b.ledgerEvents("check") {
			names = append(names, e["name"].(string))
		}
		return names
	}
	if got := strings.Join(built(), ","); got != "beta-built" {
		t.Fatalf("naming beta built %q", got)
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "alpha", "--workspace", "beta", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("gate build naming both: %d %v", code, doc)
	}
	if got := strings.Join(built(), ","); !strings.Contains(got, "alpha-built") {
		t.Fatalf("naming both did not build alpha: %q", got)
	}
}
