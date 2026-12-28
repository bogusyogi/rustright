package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueKeepsPackageScopePlatformSpecific(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "e2e")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"journey_scope_linux_test.go": `package e2e_test
import "testing"

func TestJourneyLinuxScopeWitness(t *testing.T) {
	j := newJourney(t)
	j.step("real", func(t *testing.T) {})
	if false {
		j.step("only imported from windows scope", func(t *testing.T) {})
	}
}
`,
		"scope_windows_test.go": `package e2e_test
import "testing"

var false = true

func TestJourneyWindowsScopeWitness(t *testing.T) {
	j := newJourney(t)
	if false {
		j.step("actually shadowed on windows", func(t *testing.T) {})
	}
}
`,
	}
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	have := gateTestNames(t)
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", ""},
	}
	required := []string{"L242:gate"}
	for _, ref := range []string{"TestJourneyLinuxScopeWitness > real", "TestJourneyWindowsScopeWitness > actually shadowed on windows"} {
		rows[1][5] = ref
		if problems := failureListProblems(rows, required, have); len(problems) != 0 {
			t.Fatalf("real %q witness rejected: %v", ref, problems)
		}
	}
	rows[1][5] = "TestJourneyLinuxScopeWitness > only imported from windows scope"
	if got := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(got, "no test reference") {
		t.Errorf("a Windows-only binding made unreachable Linux evidence count: %q", got)
	}
}
