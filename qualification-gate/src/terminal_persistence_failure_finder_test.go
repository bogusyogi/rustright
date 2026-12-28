package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The actual terminal writer cannot replace a nonempty fixture directory
// with its atomic temp file. No child or signal is involved.
func TestForegroundSuccessRequiresItsTerminalReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		broken bool
	}{
		{"storage denied after pass", exitOK, true},
		{"storage denied after failure", exitFailed, true},
		{"ordinary terminal receipt", exitOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "fixture-terminal-persistence"
			path := detachFile(id)
			previous := held
			held = &folderHold{known: true, rec: M{"run_id": id}}
			t.Cleanup(func() { held = previous })
			const evidence = "prior filesystem entry"
			if tc.broken {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "prior"), []byte(evidence), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code := ended(tc.code)
			if tc.broken {
				if code != either(tc.code == exitOK, exitDown, tc.code) || readText(filepath.Join(path, "prior")) != evidence {
					t.Fatalf("missing terminal write reported success or damaged prior evidence: exit=%d", code)
				}
			} else if rec := readJSON(path); code != exitOK || rec["run_id"] != id || rec["state"] != "pass" {
				t.Fatalf("normal terminal receipt was not published: exit=%d receipt=%v", code, rec)
			}
		})
	}
}
