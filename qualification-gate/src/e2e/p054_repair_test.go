package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// P054 (26 December 2026): GitHub starts the run and answers 502; Gate finds that run by its request id and watches it, and sends no second run.
func TestP054(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	// The stand-in names its first started run 27100000001 and answers 502 for the dispatch that started it; the run completes with success.
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-started-502"), nil, 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("a dispatch answered 502 whose run GitHub started: exit %d, %v", code, doc)
	}
	if sent := strings.Count(readOr(callLog), "/dispatches"); sent != 1 {
		t.Errorf("the commit was sent %d times, want once", sent)
	}
	if receipt := readResult(t, stageDir(t, j.envBox, sha), "ci-"+sha); receipt["workflow_run_id"] != float64(27100000001) {
		t.Errorf("the receipt names run %v, want 27100000001", receipt["workflow_run_id"])
	}
}

// P054: the same request asked again after "no run found" looks for its run first, and then posts exactly once more.
func TestP054SameRequestLooksFirst(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	// The first dispatch answers 502 and starts nothing: its request finds no run, and is refused.
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-fails"), nil, 0o644)
	if code, doc := gateJSON(t, j.envBox, "remote", "--json"); code != 2 || doc["status"] != "refused" {
		t.Errorf("a 502 that started nothing: exit %d, %v", code, doc)
	}
	_ = os.Remove(filepath.Join(gh, "gh-dispatch-fails"))
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	if code, doc := gateJSON(t, j.envBox, "remote", "--json"); code != 0 || doc["status"] != "pass" {
		t.Errorf("the same request asked again: exit %d, %v", code, doc)
	}
	// Each ask sends once: the second looks for its run before it sends.
	sent, looked := 0, false
	for _, line := range strings.Split(readOr(callLog), "\n") {
		switch {
		case strings.Contains(line, "/dispatches"):
			sent++
			if sent == 2 && !looked {
				t.Errorf("the second dispatch was sent without looking for the first request's run")
			}
		case strings.Contains(line, "/runs?") && sent == 1:
			looked = true
		}
	}
	if sent != 2 {
		t.Errorf("sent %d times, want 2", sent)
	}
}

// P054: a dispatch GitHub refuses with a 4xx is refused at once, names GitHub's message, looks for no run, and leaves no start in progress.
func TestP054RefusalAtOnce(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-422"), nil, 0o644)
	began := time.Now()
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 2 || doc["status"] != "refused" || !strings.Contains(fmt.Sprint(doc["error"]), "HTTP 422") {
		t.Errorf("a dispatch GitHub refused: exit %d, %v", code, doc)
	}
	if looks := strings.Count(readOr(callLog), "/runs?"); looks != 0 {
		t.Errorf("GitHub's runs were looked for %d times after a 4xx", looks)
	}
	if elapsed := time.Since(began); elapsed > 30*time.Second {
		t.Errorf("the refusal took %s", elapsed)
	}
	raw, err := os.ReadFile(filepath.Join(stageDir(t, j.envBox, sha), "start-"+sha+".json"))
	var record map[string]any
	if err != nil || json.Unmarshal(raw, &record) != nil || record["state"] != "refused" {
		t.Errorf("the start record after a 4xx: %v %s", err, raw)
	}
}

// P054: a run GitHub started a second time under the same request is the one named, the newest attempt.
func TestP054NewestAttemptNamed(t *testing.T) {
	j := newJourney(t)
	gh, _ := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	tree := j.git("rev-parse", sha+"^{tree}")
	// Two runs of request req-p054 exist: the first failed, the second, the newer attempt, passed. The record says the request is unresolved.
	dir := stageDir(t, j.envBox, sha)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"schema":"rustright.ci-start/1","commit":%q,"tree":%q,"workflow":"ci.yml","request_id":"req-p054","attempt":1,"state":"posting"}`, sha, tree)
	if err := os.WriteFile(filepath.Join(dir, "start-"+sha+".json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gh, "gh-started-27100000001"), []byte("req-p054 "+sha+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-started-27100000002"), []byte("req-p054 "+sha+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" failure"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000002"), []byte("completed "+sha+" success"), 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("the newest attempt passed, asked as the same request: exit %d, %v", code, doc)
	}
	if receipt := readResult(t, dir, "ci-"+sha); receipt["workflow_run_id"] != float64(27100000002) {
		t.Errorf("the receipt names run %v, want the newest attempt 27100000002", receipt["workflow_run_id"])
	}
}

// P054: a start record of an ended run does not stop a new ask, which starts its own run (journey_ci_test.go:313 says the same).
func TestP054EndedRecordDoesNotStopANewAsk(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	tree := j.git("rev-parse", sha+"^{tree}")
	dir := stageDir(t, j.envBox, sha)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"schema":"rustright.ci-start/1","commit":%q,"tree":%q,"workflow":"ci.yml","request_id":"req-old","attempt":1,"state":"ended","workflow_run_id":27100000000}`, sha, tree)
	if err := os.WriteFile(filepath.Join(dir, "start-"+sha+".json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("a new ask after an ended run: exit %d, %v", code, doc)
	}
	if sent := strings.Count(readOr(callLog), "/dispatches"); sent != 1 {
		t.Errorf("a new ask after an ended run sent %d times, want once", sent)
	}
}

// P054: a start record that cannot be read binds the live run of its commit and sends nothing.
func TestP054UnreadableRecordBindsALiveRun(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	dir := stageDir(t, j.envBox, sha)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "start-"+sha+".json"), []byte("{not a record"), 0o644); err != nil {
		t.Fatal(err)
	}
	// GitHub shows a run of this commit still in progress: it is the one the record is bound to.
	_ = os.WriteFile(filepath.Join(gh, "gh-started-27100000001"), []byte("req-live "+sha+" in_progress\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("an unreadable record with a live run: exit %d, %v", code, doc)
	}
	if sent := strings.Count(readOr(callLog), "/dispatches"); sent != 0 {
		t.Errorf("the live run was bound, yet the commit was sent %d times", sent)
	}
	if receipt := readResult(t, dir, "ci-"+sha); receipt["workflow_run_id"] != float64(27100000001) {
		t.Errorf("the receipt names run %v, want the live run 27100000001", receipt["workflow_run_id"])
	}
}

// P054: a start record that cannot be read, with no live run on GitHub, is replaced by a new request, which is posted once.
func TestP054UnreadableRecordWithNoLiveRunPostsAnew(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	dir := stageDir(t, j.envBox, sha)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "start-"+sha+".json")
	if err := os.WriteFile(record, []byte("{not a record"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("an unreadable record with no live run: exit %d, %v", code, doc)
	}
	if sent := strings.Count(readOr(callLog), "/dispatches"); sent != 1 {
		t.Errorf("the request was sent %d times, want once", sent)
	}
	var replaced map[string]any
	raw, _ := os.ReadFile(record)
	if json.Unmarshal(raw, &replaced) != nil || replaced["state"] != "ended" {
		t.Errorf("the unreadable record was not replaced by a readable one: %s", raw)
	}
}
