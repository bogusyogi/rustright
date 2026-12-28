package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The only link is unrelated to the actual staging path: no production
// inputs or writes follow it. An ancestor walk based on spelling probes it
// instead of the real, already-selected workspace.
func TestStagingIgnoresLinksOutsideItsCanonicalWorkspacePath(t *testing.T) {
	for _, spelling := range []string{"nested", "./nested", "nested/"} {
		t.Run(spelling, func(t *testing.T) {
			root, stage := stageDeadlineFixture(t, spelling)
			unrelated := filepath.Join(filepath.Dir(root), "nested")
			if err := os.Symlink(t.TempDir(), unrelated); err != nil {
				t.Skipf("host cannot create a fixture symlink: %v", err)
			}
			if owned, why := stage(func() float64 { return 30 }); !owned || why != "" {
				t.Fatalf("%q should stage irrespective of a link in an unrelated child: owned=%v, %q", spelling, owned, why)
			}
			if got := readText(filepath.Join(root, "producer", "payload")); got != "sealed bytes" {
				t.Fatalf("verified stage bytes = %q", got)
			}
		})
	}
}
