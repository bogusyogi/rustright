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
// A row naming a file or a test of another repository says so with `rightkit:`, `workspace:` or `legion:` before it. A row with no test says why after `none: `.
func TestEveryFailureOnTheListHasItsTest(t *testing.T) {
	file, err := os.Open(filepath.Join("testdata", "failures.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows)-1 != failureRows { // a row is added, never taken out
		t.Fatalf("the list of failures: %d rows, want exactly %d, %v", len(rows)-1, failureRows, err)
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
	seen, noTest := map[string]bool{}, 0
	for _, row := range rows[1:] {
		id := row[0]
		if id == "" || seen[id] {
			t.Errorf("failure %q is listed twice or has no id", id)
		}
		seen[id] = true
		for _, name := range splitTests(row[len(row)-1]) {
			switch {
			case strings.HasPrefix(name, "none: "):
				noTest++
				if strings.TrimSpace(strings.TrimPrefix(name, "none: ")) == "" {
					t.Errorf("failure %s (%s) names no test and does not say why", id, row[2])
				}
			case strings.HasPrefix(name, "legion:") && row[1] == "legion":
				// a test of Legion's repository, which this repository does not read: only a row Legion owns may name one (26 December 2026)
			case goTestName.MatchString(name):
				if !have[name] {
					t.Errorf("failure %s (%s) has no test: %q is not in Gate's tests", id, row[2], name)
				}
			case strings.Contains(name, " > "):
				checkNamedFile(t, id, row[2], row[1], name)
			default:
				t.Errorf("failure %s (%s) names no test: %q", id, row[2], name)
			}
		}
	}
	if noTest > noTestRows {
		t.Errorf("%d rows name no test, more than the %d that may; a row with no test must give its reason after `none: `", noTest, noTestRows)
	}
}

// failureRows is the number of rows on the list: a row is added, never taken out.
const failureRows = 586

// noTestRows is how many rows may name no test. It may only fall.
const noTestRows = 1

// goTestName is a Go test, alone or with the step of a journey after it.
var goTestName = regexp.MustCompile(`^Test\w+( > .+)?$`)

// testStart is where a new name in the tests column starts; any other text after "; " belongs to the name before it.
var testStart = regexp.MustCompile(`^(Test\w|none: |rightkit:|workspace:|legion:|[\w.-]+/)`)

func splitTests(column string) []string {
	var names []string
	for _, piece := range strings.Split(column, "; ") {
		if len(names) == 0 || testStart.MatchString(piece) {
			names = append(names, piece)
		} else {
			names[len(names)-1] += "; " + piece
		}
	}
	return names
}

// checkNamedFile accepts a file of another repository only when the row says which one, and a file of this repository only when it exists.
func checkNamedFile(t *testing.T, id, what, owner, name string) {
	path := strings.TrimSpace(name[:strings.Index(name, " > ")])
	for _, repo := range []string{"rightkit:", "workspace:", "legion:"} {
		if strings.HasPrefix(path, repo) && (repo != "legion:" || owner == "legion") { // a Legion marker is for Legion's rows only
			return
		}
	}
	if _, err := os.Stat(filepath.Join("..", "..", "..", path)); err != nil {
		t.Errorf("failure %s (%s) names %q, which is not in this repository and has no repository marker (rightkit:, workspace: or legion:)", id, what, path)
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
