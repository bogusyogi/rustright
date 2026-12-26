package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkArtifactPlanLiveMark(t *testing.T, runner bool) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("fixture", "committed input")
	sha := r.commit()
	ws := Workspace{ID: "node", Dir: ".", Kind: "node", Reads: []string{"fixture"}, Build: []Step{{Cmd: "echo build", Outputs: []string{"payload"}}}}
	cfg := &Config{Workspaces: []Workspace{ws}}
	plan, err := workspacePlan(r.dir, sha, cfg, &ws, "build", false)
	if err != nil || len(plan) != 1 {
		t.Fatalf("producer setup: %v %v", plan, err)
	}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	target := outputsDir(rkey, ws.ID)
	if err := writeBytes(filepath.Join(target, "payload"), []byte("retained payload")); err != nil {
		t.Fatal(err)
	}
	if why := copyOutputs(target, plan[0]); why != "" {
		t.Fatal(why)
	}
	cachePut(plan[0].Key, "build", ws.ID, sha, "plan-live-mark", 0, "")
	marker := filepath.Join(target, ".gate-last-built.json")
	if err := writeJSON(marker, M{plan[0].Name: plan[0].Key}); err != nil {
		t.Fatal(err)
	}
	base := p("builds", rkey)
	old := time.Unix(1_000_000_000, 0)
	for _, file := range []string{marker, base, sumsFile(plan[0].Key)} {
		if err := os.Chtimes(file, old, old); err != nil {
			t.Fatal(err)
		}
	}
	got, err := workspacePlan(r.dir, sha, cfg, &ws, "build", runner)
	if err != nil || len(got) != 1 || !got[0].Hit || got[0].Run || got[0].Key != plan[0].Key ||
		readText(p("artifacts", got[0].Key, "payload")) != "retained payload" {
		t.Fatalf("planning should reuse exact artifact evidence: %v %v", got, err)
	}
	for _, file := range []string{marker, base} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().Equal(old) == runner {
			t.Fatalf("live target timestamp policy: runner=%v path=%q mtime=%s", runner, file, info.ModTime())
		}
	}
	if seal, err := os.Stat(sumsFile(plan[0].Key)); err != nil || seal.ModTime().Equal(old) {
		t.Fatalf("actual retained seal's trim timestamp must still renew: %v (%v)", seal, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	got, err = workspacePlan(r.dir, sha, cfg, &ws, "build", runner)
	if err != nil || len(got) != 1 || got[0].Hit == runner {
		t.Fatalf("without live marker, only a retained-evidence plan can hit: %v (%v)", got, err)
	}
	if err := writeJSON(marker, M{plan[0].Name: plan[0].Key}); err != nil {
		t.Fatal(err)
	}
	if err := writeBytes(p("artifacts", plan[0].Key, "payload"), []byte("changed archive")); err != nil {
		t.Fatal(err)
	}
	got, err = workspacePlan(r.dir, sha, cfg, &ws, "build", runner)
	if err != nil || len(got) != 1 || got[0].Hit {
		t.Fatalf("neither plan can reuse a changed retained artifact: %v (%v)", got, err)
	}

}

func TestRunnerPlanRenewsLiveTargetThatItsReuseNeeds(t *testing.T) {
	checkArtifactPlanLiveMark(t, true)
}
