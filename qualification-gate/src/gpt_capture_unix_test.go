//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A probe's timeout owns its descendants too. A child that inherits stdout can
// otherwise keep Wait blocked and perform effects after the timeout.
func TestCaptureTimeoutEndsDescendants(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child-ran")
	start := time.Now()
	_, _, ok := capture(shellCommand("(sleep 1; printf escaped > "+shellQuote(marker)+") & wait"), 100*time.Millisecond)
	if ok || time.Since(start) > 800*time.Millisecond {
		t.Errorf("probe did not time out promptly: ok=%v elapsed=%v", ok, time.Since(start))
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("probe descendant survived timeout: %v", err)
	}
}

// Input names are literal repository paths, including names Git otherwise
// interprets as pathspec magic.
func TestInputPathspecIsLiteral(t *testing.T) {
	r := newRepo(t)
	name := ":(exclude)critical"
	r.write(name, "first")
	sha := r.commit()
	for _, read := range []func(string, string, []string) ([][2]string, error){objectIDs, lsFiles} {
		got, err := read(r.dir, sha, []string{name})
		if err != nil || len(got) != 1 || got[0][0] != name || got[0][1] == "absent" {
			t.Fatalf("literal input %q: %v, %v", name, got, err)
		}
	}
}
