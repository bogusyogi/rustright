package main

import (
	"strings"
	"testing"
)

func TestPreflightStillRefusesGitlinksReadByAnAdmittedCheck(t *testing.T) {
	r := newRepo(t)
	r.write("safe.txt", "legitimate input\n")
	base := r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+base+",beta/vendor")
	r.git("commit", "-q", "-m", "an admitted check has a gitlink")
	sha := r.git("rev-parse", "HEAD")
	cfg := &Config{Checks: []Check{
		{ID: "read-alpha", Workspace: "alpha", Cmd: "echo alpha", Reads: []string{"safe.txt"}},
		{ID: "read-beta", Workspace: "beta", Cmd: "echo beta", Reads: []string{"beta"}},
	}}
	for _, named := range [][]string{nil, {"beta"}} {
		if got, err := planChecks(r.dir, sha, cfg, named, false); got != nil || err == nil || !strings.Contains(err.Error(), "beta/vendor is a submodule") {
			t.Fatalf("scope %v accepted a check whose inputs include a gitlink: %v, %v", named, got, err)
		}
	}
	cfg.Checks[1].Workspace = "" // global even during named alpha preflight
	if got, err := planChecks(r.dir, sha, cfg, []string{"alpha"}, false); got != nil || err == nil || !strings.Contains(err.Error(), "beta/vendor is a submodule") {
		t.Fatalf("named preflight ignored a required repository-wide check: %v, %v", got, err)
	}
}
