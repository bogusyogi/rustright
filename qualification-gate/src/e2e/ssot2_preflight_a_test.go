package e2e_test

import (
	"fmt"
	"strings"
	"testing"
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

func TestL6AWrongFlagAndAStaleGeneratedStepListAreEachRefusedBeforeAnyWork(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()

	// Good arm: the list as the generator writes it (the standard check first) runs once, and the work is done.
	good := ssot2PreflightAGeneratedList(b, []string{`{"id": "standard", "standard": true}`}, "the generated list as it is written")
	code, reply := b.runJSON("build")
	if wcode, results := b.waitJobs(reply); code != 0 || wcode != 0 || reply["status"] != "queued" || reply["commit"] != good || results[0]["status"] != "pass" || stepLabels(b) != "[ws1-b]" {
		t.Fatalf("the generated list as written: %d %v %v; steps %s", code, reply, results, stepLabels(b))
	}
	emptied(b)
	jobs := len(ssotPreflightAJobFolders(b))

	// A wrong flag is refused by the command itself, with the usage, whatever the list says.
	for _, args := range [][]string{{"--to", "build", "--unit", "ws1"}, {"--to", "build", "--bogus"}, {"--to", "preflight", "--changed"}} {
		code, out, errOut := b.gate(append([]string{"run"}, args...)...)
		if code != 2 || !strings.Contains(errOut, "usage: gate run [path]") || strings.Contains(out, "queued") {
			t.Fatalf("gate run %v: %d %q %q", args, code, out, errOut)
		}
	}

	// A stale generated list is refused, at every request that reads it, before anything runs.
	for _, stale := range []struct {
		why      string
		standard []string
		said     string
	}{
		{"a generated list that lost its standard check", nil, "the step list has no standard check"},
		{"a generated list whose standard check was edited to carry its own command", []string{`{"id": "standard", "standard": true, "cmd": "true"}`}, "the standard check is"},
		{"a generated list with two standard checks", []string{`{"id": "standard", "standard": true}`, `{"id": "standard-two", "standard": true}`}, "a step list has one standard check"},
	} {
		bad := ssot2PreflightAGeneratedList(b, stale.standard, stale.why)
		for _, to := range []string{"preflight", "b", "build", "package"} {
			code, reply, said := ssotPreflightAReplyOf(b, "run", "--to", to, "--json", "--commit", bad)
			if reply == nil || code != 2 || !strings.Contains(strings.Join(problemsOf(reply), " ")+fmt.Sprint(reply["error"]), stale.said) || len(ssotPreflightAJobsOf(reply)) != 0 {
				t.Fatalf("%s, asked --to %s: %d %v %s", stale.why, to, code, reply, said)
			}
		}
		if events := b.ledgerEvents(""); len(events) != 0 || len(queued(t, b)) != 0 {
			t.Fatalf("%s: a step or check ran, or a job is queued: %v %v", stale.why, events, queued(t, b))
		}
		if got := len(ssotPreflightAJobFolders(b)); got != jobs {
			t.Fatalf("%s: a job was made: %d folders, were %d", stale.why, got, jobs)
		}
	}

	// The repaired list, committed again, runs: the refusals were the list's, nothing else.
	b.write("ws1/src.txt", "repaired\n")
	fixed := ssot2PreflightAGeneratedList(b, []string{`{"id": "standard", "standard": true}`}, "the list repaired by generating it again")
	code, reply = b.runJSON("build")
	if wcode, results := b.waitJobs(reply); code != 0 || wcode != 0 || reply["commit"] != fixed || results[0]["status"] != "pass" || stepLabels(b) != "[ws1-b]" {
		t.Fatalf("the repaired list: %d %v %v; steps %s", code, reply, results, stepLabels(b))
	}
}
