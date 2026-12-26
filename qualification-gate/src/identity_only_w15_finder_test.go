package main

import (
	"strconv"
	"testing"
)

func TestRootIdentityDoesNotMaterializeEveryBlob(t *testing.T) {
	r := newRepo(t)
	for i := range 96 {
		r.write("files/"+strconv.Itoa(i)+".txt", "fixture blob\n")
	}
	sha := r.commit()
	tree := r.git("rev-parse", sha+"^{tree}")
	reads := []string{"."}
	listing := testing.AllocsPerRun(3, func() {
		got, err := lsFiles(r.dir, sha, reads)
		if err != nil || len(got) != 96 {
			t.Fatalf("listing fixture: %v (%d)", err, len(got))
		}
	})
	identity := testing.AllocsPerRun(3, func() {
		got, err := objectIDs(r.dir, sha, reads)
		if err != nil || len(got) != 1 || got[0] != [2]string{".", tree} {
			t.Fatalf("wrong identity for the real commit tree: %v, %v", got, err)
		}
	})
	if listing-identity < 64 {
		t.Fatalf("identity lookup still allocates a discarded expanded file list: listing %.0f, identity %.0f", listing, identity)
	}
}
