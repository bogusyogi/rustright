package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A named build asks many times for the same tree. Re-decoding every
// repository path for every workspace consumed more than the lookup itself.
func TestRepeatedCommitInventory(t *testing.T) {
	r := newRepo(t)
	blob := r.git("hash-object", "-w", "--stdin")
	var index strings.Builder
	const files = 4096
	for i := range files {
		fmt.Fprintf(&index, "100644 %s\tcrate-%03d/file-%04d.rs\n", blob, i%94, i)
	}
	if _, err := gitRun(r.dir, nil, index.String(), "update-index", "--index-info"); err != nil {
		t.Fatal(err)
	}
	r.git("commit", "-qm", "many tracked sources")
	sha := r.git("rev-parse", "HEAD")
	check := func() {
		entries, err := commitEntries(r.dir, sha)
		if err != nil || len(entries) != files+94 || entries["crate-000/file-0000.rs"][1] != blob {
			t.Fatalf("lost tracked inputs: %d entries, error %v", len(entries), err)
		}
	}
	check()
	count := testing.AllocsPerRun(4, check)
	for _, n := range []int{1, 19, 94} {
		start := time.Now()
		for range n {
			check()
		}
		t.Logf("inventory lookups=%d paths=%d elapsed_us=%d allocations_per_lookup=%.0f", n, files+94, time.Since(start).Microseconds(), count)
	}
	// A decoded map per call allocates at least once per file. The warm
	// path can afford a small number of Git lookup and argument allocations.
	if count > 100 {
		t.Errorf("cached inventory allocated %.0f times per call", count)
	}
	if _, err := commitEntries(r.dir, sha, now()-1); err == nil {
		t.Fatal("cached inventory ignored expired deadline")
	}
	if _, err := commitEntries(r.dir, "HEAD"); err != nil {
		t.Fatal(err)
	}
	r.write("different.txt", "new")
	r.git("add", "different.txt")
	r.git("commit", "-qm", "advance branch")
	next, err := commitEntries(r.dir, "HEAD")
	if err != nil || next["different.txt"][0] != "blob" {
		t.Fatalf("cached stale HEAD: %v", err)
	}
	check()
}

// Filtering the manifest list must retain deterministic selection of the
// app's own deployment target, and must ignore fixture applications.
func TestCommitDeploymentTarget(t *testing.T) {
	r := newRepo(t)
	put := func(name, target string) {
		r.write(name, fmt.Sprintf(`{"bundle":{"macOS":{"minimumSystemVersion":"%s"}}}`, target))
	}
	put("alpha/tauri.conf.json", "11.0")
	put("beta/tauri.conf.json", "12.0")
	put("beta/tauri.macos.conf.json", "13.0")
	put("aaa/fixtures/tauri.conf.json", "14.0")
	sha := r.commit()
	for dir, want := range map[string]string{".": "11.0", "alpha": "11.0", "beta": "13.0"} {
		if got := minimumMacOS(r.dir, sha, dir); got != want {
			t.Errorf("%s target %q want %q", dir, got, want)
		}
	}
}
