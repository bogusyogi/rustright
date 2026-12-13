package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// A repository cannot approve its own new workflow or build script by editing
// a local exception list. The floor also binds each reviewed file by digest.
// RightKit .gitattributes keeps these LF on both hosts.
const (
	rkWorkflow    = ".github/workflows/ci.yml"
	rkWorkflowSHA = "92bfd2ac07319ff75c5c215f2828945e4e4c92521e56e4404a0be08bbfa3fb04"
	rkBuild       = "crates/rightkit-context-runtime/build.rs"
	rkBuildSHA    = "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71"
	rkReviews     = "ci/build-script-scope.json"
	rkContract    = "docs/GATE-CONTRACT.md"
)

func rightKit(files map[string]bool, read func(string) string) bool {
	var pkg struct{ Name string }
	return files["package.json"] && json.Unmarshal([]byte(read("package.json")), &pkg) == nil && pkg.Name == "rightkit-shared"
}

func reviewedHash(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

// GC-T25 currently admits the push to main for cheap checks. Only dispatch
// can start the four native matrices in this reviewed workflow. Retiring
// the operative row or changing the workflow closes this exception.
func interimMainPush(rel, ref, digest string, files map[string]bool, read func(string) string) bool {
	if rel != rkWorkflow || ref != "main" || digest != rkWorkflowSHA {
		return false
	}
	if !files[rkContract] || !rightKit(files, read) {
		return false
	}
	for _, line := range strings.Split(read(rkContract), "\n") {
		if strings.HasPrefix(line, "| GC-T25 |") {
			return strings.Contains(line, "a push starts only the cheap rows on `main` (G17)") && strings.Contains(line, "| operative |")
		}
	}
	return false
}

// G35 reviewed the opt-in host identity lookup. No other script, including
// an edited script accompanied by a matching edit to the ledger, inherits it.
func reviewedHostIdentity(rel, digest string, files map[string]bool, read func(string) string) bool {
	if rel != rkBuild || digest != rkBuildSHA {
		return false
	}
	if !files[rkReviews] || !rightKit(files, read) {
		return false
	}
	var scope struct {
		Exceptions []struct {
			File, SHA256, Reason string
			Kinds                []string
		}
	}
	if json.Unmarshal([]byte(read(rkReviews)), &scope) != nil {
		return false
	}
	matched := false
	for _, r := range scope.Exceptions {
		if r.File != rel {
			continue
		}
		if matched || r.SHA256 != digest || len(r.Kinds) != 1 || r.Kinds[0] != "git" || strings.TrimSpace(r.Reason) == "" {
			return false
		}
		matched = true
	}
	return matched
}
