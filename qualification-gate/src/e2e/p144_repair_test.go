package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// P144 (26 December 2026): a build step that runs past its time limit fails with timed_out, its log ends with the cap message, and the log is kept whole.
func TestP144(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "1\n")
	j.plan(planOf(nil, space("ws", map[string]any{"kind": "node", "timeout_s": 1, "build": []string{stepCmd("sleep", "30")}})))
	j.commit("a build that runs past its limit")
	code, doc := gateJSON(t, j.envBox, "build", "--workspace", "ws", "--json")
	if code == 0 {
		t.Fatalf("a build step past its limit passed: %v", doc)
	}
	steps, _ := at(doc, "build", "workspaces", "ws", "steps").([]any)
	var step map[string]any
	for _, s := range steps {
		if at(s, "name") == "build:1" {
			step, _ = s.(map[string]any)
		}
	}
	if step == nil || step["status"] != "fail" || step["timed_out"] != true {
		t.Fatalf("build:1 was not a time-limit failure: %v", step)
	}
	logPath, _ := step["log"].(string)
	lines := strings.Split(strings.TrimSpace(readText(t, logPath)), "\n")
	const capLine = "stopped: over the 1 s wall-clock cap"
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, capLine) {
		t.Errorf("the log of the cut short step does not end with the cap message: last line %q", last)
	}
	if !strings.Contains(fmt.Sprint(step["tail"]), capLine) {
		t.Errorf("the tail of the step does not say why it stopped: %v", step["tail"])
	}
}
