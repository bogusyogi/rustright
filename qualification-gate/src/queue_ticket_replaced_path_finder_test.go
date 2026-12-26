//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A native Unix lock follows the open file, not a subsequently reused
// pathname. Releasing that lock must not unlink the replacement ticket.
func TestLeavingQueueDoesNotRemoveAReplacementTicket(t *testing.T) {
	for _, replacement := range []string{"original", "regular file", "alias to original"} {
		t.Run(replacement, func(t *testing.T) {
			lane := &OsLock{path: filepath.Join(t.TempDir(), "fixture-lane")}
			queue := lane.path + ".queue"
			_, leave := lane.inTurn("fixture compile")
			defer leave()
			entries, err := os.ReadDir(queue)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected a single acquired ticket: entries=%v err=%v", entries, err)
			}
			path := filepath.Join(queue, entries[0].Name())
			if replacement == "original" {
				leave()
				if isFile(path) {
					t.Fatal("normal leave did not remove the original inactive ticket")
				}
				return
			}
			if err := os.Rename(path, path+".displaced"); err != nil {
				t.Fatal(err)
			}
			if replacement == "alias to original" {
				if err := os.Symlink(path+".displaced", path); err != nil {
					t.Fatal(err)
				}
				leave()
				if at, err := os.Readlink(path); err != nil || at != path+".displaced" {
					t.Fatalf("leaving unlinked or altered an alias to the original ticket: %q %v", at, err)
				}
				return
			}
			const sentinel = "unrelated replacement ticket"
			if err := os.WriteFile(path, []byte(sentinel), 0o600); err != nil {
				t.Fatal(err)
			}
			leave()
			if readText(path) != sentinel {
				t.Fatal("leaving removed a different file at the reused ticket path")
			}
		})
	}
}
