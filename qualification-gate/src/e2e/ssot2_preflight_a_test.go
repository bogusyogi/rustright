package e2e_test

import (
	"strings"
)

// SSOT rows of round 2, batch preflight-a. The engine's part of L6: wrong arguments and a stale generated step list
// (the standard check lost, altered or doubled) are each refused at the door of every request, with nothing started,
// while the commit that holds the repaired list runs. The faithful "both in one answer" form is a finding
// (ssot2_preflight_a_finding_test.go).

// ssot2PreflightAGeneratedList writes a generated step list with the given checks (the standard check is not added) and
// commits it.
func ssot2PreflightAGeneratedList(b *envBox, standard []string, why string) string {
	checks := append([]string{}, standard...)
	checks = append(checks, `{"id": "docs", "cmd": `+q(stepCmd("check", b.ledger, "docs", "docs/readme.txt"))+`, "reads": ["docs"]}`)
	b.write("gate.json", `{"checks": [`+strings.Join(checks, ",")+`],
 "workspaces": [{"id": "ws1", "dir": "ws1", "reads": ["ws1"], "b": [`+q(stepCmd("step", b.ledger, "ws1-b", "src.txt"))+`]}]}`)
	return b.commit(why)
}
