//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// FINDING (L144). The register records that Go caching was disabled and that its value was disputed. The engine's own hosted
// workflow still turns it off: every actions/setup-go step says `cache: false`, and no other step saves a Go build cache, so each
// Windows and macOS machine of the qualification runs compiles Go from nothing. The test is the faithful form of "preserve Go
// caches independently of Rust targets" for that workflow: every setup-go step must either keep its own cache (`cache: true`) or be
// followed in its job by an actions/cache step whose path is Go's build cache. It fails today.
func TestL144TheQualificationWorkflowKeepsAGoBuildCacheOfItsOwn(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "consolidated-gate-qualification.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	var setups []string
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !regexp.MustCompile(`^\s*- uses: actions/setup-go@[0-9a-f]{40}`).MatchString(line) {
			continue
		}
		step, indent := []string{line}, len(line)-len(strings.TrimLeft(line, " "))
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" || len(next)-len(strings.TrimLeft(next, " ")) <= indent {
				break
			}
			step = append(step, next)
		}
		setups = append(setups, strings.Join(step, "\n"))
	}
	if len(setups) == 0 {
		t.Fatal("the workflow has no setup-go step: this test reads the wrong file")
	}
	own := regexp.MustCompile(`(?m)^\s*uses: actions/cache(/restore)?@[0-9a-f]{40}`).MatchString(text) && strings.Contains(text, "go-build")
	for _, step := range setups {
		off := regexp.MustCompile(`(?m)^\s+cache:\s*false\s*$`).MatchString(step)
		if off && !own {
			t.Fatalf("a setup-go step turns Go's cache off and no actions/cache step keeps Go's build cache:\n%s", step)
		}
	}
}
