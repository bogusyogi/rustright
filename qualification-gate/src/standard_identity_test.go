package main

import "testing"

func TestStandardPassIsBoundToTheAdmittedRepository(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := gitLine(repo, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-q")
	run("-c", "user.name=test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "same tree")
	sha := run("rev-parse", "HEAD")
	key := func() string {
		t.Helper()
		cfg := &Config{repo: repo, sha: sha, Checks: []Check{{ID: "standard", Standard: true, Reads: []string{"."}}}}
		items, err := planChecks(repo, sha, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return items[0].key
	}
	run("config", "remote.origin.url", "https://github.com/example/managed.git")
	run("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	got := key()
	// The CLI sees Git's physical top level. A queued job may name
	// that same checkout via /var on macOS or an 8.3 path on Windows.
	root := repo
	repo += "/."
	if key() != got {
		t.Fatal("another spelling of the same checkout lost its standard pass")
	}
	repo = root
	if got != key() {
		t.Fatal("unchanged repository lost its standard pass")
	}
	run("config", "remote.origin.url", "https://github.com/example/unknown.git")
	if got == key() {
		t.Error("another origin reused admission for the same tree")
	}
	run("config", "remote.origin.url", "https://github.com/example/managed.git")
	run("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/other")
	if got == key() {
		t.Error("changed default branch reused admission for the same tree")
	}
}
