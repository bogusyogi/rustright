//go:build !windows

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ssot2NativeBCI runs one request to its end in the gate's own process, naming the repository by the path given, and
// returns the exit code and the one JSON answer.
func ssot2NativeBCI(t *testing.T, b *envBox, repo, to string) (int, map[string]any) {
	t.Helper()
	code, out, errOut := b.gate("ci", repo, "--to", to, "--json")
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("gate ci %s --to %s: bad JSON (code %d): %v\n%s\n%s", repo, to, code, err, out, errOut)
	}
	return code, m
}

// ssot2NativeBRan is how many of a request's Class A checks ran, as against being taken from the gate's record.
func ssot2NativeBRan(t *testing.T, reply map[string]any) (ran float64) {
	t.Helper()
	counts, _ := reply["class_a"].(map[string]any)["counts"].(map[string]any)
	ran, ok := counts["ran"].(float64)
	if !ok {
		t.Fatalf("the answer has no count of the checks that ran: %v", reply["class_a"])
	}
	return ran
}

// L194 (the other callers): realPath was written for the stand-in's output folders, and the same repair is wanted
// wherever the gate compares two spellings of one place. The repository is named by the real path and by a link to
// it, and the gate's home by the real path and by a link to it (macOS's /var is one): the repository's record is one
// (the second request runs no check and starts no job), and the broker's record of where each local package is built
// is one too (a new commit through the links is built, not refused as a package built from two places). A second
// checkout of the same crates elsewhere is another place, and that one is refused with the broker's sentence, so
// neither equality above is a comparison that never compares.
func TestL194TheRepositoryAndTheHomeBelowALinkAreTheSameForEveryCaller(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	alias := b.tmp + "-link"
	if err := os.Symlink(b.tmp, alias); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(alias) })
	realHome, aliasHome := b.env["GATE_HOME"], filepath.Join(alias, "home")
	makeCargoWorkspace(b)

	// Cold, by the real paths: the build passes and its Class A checks ran.
	code, cold := ssot2NativeBCI(t, b, b.repo, "build")
	if code != 0 || cold["final"] != "pass" || ssot2NativeBRan(t, cold) == 0 {
		t.Fatalf("the cold build by the real path: %d %v %v", code, cold["final"], cold["class_a"])
	}
	// Warm, by the real paths: nothing runs and nothing starts. This is the answer the links must also get.
	if code, warm := ssot2NativeBCI(t, b, b.repo, "build"); code != 0 || ssot2NativeBRan(t, warm) != 0 || len(warm["jobs"].([]any)) != 0 {
		t.Fatalf("the warm repeat by the real path: %d %v", code, warm)
	}
	// By the links: the same repository in the same home, so the same record answers.
	b.env["GATE_HOME"] = aliasHome
	code, linked := ssot2NativeBCI(t, b, filepath.Join(alias, "repo"), "build")
	if code != 0 || linked["final"] != "pass" || ssot2NativeBRan(t, linked) != 0 || len(linked["jobs"].([]any)) != 0 {
		t.Fatalf("the same commit asked for through links was taken for another repository: %d %v ran=%v jobs=%v\n%v", code, linked["final"], ssot2NativeBRan(t, linked), linked["jobs"], linked["class_a"])
	}
	// A new commit through the links is built: the packages it builds are the ones recorded under the real spelling.
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 7);\n}\n")
	b.commit("a leaf edit")
	code, next := ssot2NativeBCI(t, b, filepath.Join(alias, "repo"), "build")
	if code != 0 || next["final"] != "pass" || len(next["results"].([]any)) != 1 {
		t.Fatalf("a new commit built through links was refused or not built: %d %v\n%v", code, next["final"], next["results"])
	}
	// Control: another checkout of the same crates is another place. Cargo would give both the same units, and the broker says so.
	b.env["GATE_HOME"] = realHome
	other := filepath.Join(b.tmp, "other-checkout")
	ssot2NativeBGit(t, b.tmp, "clone", "-q", b.repo, other)
	code, second := ssot2NativeBCI(t, b, other, "build")
	results, _ := second["results"].([]any)
	if code != 1 || second["final"] != "fail" || len(results) != 1 {
		t.Fatalf("a second checkout of the same crates: %d %v %v", code, second["final"], second["results"])
	}
	steps, _ := results[0].(map[string]any)["steps"].([]any)
	first, _ := steps[0].(map[string]any)
	tail, _ := first["tail"].(string)
	if first["name"] != "identity" || first["reason"] != "local-identity" || !strings.Contains(tail, "app@0.1.0 at app is built from") ||
		!strings.Contains(tail, "Cargo would give both the same units in the shared build folder") {
		t.Fatalf("the second checkout was not refused for its package identity: %v", first)
	}
}
