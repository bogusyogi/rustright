package main

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// A test binary started as "objects-for-c <repo> <sha>" asks objectIDs for 200 sets of paths in a process of its own, where git is first
// looked up on the PATH that the test set (the P109 pattern).
func init() {
	if len(os.Args) == 4 && os.Args[1] == "objects-for-c" {
		for i := 0; i < 200; i++ {
			if _, err := objectIDs(os.Args[2], os.Args[3], []string{fmt.Sprintf("d%c/f.txt", rune('a'+i%20)), "."}); err != nil {
				fmt.Println("objects:", err)
				os.Exit(1)
			}
		}
		os.Exit(0)
	}
}

// TestCommitListingIsReadOnceC proves one commit's listing is read once in a process, and a new commit is read as its own:
// the same map comes back for the same commit, and the file's id differs for the commit that changed it.
func TestCommitListingIsReadOnceC(t *testing.T) {
	r := newRepo(t)
	r.write("a.txt", "one\n")
	first := r.commit()
	r.write("a.txt", "two\n")
	second := r.commit()
	one, err := commitEntries(r.dir, first)
	if err != nil {
		t.Fatal(err)
	}
	again, err := commitEntries(r.dir, first)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.ValueOf(one).Pointer() != reflect.ValueOf(again).Pointer() {
		t.Errorf("the listing of one commit was parsed again for a second caller")
	}
	changed, err := commitEntries(r.dir, second)
	if err != nil {
		t.Fatal(err)
	}
	if one["a.txt"][1] == changed["a.txt"][1] || changed["a.txt"][1] == "" {
		t.Errorf("a changed commit is answered from the old one: %v and %v", one["a.txt"], changed["a.txt"])
	}
}

// TestSubmoduleStillRefusedC proves a submodule under a path that an id is asked for is still refused, and a path beside it is not.
func TestSubmoduleStillRefusedC(t *testing.T) {
	r := newRepo(t)
	r.write("a.txt", "one\n")
	r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub")
	r.git("commit", "-q", "-m", "a submodule")
	sha := r.git("rev-parse", "HEAD")
	if _, err := objectIDs(r.dir, sha, []string{"sub"}); err == nil || !strings.Contains(err.Error(), "submodule") {
		t.Errorf("a submodule was not refused: %v", err)
	}
	if _, err := objectIDs(r.dir, sha, []string{"."}); err == nil {
		t.Errorf("a submodule under the root was not refused")
	}
	if ids, err := objectIDs(r.dir, sha, []string{"a.txt"}); err != nil || len(ids) != 1 {
		t.Errorf("a file beside the submodule was refused: %v", err)
	}
}

// TestObjectIDsAreGitsOwnIdsC proves the ids a key is made of are git's own: a blob's mode and id, a folder's and the root's tree id,
// and absent for a path that does not exist. A key built on them is the same as before.
func TestObjectIDsAreGitsOwnIdsC(t *testing.T) {
	r := newRepo(t)
	r.write("a.txt", "one\n")
	r.write("dir/b.txt", "two\n")
	sha := r.commit()
	ids, err := objectIDs(r.dir, sha, []string{"a.txt", "dir", ".", "missing.txt"})
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{
		{"a.txt", "100644:" + r.git("rev-parse", sha+":a.txt")},
		{"dir", r.git("rev-parse", sha+":dir")},
		{".", r.git("rev-parse", sha+"^{tree}")},
		{"missing.txt", "absent"},
	}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Errorf("objectIDs = %v, want %v", ids, want)
	}
}
