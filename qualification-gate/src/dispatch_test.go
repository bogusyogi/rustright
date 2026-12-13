package main

import (
	"strings"
	"testing"
)

// B3: the record is RightKit's rightkit.gate-start/1 fixture field for field (scripts/ci/fixtures/
// gate-start-binding.json, mirrored here), and a request id that cannot be a ref segment never names one.
func TestTheGateStartRecordIsRightKitsFixtureAndItsRefIsLegal(t *testing.T) {
	fixture := `{"schema":"rightkit.gate-start/1","repo":"bogusyogi/rightkit","workflow":".github/workflows/ci.yml","ref":"refs/heads/main",` +
		`"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","tree":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","request_id":"rr-job-1","run":{"id":27100000001,"attempt":1}}`
	for _, ref := range []string{"main", "refs/heads/main"} {
		if got := gateStartBinding("bogusyogi/rightkit", "ci.yml", ref, strings.Repeat("a", 40), strings.Repeat("b", 40), "rr-job-1", 27100000001); got != fixture {
			t.Fatalf("ref %q: the record is\n%s\nnot RightKit's fixture\n%s", ref, got, fixture)
		}
	}
	for id, legal := range map[string]bool{"01797095375513915100-ef403f": true, "rr-job-1": true, "a..b": false, "x.lock": false, "x.": false,
		"-x": false, "a:b": false, "a/b": false, "": false, strings.Repeat("a", 129): false} {
		if name, ok := gateStartRef(id); ok != legal || (ok && name != "refs/rightkit-gate-starts/"+id) {
			t.Errorf("request id %q: %s %v, want legal %v", id, name, ok, legal)
		}
	}
	if _, why := writeGateStart("o/r", "ci.yml", "main", strings.Repeat("a", 40), strings.Repeat("b", 40), "a..b", 1); !strings.Contains(why, "cannot name a ref") {
		t.Fatalf("an illegal request id was written: %q", why)
	}
}
