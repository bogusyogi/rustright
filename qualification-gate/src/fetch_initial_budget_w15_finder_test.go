package main

import (
	"bytes"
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

func TestFetchDeadlineBoundsRepositoryDiscovery(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "repository discovery", false)
}

func TestFetchDeadlineBoundsExplicitCheckoutPin(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "explicit pin", false)
}

func TestFetchDeadlineBoundsDefaultDiskFingerprint(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "disk fingerprint", false)
}

func TestFetchDeadlineBoundsCommittedPlanBlobRead(t *testing.T) {
	testFetchDeadlineBoundsPrecheck(t, "plan blobs", false)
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
				".gate.toml":     "# " + phase + " " + name + " " + t.TempDir() + "\n[workspace.web]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"package.json\"]\ntests = [\"node -e 1\"]\n",
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
				"package.json":   "{}\n",
			})
			sha, err := gitLine(repo, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			args := []string{repo, "--workspace", "web", "--timeout", either(slow, "5", "40")}
			if phase == "disk fingerprint" {
				if err := os.WriteFile(filepath.Join(repo, "uncommitted-source.txt"), []byte("dirty checkout, unchanged dependency files"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				args = append(args, "--commit", sha)
			}
			index := filepath.Join(repo, ".git", "index")
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			stat, err := os.Stat(index)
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
			code, doc := captureFetchJSON(t, args...)
			elapsed := time.Since(start)
			if after, err := os.ReadFile(index); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("dependency admission must not write the caller's Git index: %v", err)
			}
			if after, err := os.Stat(index); err != nil || !after.ModTime().Equal(stat.ModTime()) || !os.SameFile(stat, after) {
				t.Fatalf("dependency admission must not replace or refresh the caller's Git index: %v", err)
			}
			if readText(trace) != phase {
				t.Fatalf("must witness %s, got %q", phase, readText(trace))
			}
			called := exists(fetchMarker)
			if slow {
				rows := objs(doc["workspaces"])
				if resolved && (len(rows) != 1 || str(rows[0], "workspace") != "web" || str(rows[0], "status") != "not-run") {
					t.Fatalf("admission timeout must leave the selected workspace not-run: %v", rows)
				}
				if !resolved && (len(rows) != 0 || phase != "plan blobs" && str(doc, "commit") != "") {
					t.Fatalf("unfinished admission must not claim unresolved evidence: %v", doc)
				}
				if code != exitTimeout || str(doc, "status") != "timeout" || called || elapsed > 10*time.Second {
					t.Fatalf("expected bounded timeout before first fetch: exit=%d doc=%v called=%v elapsed=%s", code, doc, called, elapsed)
				}
			} else if code != exitOK || str(doc, "status") != "pass" || !called {
				t.Fatalf("normal initial scan must reach fake pnpm: exit=%d doc=%v called=%v", code, doc, called)
			} else if phase == "disk fingerprint" && (str(doc, "commit") == "" || str(doc, "commit") == sha) {
				t.Fatalf("fast control must fetch from the dirty disk tree, not substitute HEAD: %v", doc)
			}
		})
	}
}
