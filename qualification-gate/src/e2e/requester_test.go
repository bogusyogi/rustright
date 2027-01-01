package e2e_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyRequester(t *testing.T) {
	j := newJourney(t)
	hold := j.held(filepath.Join(j.tmp, "hold-requester"))
	j.write("src/a.txt", "requester fixture\n")
	standardStub(j.write)
	j.plan(planOf(nil, map[string]any{"id": "ws", "dir": ".", "kind": "node", "reads": []string{"src"},
		"build": []string{j.note("working") + " && " + stepCmd("hold", hold)}, "tests": []string{stepCmd("pass")}}))
	j.commit("fixture")
	const thread = "01234567-89ab-cdef-0123-456789abcdef"
	const want = "codex:" + thread
	j.env["CODEX_THREAD_ID"] = thread
	id := detached(t, j.envBox, "build", "--workspace", "ws")
	delete(j.env, "CODEX_THREAD_ID")
	j.awaits("working")
	for _, dir := range []string{"running", "asked", "runs"} {
		var rec map[string]any
		if json.Unmarshal([]byte(readText(t, filepath.Join(j.home, dir, id+".json"))), &rec) != nil || rec["requester"] != want {
			t.Fatalf("missing requester in %s", dir)
		}
	}
	contains(t, "active folder", j.say(0, "status", "--folder", j.repo), want)
	contains(t, "running build", j.say(0, "status", id), want)
	contains(t, "overlap", j.say(2, "build", "--workspace", "ws"), want)
	letGo(t, hold)
	j.say(0, "wait", id)
	if runStatusOf(t, j.envBox, id)["requester"] != want {
		t.Fatal("terminal status lost the original requester")
	}
	for _, line := range strings.Split(readText(t, filepath.Join(j.home, "logs", "builds.jsonl")), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) == nil && row["run_id"] == id && row["requester"] == want {
			return
		}
	}
	t.Fatal("no matching build ledger row")
}
