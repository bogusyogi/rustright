package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Rev 5 A13 / B08: Go-native mutation applicability & kill verification,
// independent of repository folder name and with zero shell/sed/Python dependency.
func TestMutationApplicabilityAndKillWitness(t *testing.T) {
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		file    string
		target  string
		replace string
		unit    string
	}{
		{
			name:    "g10-standard-floor-disabled",
			file:    "config.go",
			target:  `if req == "" {`,
			replace: `if req == "" || true {`,
			unit:    "TestStandardClassAFloorEnforcedAndRepoOwnedGateJsonAccepted",
		},
		{
			name:    "dispatch-workflow-validation-bypassed",
			file:    "dispatch.go",
			target:  `if !validWorkflowName.MatchString(wf) {`,
			replace: `if false && !validWorkflowName.MatchString(wf) {`,
			unit:    "TestDispatchWorkflowRejectsShellMetacharacters",
		},
		{
			name:    "core-share-cap-exceeds-80",
			file:    "util.go",
			target:  `return math.Min(0.8, math.Max(0.05, v))`,
			replace: `return math.Min(1.0, math.Max(0.05, v))`,
			unit:    "TestCoreShareRejectsNonFiniteAndCapsAtEightyPercent",
		},
		{
			name:    "release-profile-check-bypassed",
			file:    "config.go",
			target:  `if !release {`,
			replace: `if false && !release {`,
			unit:    "TestOnlyTheReleaseProfileIsBuilt",
		},
		{
			name:    "standin-accepts-non-questions",
			file:    "standin.go",
			target:  `return crate, !probe || (crate != "" && crate != "___")`,
			replace: `return crate, !probe && crate != "" && crate != "___"`,
			unit:    "TestTheStandInTreatsOnlyQuestionsAsQuestions",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			// Copy only top-level *.go and go.mod from srcDir (folder-name independent!).
			entries, err := os.ReadDir(srcDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.IsDir() || (!strings.HasSuffix(e.Name(), ".go") && e.Name() != "go.mod") {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(work, e.Name()), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			mutPath := filepath.Join(work, tc.file)
			raw, err := os.ReadFile(mutPath)
			if err != nil {
				t.Fatal(err)
			}
			orig := string(raw)
			if !strings.Contains(orig, tc.target) {
				t.Fatalf("A13 applicability failure: mutation target %q not found in %s", tc.target, tc.file)
			}
			mutated := strings.Replace(orig, tc.target, tc.replace, 1)
			if mutated == orig {
				t.Fatalf("A13 applicability failure: mutation %s was a no-op", tc.name)
			}
			if err := os.WriteFile(mutPath, []byte(mutated), 0o644); err != nil {
				t.Fatal(err)
			}
			c := exec.Command("go", "test", "-count=1", "-run", "^"+tc.unit+"$", ".")
			c.Dir = work
			c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
			out, err := c.CombinedOutput()
			if err == nil {
				t.Fatalf("mutation %s SURVIVED %s!\n%s", tc.name, tc.unit, out)
			}
		})
	}
}
