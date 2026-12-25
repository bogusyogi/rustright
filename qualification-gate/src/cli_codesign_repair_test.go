//go:build darwin

package main

import (
	"strings"
	"testing"
)

// P099: codesign takes the requirement only after a "=" follows -R; without it the text is a file name and every program is refused.
// The requirement also names a Developer ID leaf, so an Apple-issued certificate that names our team does not pass.
func TestP099CodesignRequirementIsNamed(t *testing.T) {
	args := codesignArgs("/x/gate")
	for i, a := range args {
		if a == "-R" {
			req := ""
			if i+1 < len(args) {
				req = args[i+1]
			}
			if !strings.HasPrefix(req, "=anchor apple generic") || !strings.Contains(req, macTeamID) {
				t.Fatalf("the requirement after -R is %q, want =anchor ... %s", req, macTeamID)
			}
			if !strings.Contains(req, "and certificate leaf[field.1.2.840.113635.100.6.1.13] exists") {
				t.Fatalf("the requirement %q lacks the Developer ID clause", req)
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
