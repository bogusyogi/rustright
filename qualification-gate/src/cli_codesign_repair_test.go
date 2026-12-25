//go:build darwin

package main

import (
	"strings"
	"testing"
)

// P099: codesign takes the requirement only after a "=" follows -R; without it the text is a file name and every program is refused.
func TestP099CodesignRequirementIsNamed(t *testing.T) {
	args := codesignArgs("/x/gate")
	for i, a := range args {
		if a == "-R" {
			if i+1 >= len(args) || !strings.HasPrefix(args[i+1], "=anchor apple generic") || !strings.Contains(args[i+1], macTeamID) {
				t.Fatalf("the requirement after -R is %q, want =anchor ... %s", args[i+1:min(i+2, len(args))], macTeamID)
			}
			return
		}
	}
	t.Fatalf("no -R in %v", args)
}

// P099: a signed Apple program is refused for not meeting the release requirement, not for an invalid requirement.
func TestP099SignedAppleProgramFailsTheRequirement(t *testing.T) {
	said := codesignProblem("/usr/bin/true")
	if said == "" {
		t.Fatal("/usr/bin/true, which is not our release, was accepted")
	}
	if strings.Contains(said, "invalid requirement") || !strings.Contains(said, "failed to satisfy") {
		t.Fatalf("codesign said %q, want a failure to satisfy the requirement", said)
	}
}
