package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// LR10-3 / AN01: Windows reported a wrong tree after a file-mode change. What the gate takes as a commit's identity is
// Git's own tree (id and mode of each path), never the host file system's idea of a mode. A commit that changes only
// the executable bit of a file a step reads must void that step, on every host; an empty commit voids nothing.
func TestAnnexLR103ACommittedModeChangeAloneVoidsTheStepsThatReadTheFile(t *testing.T) {
	b := newBox(t)
	b.write("ws1/src.txt", "ws1 ok\n")
	b.write("ws2/src.txt", "ws2 ok\n")
	b.write("docs/readme.txt", "docs ok\n")
	cfg := toyConfig(b)
	cfg["workspaces"].([]any)[0].(map[string]any)["reads"] = []string{"ws1/src.txt"} // the file itself, so its own id and mode are the input
	b.writeConfig(cfg)
	b.commit("initial repo")
	b.startServices()
	passes(t, b, "the first build")

	// good control: a commit that changes nothing is answered from what is stored, for both workspaces
	b.git("commit", "-q", "--allow-empty", "-m", "no change")
	if steps, reply := asked(t, b); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("an empty commit: %v %v", reply["status"], steps)
	}

	// defect arm: the same bytes, only the committed mode differs
	b.git("update-index", "--chmod=+x", "ws1/src.txt")
	b.git("commit", "-q", "-m", "ws1/src.txt becomes executable")
	if got := b.git("ls-tree", "HEAD", "ws1/src.txt"); !strings.HasPrefix(got, "100755 ") {
		t.Fatalf("the commit does not record the mode change: %q", got)
	}
	steps, reply := asked(t, b)
	if len(steps) != 1 || fmt.Sprint(steps[0]) == "[]" {
		t.Fatalf("a mode-only commit of a file ws1 reads did not void ws1's steps: %v %v", reply["status"], steps)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || len(results) != 1 || results[0]["workspace"] != "ws1" {
		t.Fatalf("the rerun: %d %v", wcode, results)
	}
	// ws2 reads other files: its stored answer stands
	if steps, reply := asked(t, b); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("asked again: %v %v", reply["status"], steps)
	}
}
