package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLockSkipsNodeWithoutSearchingForCommittedPnpmLock(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := initFetchRepo(t, map[string]string{
		"pnpm-lock.yaml":          "root lock\n",
		"packages/a/package.json": "{}\n",
		".gate.toml":              "[workspace.node]\ndir = \"packages/a\"\nkind = \"node\"\ntests = [\"node -e 1\"]\n",
	})
	trace := filepath.ToSlash(filepath.Join(t.TempDir(), "git-trace"))
	t.Setenv("GIT_TRACE", trace)
	if _, err := gitRun(repo, nil, "", "cat-file", "-e", "HEAD:packages/a/package.json"); err != nil ||
		!strings.Contains(readText(trace), "HEAD:packages/a/package.json") {
		t.Fatalf("git trace control: error=%v trace=%q", err, readText(trace))
	}
	reply, code := execDependency(repo, "", "lock", []string{"node"}, true, 30)
	rows := objs(reply["workspaces"])
	if code != exitOK || len(rows) != 1 || str(rows[0], "status") != "skipped" ||
		str(rows[0], "reason") != "node workspace uses no Cargo.lock" {
		t.Fatalf("expected normal Cargo-only lock result: exit=%d reply=%v", code, reply)
	}
	for _, line := range splitLines(readText(trace)) {
		if strings.Contains(line, "cat-file -e") && strings.Contains(line, "pnpm-lock.yaml") {
			t.Errorf("Cargo-only lock refresh probed an irrelevant committed pnpm lock: %s", line)
		}
	}
}
