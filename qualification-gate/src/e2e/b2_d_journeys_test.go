package e2e_test

import (
	"fmt"
	"os"
	"testing"
)

// T7 (Adrian's acceptance rows, 26 December 2026): a stored pass belongs to the command it passed. A check that passed is run again
// when its command changes to one that fails, and the new answer is a fail, not the kept pass. A key without the command would
// keep the pass; cache.go's cacheKey takes the command in its key.
func TestJourneyB2DAPassedCheckIsNotKeptForAnotherCommand(t *testing.T) {
	j := newJourney(t)
	j.step("a check that passed is not kept when its command changes to one that fails", func(t *testing.T) {
		j.clear()
		j.plan(planOf([]map[string]any{check("held", stepCmd("pass"))}))
		if doc := j.ask(0, "preflight"); doc["status"] != "pass" {
			t.Fatalf("the first check: %v", doc)
		}
		j.plan(planOf([]map[string]any{check("held", stepCmd("fail", "3"))}))
		code, doc := gateJSON(t, j.envBox, "preflight", "--json")
		row := checkRows(doc)["held"]
		if code == 0 || row["status"] != "fail" || row["cached"] == true {
			t.Errorf("exit %d, the changed check: %v", code, row)
		}
	})
}

// T5.2 (Adrian's acceptance rows, 26 December 2026): a failed check says so in its own row, and names a log that exists, so that a
// reader of the JSON can go to the output. The passing check beside it keeps its pass.
func TestJourneyB2DAFailedCheckRowKeepsItsStatusAndLog(t *testing.T) {
	j := newJourney(t)
	j.step("a failed check row keeps its status, and the log it names exists", func(t *testing.T) {
		j.clear()
		j.plan(planOf([]map[string]any{check("ok", stepCmd("pass")), check("bad", stepCmd("fail", "3"))}))
		code, doc := gateJSON(t, j.envBox, "preflight", "--json")
		rows := checkRows(doc)
		if code == 0 || rows["ok"]["status"] != "pass" || rows["bad"]["status"] != "fail" {
			t.Fatalf("exit %d, the rows: %v", code, rows)
		}
		if _, err := os.Stat(fmt.Sprint(rows["bad"]["log"])); err != nil {
			t.Errorf("the failed check names no log that exists: %v", err)
		}
	})
}
