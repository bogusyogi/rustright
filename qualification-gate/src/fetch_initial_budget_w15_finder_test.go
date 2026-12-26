package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Existing dependency timeout witnesses start inside forEach/fetchWorkspace.
// Exercise the first manifest comparison from the full request as well.
func TestFetchDeadlineBoundsInitialManifestCheck(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "initial manifest scan", true)
}

func TestFetchDeadlineBoundsExplicitCheckoutPin(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "explicit pin", false)
}

func testFetchDeadlineBoundsPrecheck(t *testing.T, phase string, resolved bool) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	fakeBin, notes := t.TempDir(), t.TempDir()
	fetchMarker := filepath.Join(notes, "package-started")
	writeFakeTool(t, fakeBin, "pnpm", "echo called > \""+fetchMarker+"\"\n", "echo called > \""+fetchMarker+"\"\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	real := gitProgram()
	for _, slow := range []bool{false, true} {
		name := either(slow, "stalled", "normal")
		t.Run(name, func(t *testing.T) {
			repo := initFetchRepo(t, map[string]string{
				".gate.toml":     "[workspace.web]\ndir = \".\"\nkind = \"node\"\ntests = [\"node -e 1\"]\n",
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
				"package.json":   "{}\n",
			})
			sha, err := gitLine(repo, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(t.TempDir(), "first-scan")
			t.Setenv("FINDER_FETCH_PRECHECK_TRACE", trace)
			t.Setenv("FINDER_FETCH_PRECHECK_PHASE", phase)
			t.Setenv("FINDER_FETCH_PRECHECK_DELAY", either(slow, "14s", "0s"))
			t.Setenv("FINDER_FETCH_POSTCHECK_GIT", real) // forwards nonintercepted calls to real local Git
			saved := gitProgram
			gitProgram = func() string { return exe }
			t.Cleanup(func() { gitProgram = saved })
			_ = os.Remove(fetchMarker)
			start := time.Now()
			code, doc := captureFetchJSON(t, repo, "--commit", sha, "--workspace", "web", "--timeout", either(slow, "5", "40"))
			if readText(trace) != phase {
				t.Fatalf("must witness %s, got %q", phase, readText(trace))
			}
			called := exists(fetchMarker)
			if slow {
				rows := objs(doc["workspaces"])
				if resolved && (len(rows) != 1 || str(rows[0], "workspace") != "web" || str(rows[0], "status") != "not-run") {
					t.Fatalf("admission timeout must leave the selected workspace not-run: %v", rows)
				}
				if !resolved && (len(rows) != 0 || str(doc, "commit") != "") {
					t.Fatalf("unresolved pin must not claim a commit or selected workspaces: %v", doc)
				}
				if elapsed := time.Since(start); code != exitTimeout || str(doc, "status") != "timeout" || called || elapsed > 10*time.Second {
					t.Fatalf("expected bounded timeout before first fetch: exit=%d doc=%v called=%v elapsed=%s", code, doc, called, elapsed)
				}
			} else if code != exitOK || str(doc, "status") != "pass" || !called {
				t.Fatalf("normal initial scan must reach fake pnpm: exit=%d doc=%v called=%v", code, doc, called)
			}
		})
	}
}
