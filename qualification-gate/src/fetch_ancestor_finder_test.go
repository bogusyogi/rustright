package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFetchReusesCommonLockAncestryWithinRequest(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{
		"pnpm-lock.yaml":            "root lock\n",
		"packages/a/package.json":   "{}\n",
		"packages/b/package.json":   "{}\n",
		"nested/pnpm-lock.yaml":     "nested lock\n",
		"nested/child/package.json": "{}\n",
	})
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", filepath.ToSlash(trace))
	if _, err := gitRun(repo, nil, "", "cat-file", "-e", "HEAD:packages/a/package.json"); err != nil ||
		!strings.Contains(readText(trace), "HEAD:packages/a/package.json") {
		t.Fatalf("git trace control: error=%v trace=%q", err, readText(trace))
	}
	selected := []*Workspace{
		{ID: "a", Dir: "packages/a", Kind: "node"},
		{ID: "nested", Dir: "nested/child", Kind: "node"},
		{ID: "b", Dir: "packages/b", Kind: "node"},
	}
	var locks []string
	reply, code := forEach(repo, "HEAD", "fetch", selected, M{"status": "pass"}, now()+60, func(ws *Workspace, lock string) (M, int) {
		locks = append(locks, lock)
		return M{"workspace": ws.ID, "kind": ws.Kind, "status": "pass"}, exitOK
	})
	rows := objs(reply["workspaces"])
	if code != exitOK || len(rows) != 3 || str(rows[0], "status") != "pass" ||
		str(rows[1], "status") != "pass" || str(rows[2], "status") != "skipped" ||
		!slices.Equal(locks, []string{"pnpm-lock.yaml", "nested/pnpm-lock.yaml"}) {
		t.Fatalf("distinct nested lock must still be fetched separately: exit=%d rows=%v locks=%v", code, rows, locks)
	}

	log := readText(trace)
	for _, probe := range []string{"HEAD:packages/a/pnpm-lock.yaml", "HEAD:packages/b/pnpm-lock.yaml",
		"HEAD:packages/pnpm-lock.yaml", "HEAD:pnpm-lock.yaml", "HEAD:nested/pnpm-lock.yaml"} {
		if count := strings.Count(log, probe); count > 1 {
			t.Errorf("immutable lock probe %q ran %d times in one request", probe, count)
		}
	}
}
