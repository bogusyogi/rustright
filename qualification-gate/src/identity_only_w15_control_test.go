package main

import (
	"strings"
	"testing"
)

func TestRootIdentityStillRefusesAnUnsupportedGitlink(t *testing.T) {
	r := newRepo(t)
	r.write("ours.txt", "owned bytes\n")
	sha := r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+sha+",vendor/unprovided")
	r.git("commit", "-q", "-m", "gitlink fixture")
	sha = r.git("rev-parse", "HEAD")
	if got, err := objectIDs(r.dir, sha, []string{"."}); got != nil || err == nil || !strings.Contains(err.Error(), "vendor/unprovided is a submodule") {
		t.Fatalf("whole-tree key accepted unprovided files: %v, %v", got, err)
	}
	if got, err := objectIDs(r.dir, sha, []string{"ours.txt"}); err != nil || len(got) != 1 || !strings.HasPrefix(got[0][1], "100644:") {
		t.Fatalf("literal regular-file identity must still succeed: %v, %v", got, err)
	}
}
