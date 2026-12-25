package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFetchSharesTauriLockAcrossBothConfiguredPaths(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{
		"desk/src-tauri/Cargo.toml": "[package]\nname = \"desk\"\nversion = \"0.1.0\"\n",
		"desk/src-tauri/Cargo.lock": "version = 4\n",
		"other/Cargo.toml":          "[package]\nname = \"other\"\nversion = \"0.1.0\"\n",
		"other/Cargo.lock":          "version = 4\n",
	})
	selected := []*Workspace{
		{ID: "wrapper", Dir: "desk", Kind: "cargo"},
		{ID: "native", Dir: "desk/src-tauri", Kind: "cargo"},
		{ID: "other", Dir: "other", Kind: "cargo"},
	}
	wrapper, native := cargoManifest(repo, selected[0].Dir), cargoManifest(repo, selected[1].Dir)
	if wrapper == "" || wrapper != native || !isFile(filepath.Join(filepath.Dir(wrapper), "Cargo.lock")) {
		t.Fatalf("fixture must resolve the same real manifest and lock for both paths: %q, %q", wrapper, native)
	}
	var calls []string
	reply, code := forEach(repo, "HEAD", "fetch", selected, M{"status": "pass"}, now()+30, func(ws *Workspace, _ string) (M, int) {
		calls = append(calls, ws.ID)
		return M{"workspace": ws.ID, "status": "pass"}, exitOK
	})
	rows := objs(reply["workspaces"])
	if code != exitOK || len(rows) != 3 || !slices.Equal(calls, []string{"wrapper", "other"}) ||
		str(rows[1], "status") != "skipped" || !strings.Contains(str(rows[1], "reason"), "desk/src-tauri/Cargo.lock") {
		t.Fatalf("two configured paths to one physical Cargo lock must share its successful fetch, not the distinct other lock: exit=%d calls=%v rows=%v", code, calls, rows)
	}
}

func TestFetchCannotCallFailedGitLockLookupMissing(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{"pnpm-lock.yaml": "committed lock\n"})
	missing := initFetchRepo(t, map[string]string{"package.json": "{}\n"})
	selected := []*Workspace{{ID: "web", Dir: ".", Kind: "node"}}
	original := gitProgram
	t.Cleanup(func() { gitProgram = original })
	run := func(repo string) (M, int) {
		return forEach(repo, "HEAD", "fetch", selected, M{"status": "pass"}, now()+30, func(ws *Workspace, lock string) (M, int) {
			if lock == "" {
				// This path returns the real no-lock classification without IO.
				return fetchWorkspace(repo, "HEAD", "fixture", "finder", ws, Env{}, now(), lock)
			}
			return M{"workspace": ws.ID, "status": "pass", "lock": lock}, exitOK
		})
	}
	// Prove the same path resolves the committed lock when Git works.
	// No package manager runs in either case.
	control, code := run(repo)
	if code != exitOK || len(objs(control["workspaces"])) != 1 || str(objs(control["workspaces"])[0], "lock") != "pnpm-lock.yaml" {
		t.Fatalf("control: committed lock should be found: exit=%d reply=%v", code, control)
	}
	control, code = run(missing)
	if rows := objs(control["workspaces"]); code != exitOK || len(rows) != 1 || str(rows[0], "status") != "skipped" || !strings.Contains(str(rows[0], "reason"), "no pnpm-lock.yaml") {
		t.Fatalf("control: genuinely absent lock should remain a skip: exit=%d reply=%v", code, control)
	}
	fake, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("FINDER_GIT_TRACE", trace)
	t.Setenv("FINDER_GIT_LOOKUP_ERROR", "fatal: cannot read fixture object database")
	gitProgram = func() string { return fake }
	reply, code := run(repo)
	rows := objs(reply["workspaces"])
	if strings.TrimSpace(readText(trace)) != "HEAD:pnpm-lock.yaml" {
		t.Fatalf("fixture did not witness the failed Git query: %q", readText(trace))
	}
	if code != exitFailed || str(reply, "status") != "fail" || len(rows) != 1 || str(rows[0], "status") != "fail" ||
		!strings.Contains(str(rows[0], "tail"), "cannot read fixture object database") {
		t.Fatalf("a witnessed Git read error is an ordinary failure with its cause, not a skip or timeout: exit=%d reply=%v", code, reply)
	}
}
