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
	for _, problem := range failureListProblems(readFailureList(t), gateTestNames(t)) {
		t.Error(problem)
	}
}

func readFailureList(t *testing.T) [][]string {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "failures.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows

}

func gateTestNames(t *testing.T) map[string]bool {
	t.Helper()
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
	return have
}

func failureListProblems(rows [][]string, have map[string]bool) []string {
	if len(rows) < 361 { // Historical minimum; mutation tests prove why it is insufficient.
		return []string{fmt.Sprintf("the list of failures: %d rows", len(rows))}
	}
	var problems []string
	seen := map[string]bool{}
	for _, row := range rows[1:] {
		id, owner, tests := row[0], row[1], strings.Split(row[len(row)-1], "; ")
		if id == "" || seen[id] {
			problems = append(problems, fmt.Sprintf("failure %q is listed twice or has no id", id))
		}
		seen[id] = true
		for _, name := range tests {
			if strings.TrimSpace(name) == "" || owner == "gate" && !have[name] {
				problems = append(problems, fmt.Sprintf("failure %s (%s) has no test: %q is not in Gate's tests", id, row[2], name))
			}
		}
	}
	return problems
}

func TestFailureListRefusesMissingOrReplacedID(t *testing.T) {
	rows, have := readFailureList(t), gateTestNames(t)
	if problems := failureListProblems(rows, have); len(problems) != 0 {
		t.Fatalf("unchanged catalogue rejected: %v", problems)
	}

	const missingID, fakeID = "L242", "L999999"
	for _, row := range rows[1:] {
		if row[0] == fakeID {
			t.Fatalf("mutation ID %s already exists", fakeID)
		}
	}
	for i, row := range rows[1:] {
		if row[0] != missingID {
			continue
		}
		t.Run("remove required ID above legacy minimum", func(t *testing.T) {
			mutated := append(append([][]string(nil), rows[:i+1]...), rows[i+2:]...)
			if problems := strings.Join(failureListProblems(mutated, have), "\n"); !strings.Contains(problems, "missing required failure L242") {
				t.Fatalf("required deletion was not rejected: %q", problems)
			}
		})
		t.Run("replace required ID without changing count or witness", func(t *testing.T) {
			mutated := append([][]string(nil), rows...)
			mutated[i+1] = append([]string(nil), row...)
			mutated[i+1][0] = fakeID
			problems := strings.Join(failureListProblems(mutated, have), "\n")
			if !strings.Contains(problems, "missing required failure L242") || !strings.Contains(problems, "unexpected failure L999999") {
				t.Fatalf("same-size substitution was not rejected: %q", problems)
			}
		})
		return
	}
	t.Fatalf("mutation seed %s is absent from catalogue", missingID)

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
