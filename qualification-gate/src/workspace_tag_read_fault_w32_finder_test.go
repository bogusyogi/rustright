package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A successful empty ref read is evidence. A failed ref read is not proof
// that the repository still has no tags and must not reuse that plan key.
func TestTagReadingWorkspaceRequiresAHonestRefQuery(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("source.txt", "fixture source")
	sha := r.commit()
	ws := &Workspace{ID: "web", Kind: "node", Dir: ".", Build: []Step{{Cmd: "git describe --tags"}}}
	cfg := &Config{}
	empty, err := workspacePlan(r.dir, sha, cfg, ws, "build", false)
	if err != nil || len(empty) != 1 || empty[0].Extra.Tags == "" {
		t.Fatalf("the real empty tag set must yield a tag-bound plan: %v %v", empty, err)
	}
	r.git("-c", "tag.gpgSign=false", "tag", "fixture-v1")
	tagged, err := workspacePlan(r.dir, sha, cfg, ws, "build", false)
	if err != nil || len(tagged) != 1 || tagged[0].Extra.Tags == empty[0].Extra.Tags || tagged[0].Key == empty[0].Key {
		t.Fatalf("a real tag must distinguish the key from a successful empty read: %v %v", tagged, err)
	}
	real, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "git-tag-probe")
	t.Setenv("FINDER_TAG_QUERY_FAULT", trace)
	t.Setenv("FINDER_FETCH_POSTCHECK_GIT", gitProgram())
	saved := gitProgram
	gitProgram = func() string { return real }
	t.Cleanup(func() { gitProgram = saved })

	got, err := workspacePlan(r.dir, sha, cfg, ws, "build", false)
	if readText(trace) != "tag query started" {
		t.Fatal("the fixture must observe the selected tag query, not a different refusal")
	}
	if err == nil || !strings.Contains(err.Error(), "synthetic ref read failure") {
		t.Fatalf("failed tags may not stand for the previously valid empty tag state: plan=%v err=%v", got, err)
	}

	if err := os.Remove(trace); err != nil {
		t.Fatal(err)
	}
	ws.Build[0].Cmd = "echo not-tag-reading"
	if plain, err := workspacePlan(r.dir, sha, cfg, ws, "build", false); err != nil || len(plain) != 1 || plain[0].Extra.Tags != "" || exists(trace) {
		t.Fatalf("unrelated steps should not start the mutable ref probe: plan=%v err=%v", plain, err)
	}
}
