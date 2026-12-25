package e2e_test

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// L242: the suite that guarded these failures was deleted, and nothing failed. testdata/failures.csv is the list of the SSOT
// (orthic RUSTRIGHT-GATE-ARCHITECTURE-SSOT.md §2): every row names its test, or the step of a journey as `TestJourney… > step`, and each is in this module.
func TestEveryFailureOnTheListHasItsTest(t *testing.T) {
	file, err := os.Open(filepath.Join("testdata", "failures.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows) < 361 { // 292 of the old list and 68 of 22 December 2026, under a header: a row is added, never taken out
		t.Fatalf("the list of failures: %d rows, %v", len(rows), err)
	}
	have, source := map[string]bool{}, regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)|^\tj\.step\("([^"]+)"`)
	for _, dir := range []string{".", "..", filepath.Join("..", "internal", "discover")} {
		files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
		for _, name := range files {
			journey := ""
			for _, m := range source.FindAllStringSubmatch(readText(t, name), -1) {
				if m[1] != "" {
					journey = m[1]
				}
				have[either(m[2] == "", journey, journey+" > "+m[2])] = true
			}
		}
	}
	seen := map[string]bool{}
	for _, row := range rows[1:] {
		id, owner, tests := row[0], row[1], strings.Split(row[len(row)-1], "; ")
		if id == "" || seen[id] {
			t.Errorf("failure %q is listed twice or has no id", id)
		}
		seen[id] = true
		for _, name := range tests {
			if strings.TrimSpace(name) == "" || owner == "gate" && !have[name] {
				t.Errorf("failure %s (%s) has no test: %q is not in Gate's tests", id, row[2], name)
			}
		}
	}
}

// Two programs of a crate fail and a third passes with many tests: the screen names both, and shows why.
func TestJourneyFailedTestProgramsAreNamed(t *testing.T) {
	j := newJourney(t)
	standardApp(j.envBox, "Cargo.toml", "Cargo.lock", "src", "tests")
	j.write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"std_app\"\nversion = \"0.1.0\"\n")
	loud := ""
	for i := range 40 {
		loud += fmt.Sprintf("#[test]\nfn fine_%d() {}\n", i)
	}
	j.write("tests/a_first.rs", "#[test]\nfn sells() {\n    panic!(\"the shop is shut\");\n}\n")
	j.write("tests/b_second.rs", "#[test]\nfn quits() {\n    std::process::exit(7);\n}\n")
	j.write("tests/c_loud.rs", loud)
	j.commit("two failures and a loud pass")
	said := j.say(1, "build", "--workspace", "app")
	for _, want := range []string{"gate: FAILED ", "a_first", "the shop is shut", "b_second", either(runtime.GOOS == "windows", "exit status 0x00000007", "exit status 7")} {
		if !strings.Contains(said, want) {
			t.Errorf("a failed test step does not say %q:\n%s", want, said)
		}
	}
	if strings.Count(said, "gate: FAILED ") != 2 {
		t.Errorf("not the two that failed:\n%s", said)
	}
}
