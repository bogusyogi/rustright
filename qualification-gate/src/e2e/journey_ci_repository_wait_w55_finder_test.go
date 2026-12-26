package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJourneyCICountsItsLocalRepositoryWait(t *testing.T) {
	j := newJourney(t)
	gh, calls := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	hold := j.held(filepath.Join(j.tmp, "hold-stage"))
	defer letGo(t, hold)
	j.write("src.txt", "source\n")
	j.writeConfig(map[string]any{"workspaces": []map[string]any{
		space("holder", map[string]any{"kind": "node", "build": []string{stepCmd("hold", hold)}}),
		space("check", map[string]any{"kind": "node", "build": []string{stepCmd("pass")}}),
	}, "ci": map[string]any{"workflow": "ci.yml"}})
	sha := j.commit("two non-Go workspaces share stage.lock")
	if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	native := j.start(j.repo, "build", "--workspace", "holder", "--json")
	until(t, "the ordinary native build holds the repository stage", func() bool { return readOr(hold+".pid") != "" })
	remote := j.start(j.repo, "remote", "--json")
	remote.passes("the hosted-only request passes while native still holds the stage")
	if !exists(hold) || strings.Contains(remote.err(), "waiting for the build before it") || strings.Count(readOr(calls), "/dispatches") != 1 {
		t.Fatalf("hosted-only control did not bypass native work: %s%s", remote.out(), remote.err())
	}

	waiting := "waiting for the build before it in this repository"
	combined := j.start(j.repo, "ci", "--workspace", "check", "--json")
	until(t, "CI is blocked by the ordinary build's exact repository stage lock", func() bool {
		return strings.Contains(combined.err(), waiting)
	})
	start := time.Now()
	// Maintain a fixture-owned wait long enough to distinguish it from journal rounding.
	// The assertion uses actual observed elapsed time, not the nominal sleep.
	time.Sleep(150 * time.Millisecond)
	bound := time.Since(start).Seconds()
	if strings.Count(readOr(calls), "/dispatches") != 1 {
		t.Fatal("CI dispatched before its local workspace was admitted")
	}
	letGo(t, hold)
	native.passes("the unopposed ordinary build ends")
	combined.passes("CI builds and watches after the ordinary lock is released")
	if strings.Contains(native.err(), waiting) || strings.Count(readOr(calls), "/dispatches") != 2 {
		t.Fatalf("ordinary build was not unopposed or combined CI did not dispatch once: %s%s", native.err(), combined.err())
	}

	rows := strings.FieldsFunc(strings.TrimSpace(readText(t, filepath.Join(j.home, "logs", "builds.jsonl"))), func(r rune) bool { return r == '\n' })
	if len(rows) != 2 {
		t.Fatalf("expected exactly two native records and none for remote: %v", rows)
	}
	timesOf := func(raw, workspace string) (waited, worked float64) {
		t.Helper()
		var row struct {
			Workspaces string  `json:"workspaces"`
			Waited     float64 `json:"in_line_seconds"`
			Worked     float64 `json:"worked_seconds"`
			Status     string  `json:"status"`
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil || row.Workspaces != workspace || row.Status != "pass" {
			t.Fatalf("wrong native journal record for %s: %s (%v)", workspace, raw, err)
		}
		return row.Waited, row.Worked
	}
	if _, worked := timesOf(rows[0], "holder"); worked+.001 < bound {
		t.Errorf("the same measured %.3fs interval is useful work for the holder, not its queue time: %.3fs worked", bound, worked)
	}
	if waited, _ := timesOf(rows[1], "check"); waited+.001 < bound {
		t.Errorf("combined CI recorded %.3fs wait after a measured %.3fs held interval", waited, bound)
	}
}
