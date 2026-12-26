package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Compare allocation cost with a single full inventory pass. Warming Git's
// immutable answer cache ensures this measures repeated parsing, not processes.
func TestObjectIDsReuseParsedCommitInventory(t *testing.T) {
	r := newRepo(t)
	r.write("requested/ok.txt", "with an exact file identity")
	for i := range 128 {
		r.write(filepath.ToSlash(filepath.Join("outside", strconv.Itoa(i), "file.txt")), "same blob")
	}
	base := r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+base+",outside/vendor")
	r.git("commit", "-q", "-m", "nested external checkout")
	sha := r.git("rev-parse", "HEAD")
	reads := []string{"requested/ok.txt", "requested/absent.txt"}
	ids, err := objectIDs(r.dir, sha, reads)
	if err != nil || len(ids) != 2 || !strings.HasPrefix(ids[0][1], "100644:") || ids[1][1] != "absent" {
		t.Fatalf("scoped path identities: %v, %v", ids, err)
	}
	if _, err := objectIDs(r.dir, sha, []string{"outside"}); err == nil || !strings.Contains(err.Error(), "outside/vendor is a submodule") {
		t.Fatalf("an in-scope submodule must still fail closed: %v", err)
	}
	single := testing.AllocsPerRun(3, func() {
		if _, err := lsFiles(r.dir, sha, reads); err != nil {
			t.Fatalf("baseline inventory: %v", err)
		}
	})
	identities := testing.AllocsPerRun(3, func() {
		if _, err := objectIDs(r.dir, sha, reads); err != nil {
			t.Fatalf("identities: %v", err)
		}
	})
	if identities > single+single/2 {
		t.Fatalf("cache identity planning allocates as if it parsed the inventory twice: %.0f compared with %.0f for one validated inventory", identities, single)
	}
}
