package main

import "testing"

func TestNamedPreflightDoesNotReadAnExcludedWorkspace(t *testing.T) {
	r := newRepo(t)
	r.write("alpha/safe.txt", "legitimate selected input\n")
	r.write("global.txt", "globally required input\n")
	base := r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+base+",beta/vendor")
	r.git("commit", "-q", "-m", "an unselected workspace has a gitlink")
	sha := r.git("rev-parse", "HEAD")
	cfg := &Config{Checks: []Check{
		{ID: "read-alpha", Workspace: "alpha", Cmd: "echo alpha", Reads: []string{"alpha/safe.txt"}},
		{ID: "read-beta", Workspace: "beta", Cmd: "echo beta", Reads: []string{"beta"}},
		{ID: "repo-global", Cmd: "echo global", Reads: []string{"global.txt"}},
	}}
	got, err := planChecks(r.dir, sha, cfg, []string{"alpha"}, false)
	if err != nil || len(got) != 2 || got[0].check != &cfg.Checks[0] || len(got[0].inputs) != 1 || got[0].inputs[0][0] != "alpha/safe.txt" {
		t.Fatalf("selected check should plan its own input, unaffected by the excluded gitlink: %v, %v", got, err)
	}
	if got[1].check != &cfg.Checks[2] || len(got[1].inputs) != 1 || got[1].inputs[0][0] != "global.txt" {
		t.Fatalf("the repository-wide check must still be included: %v", got[1])
	}
}
