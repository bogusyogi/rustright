package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchDoesNotRePollARunOfAnotherCommit(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "first\n")
	j.writeConfig(map[string]any{
		"workspaces": []map[string]any{space("app", map[string]any{"build": []string{stepCmd("pass")}})},
		"ci":         map[string]any{"workflow": "ci.yml"},
	})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	other := j.commit("a different commit")
	j.write("src.txt", "second\n")
	requested := j.commit("the requested commit")
	says := func(status string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte(status+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	count := func(what string) int { return strings.Count(readOr(callLog), what) }
	j.step("matching revision is eligible for a CI receipt", func(t *testing.T) {
		says("completed " + requested + " success")
		got := j.ask(0, "remote")
		if got["status"] != "pass" || at(got, "ci", "commit") != requested {
			t.Fatalf("the matching run did not qualify: %v", got)
		}
	})
	j.step("a status without a usable revision is polled again", func(t *testing.T) {
		says("in_progress null")
		read := count("/actions/runs/")
		going := j.start(j.repo, "remote", "--json")
		until(t, "a second status lookup or early refusal", func() bool {
			select {
			case <-going.ended:
				return true
			default:
				return count("/actions/runs/") > read+1
			}
		})
		says("completed " + requested + " success")
		going.passes("a temporary missing revision is not pinned as a mismatch")
	})
	j.step("known other revision is refused on the first poll", func(t *testing.T) {
		says("in_progress " + other)
		sent, read := count("/dispatches"), count("/actions/runs/")
		going := j.start(j.repo, "remote", "--json")
		until(t, "the wrong revision is refused or Gate polls it again", func() bool {
			select {
			case <-going.ended:
				return true
			default:
				return count("/actions/runs/") > read+1
			}
		})
		// Release an unfixed watcher promptly once it proves the extra poll.
		says("completed " + other + " success")
		if code := going.ends(); code != 2 || count("/dispatches") != sent+1 || count("/actions/runs/") != read+1 {
			t.Errorf("wrong revision: exit %d, sent %d times, polled %d times: %s%s",
				code, count("/dispatches")-sent, count("/actions/runs/")-read, going.out(), going.err())
		}
		contains(t, "why it stopped", going.out(), fmt.Sprintf("is of commit %s, not of %s", other, requested))
	})
}
