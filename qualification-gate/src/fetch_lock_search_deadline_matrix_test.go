package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFetchBudgetStopsNodeAncestorLockProbes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a directly executable POSIX fake Git; Windows gitRun does not route .cmd shims")
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	t.Setenv("FINDER_GIT_TRACE", trace)
	fake := writeFakeTool(t, dir, "git", `printf '%s\n' "$5" >> "$FINDER_GIT_TRACE"
case "$5" in
  HEAD:child/leaf/pnpm-lock.yaml) sleep 2 ;;
esac
exit 1
`, "")
	saved := gitProgram
	gitProgram = func() string { return fake }
	t.Cleanup(func() { gitProgram = saved })
	ws := &Workspace{ID: "node", Dir: "child/leaf", Kind: "node"}
	reply, code := forEach(dir, "HEAD", "fetch", []*Workspace{ws}, M{"status": "pass"}, now()+1, func(*Workspace, string) (M, int) {
		t.Fatal("no fetch should start after the lock-search budget expired")
		return nil, exitFailed
	})
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	probes := strings.Fields(string(raw))
	if code != exitTimeout || len(probes) != 1 || probes[0] != "HEAD:child/leaf/pnpm-lock.yaml" {
		t.Fatalf("expected timeout with no new Git probe after budget expiry; exit=%d reply=%v probes=%v", code, reply, probes)
	}
}

// A fetch timeout limits an already-started Git probe, not just the decision
// whether to start another probe. The fake Git does no work besides waiting
// eight seconds after writing a witness, so restarting or skipping Git cannot
// make the assertion green.
func TestFetchDeadlineBoundsInFlightNodeLockProbe(t *testing.T) {
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	t.Setenv("FINDER_GIT_TRACE", trace)
	fake, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	saved := gitProgram
	gitProgram = func() string { return fake }
	t.Cleanup(func() { gitProgram = saved })
	ws := &Workspace{ID: "node", Dir: "child/leaf", Kind: "node"}
	started := time.Now()
	_, code := forEach(dir, "HEAD", "fetch", []*Workspace{ws}, M{"status": "pass"}, now()+2, func(*Workspace, string) (M, int) {
		t.Fatal("no fetch should start after the lock-search budget expired")
		return nil, exitFailed
	})
	if probes := strings.Fields(readText(trace)); len(probes) != 1 || probes[0] != "HEAD:child/leaf/pnpm-lock.yaml" {
		t.Fatalf("the test must witness starting exactly one probe, got %q", probes)
	}
	if elapsed := time.Since(started); code != exitTimeout || elapsed > 5*time.Second {
		t.Fatalf("an in-flight lock probe must stop inside the 2s deadline (+3s for scheduling); exit=%d, took %v", code, elapsed)
	}
}
