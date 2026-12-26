package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPnpmFetchDoesNotShareADirectoryAcrossDistinctLocks(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := copyFile(exe, filepath.Join(bin, "pnpm"+exeSuffix)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo := initFetchRepo(t, map[string]string{"a/b/pnpm-lock.yaml": "one", "a-b/pnpm-lock.yaml": "two"})
	sha, err := gitLine(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "pnpm-calls")
	env := stepEnv(nil).with("FINDER_PNPM_CWD_TRACE", trace)
	for _, part := range [][2]string{{"one", "a/b"}, {"one-alias", "a/b"}, {"two", "a-b"}} {
		ws := &Workspace{ID: part[0], Dir: part[1], Kind: "node"}
		if row, code := fetchWorkspace(repo, sha, "synthetic", "one-request", ws, env, now()+30, part[1]+"/pnpm-lock.yaml"); code != exitOK || str(row, "status") != "pass" {
			t.Fatalf("must execute fake pnpm with the selected committed bytes: %d %v", code, row)
		}
	}
	rows := splitLines(readText(trace))
	if len(rows) != 3 {
		t.Fatalf("must witness all three pnpm working directories: %v", rows)
	}
	a, one, _ := strings.Cut(rows[0], "\t")
	b, alias, _ := strings.Cut(rows[1], "\t")
	c, two, _ := strings.Cut(rows[2], "\t")
	if a != "one" || b != "one" || c != "two" || one == "" || one != alias || two == "" || one == two {
		t.Fatalf("only aliases of the same selected lock may share a working directory: %v", rows)
	}
}
