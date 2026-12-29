package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A and B use distinct Gate homes, as two independent callers can on one
// host. A has already released the compile lane when B asks for the name.
func TestAnotherCheckoutCannotEvictAnActiveTest(t *testing.T) {
	isolateAccountCache(t)
	old, steps, id := held, stepsFile, detachedID
	defer func() { held, stepsFile, detachedID = old, steps, id }()
	detachedID = ""
	open := func(root string) *folderHold {
		t.Helper()
		t.Setenv("GATE_HOME", t.TempDir())
		ensureHome()
		h := holdFolder("build", root, "commit")
		if why := h.enter(); why != "" {
			t.Fatal(why)
		}
		h.compiled = true
		return h
	}
	one, two := t.TempDir(), t.TempDir()
	names := map[string]string{"shared-package": "crates/shared-package"}
	first := open(one)
	homeA := home()
	if why := claimMembers("repo", folderKey(one), names); why != "" {
		t.Fatal(why)
	}
	unit := filepath.Join(buildDir(), "release", "build", "shared-package", "123abc", "out", "retained-test")
	if err := os.MkdirAll(filepath.Dir(unit), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte("retained program"), 0755); err != nil {
		t.Fatal(err)
	}
	peer := open(one)
	homePeer := home()
	defer func() {
		t.Setenv("GATE_HOME", homePeer)
		peer.leave()
	}()
	if why := claimMembers("repo", folderKey(one), names); why != "" {
		t.Fatalf("same checkout was blocked: %s", why)
	}
	second := open(two)
	homeB := home()
	defer second.leave()
	defer func() { t.Setenv("GATE_HOME", homeA); first.leave(); t.Setenv("GATE_HOME", homeB) }()
	if why := claimMembers("repo", folderKey(two), map[string]string{"unrelated": "."}); why != "" {
		t.Fatalf("unrelated compilation blocked: %s", why)
	}
	// A registered package with no shared Cargo units on disk has nothing to evict and must not block another checkout.
	if why := claimMembers("repo", folderKey(one), map[string]string{"empty-stub": "."}); why != "" {
		t.Fatalf("registering empty-stub failed: %s", why)
	}
	if why := claimMembers("repo", folderKey(two), map[string]string{"empty-stub": "."}); why != "" {
		t.Fatalf("empty-stub with no units on disk was falsely blocked: %s", why)
	}
	if why := claimMembers("repo", folderKey(two), names); !strings.Contains(why, "in use") || readText(unit) != "retained program" {
		t.Fatalf("second checkout could take a live test executable: reason %q, file present %v", why, isFile(unit))
	}
	t.Setenv("GATE_HOME", homeA)
	first.leave()
	t.Setenv("GATE_HOME", homeB)
	if why := claimMembers("repo", folderKey(two), names); !strings.Contains(why, "in use") || !isFile(unit) {
		t.Fatalf("one of two users left, live executable at risk: %q", why)
	}
	stale := peer.units.path
	peer.units.release() // an interrupted process leaves the file, without a kernel lock
	peer.units = nil
	if why := claimMembers("repo", folderKey(two), names); why != "" || exists(unit) {
		t.Fatalf("after release: %q, old units still present %v", why, exists(unit))
	}
	if exists(stale) {
		t.Fatal("abandoned ticket survived the next claim")
	}
}
