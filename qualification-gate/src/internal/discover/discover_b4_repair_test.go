package discover

import (
	"strings"
	"testing"
)

// TestP230 proves an explicit [workspace.x] with a dir and a Cargo.lock gets a lock check, as an automatic Cargo workspace does.
func TestP230(t *testing.T) {
	doc, _, found := run(t, kv(
		"tools/Cargo.toml", pkg,
		"tools/Cargo.lock", "\n",
		"tools/src/lib.rs", "\n",
		".gate.toml", "[workspace.tools]\ndir = \"tools\"\n",
	))
	if !found {
		t.Fatal("the repository is not found")
	}
	lock := false
	for _, id := range checkIDs(doc) {
		lock = lock || strings.HasPrefix(id, "lock-")
	}
	if !lock {
		t.Errorf("checks = %v: no lock check for an explicit workspace with a Cargo.lock", checkIDs(doc))
	}
}
