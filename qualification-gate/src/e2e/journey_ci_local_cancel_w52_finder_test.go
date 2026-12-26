package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyCILocalCancellationIsNotCodeFailure(t *testing.T) {
	j := newJourney(t)
	_, calls := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	hold := filepath.Join(j.tmp, "hold-ci-local")
	j.write(".gitignore", "flag.txt\n")
	j.write("src.txt", "source\n")
	j.write("flag.txt", "BAD\n")
	j.write(".github/workflows/ci.yml", startableWorkflow)
	j.writeConfig(map[string]any{"workspaces": []map[string]any{space("ws", map[string]any{
		"kind": "node", "reads": []string{"src.txt"}, "build": []string{stepCmd("hold", hold) + " && " + stepCmd("check", j.ledger, "local", "flag.txt")},
	})}, "ci": map[string]any{"workflow": "ci.yml"}})
	sha := j.commit("a local CI build with a held native step")
	post := func() int { return strings.Count(readOr(calls), "/dispatches") }

	if doc := j.ask(1, "ci", "--workspace", "ws"); doc["status"] != "fail" || doc["ci"] != nil || post() != 0 {
		t.Fatalf("ordinary local code failure was not a failure with no dispatch: %v", doc)
	}
	dir := stageDir(t, j.envBox, sha)
	prior := map[string]string{}
	for _, name := range []string{"build", "test"} {
		path := filepath.Join(dir, name+".json")
		prior[path] = fileSHA(t, path)
	}
	if err := os.Remove(hold + ".pid"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	j.held(hold)
	defer letGo(t, hold)
	going := j.start(j.repo, "ci", "--workspace", "ws", "--json")
	until(t, "current CI has entered its local held build", func() bool { return readOr(hold+".pid") != "" })
	id := fmt.Sprint(at(j.runningIn(j.repo), 0, "run_id"))
	j.say(0, "cancel", id)
	reply := map[string]any{}
	if code := going.ends(); json.Unmarshal([]byte(going.out()), &reply) != nil || code == 0 || reply["status"] != "cancelled" || reply["ci"] != nil || post() != 0 {
		t.Errorf("explicit local stop did not report cancelled without dispatch: exit %d, JSON %v; %s%s", code, reply, going.out(), going.err())
	}
	for path, want := range prior {
		if hash := fileSHA(t, path); hash != want {
			t.Errorf("local stop replaced prior receipt %s: got %s want %s", path, hash, want)
		}
	}
}
