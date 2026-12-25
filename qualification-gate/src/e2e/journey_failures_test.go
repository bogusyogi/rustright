package e2e_test

import (
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// L242: deletion used to go unnoticed. Require the exact frozen catalogue IDs.
// Gate names are static references, not execution proof; release, rules and Legion
// references are external and unbound by this test.
func TestEveryFailureOnTheListHasItsTest(t *testing.T) {
	for _, problem := range failureListProblems(readFailureList(t), readRequiredFailureIDs(t), gateTestNames(t)) {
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

// Seal each append-only cohort independently: deleting an ID from both files cannot
// quietly shrink the denominator. See testdata/FAILURE-CATALOGUE.md.
var failureIDPins = []struct {
	count  int
	digest string
}{
	{440, "7f7e76f6b93e88be594387791971d520c051f18f28bd216ef6ea59a4b4456129"},
}

func checkFailureIDPins(ids []string) error {
	offset := 0
	seen := make(map[string]bool, len(ids))
	for _, pin := range failureIDPins {
		end := offset + pin.count
		if end > len(ids) {
			return fmt.Errorf("required failure roster missing IDs in cohort starting at row %d", offset+1)
		}
		cohort := ids[offset:end]
		digest := sha256.Sum256([]byte(strings.Join(cohort, "\n") + "\n"))
		if fmt.Sprintf("%x", digest) != pin.digest {
			return fmt.Errorf("required failure roster changed in cohort starting at row %d", offset+1)
		}
		for _, id := range cohort {
			if seen[id] {
				return fmt.Errorf("required failure roster has duplicate ID %s", id)
			}
			seen[id] = true
		}
		offset = end
	}
	if len(ids) != offset {
		return fmt.Errorf("required failure roster has %d unpinned IDs", len(ids)-offset)
	}
	return nil
}

func readRequiredFailureIDs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "required-failure-ids.txt"))
	if err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(string(data))
	if err := checkFailureIDPins(ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func failureListProblems(rows [][]string, required []string, have map[string]bool) []string {
	header := []string{"id", "owner", "failure", "reported", "what must hold", "tests"}
	if len(rows) == 0 || !slices.Equal(rows[0], header) {
		return []string{"failure catalogue header does not match its schema"}
	}
	var problems []string
	want, seen := map[string]bool{}, map[string]bool{}
	for _, id := range required {
		want[id] = true
	}
	for _, row := range rows[1:] {
		if len(row) != len(header) {
			problems = append(problems, fmt.Sprintf("failure catalogue row has %d columns, want %d", len(row), len(header)))
			continue
		}
		id, owner, tests := row[0], row[1], strings.Split(row[5], "; ")
		if id == "" || seen[id] {
			problems = append(problems, fmt.Sprintf("failure %q is listed twice or has no id", id))
		}
		seen[id] = true
		if !want[id] {
			problems = append(problems, fmt.Sprintf("unexpected failure %s", id))
		}
		switch owner {
		case "gate", "release", "rules", "legion":
		default:
			problems = append(problems, fmt.Sprintf("failure %s has unknown owner %q", id, owner))
		}
		for _, name := range tests {
			if strings.TrimSpace(name) == "" || owner == "gate" && !have[name] {
				problems = append(problems, fmt.Sprintf("failure %s (%s) has no test reference: %q", id, row[2], name))
			}
		}
	}
	for _, id := range required {
		if !seen[id] {
			problems = append(problems, fmt.Sprintf("missing required failure %s", id))
		}
	}
	return problems
}

func TestFailureRosterRefusesItsOwnDeletionOrSubstitution(t *testing.T) {
	ids := readRequiredFailureIDs(t)
	if err := checkFailureIDPins(ids[1:]); err == nil {
		t.Fatal("required roster accepted deletion")
	}
	replaced := append([]string(nil), ids...)
	replaced[0] = "L999999"
	if err := checkFailureIDPins(replaced); err == nil {
		t.Fatal("required roster accepted equal-size substitution")
	}
}

func TestFailureListRefusesMissingOrReplacedID(t *testing.T) {
	rows, required, have := readFailureList(t), readRequiredFailureIDs(t), gateTestNames(t)
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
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
			if problems := strings.Join(failureListProblems(mutated, required, have), "\n"); !strings.Contains(problems, "missing required failure L242") {
				t.Fatalf("required deletion was not rejected: %q", problems)
			}
		})
		t.Run("replace required ID without changing count or witness", func(t *testing.T) {
			mutated := append([][]string(nil), rows...)
			mutated[i+1] = append([]string(nil), row...)
			mutated[i+1][0] = fakeID
			problems := strings.Join(failureListProblems(mutated, required, have), "\n")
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
