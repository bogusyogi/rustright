package main

import "testing"

// A read of multiple upgraded workspaces must not run the repository standard
// once per member. Exercise the real reader with a Cargo-only finding first.
func TestStoredUpgradeSharesScanButNotVerdict(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := stdApp(t)
	r.add("app/Cargo.lock", "\n[[package]]\nname = \"removed_member\"\nversion = \"0.1.0\"\ndependencies = [\n \"serde\",\n]\n")
	sha := r.commit()
	r.git("update-ref", "refs/remotes/origin/main", sha)
	scans := 0
	read := func(repo, rev string) ([]string, error) {
		scans++
		return standardCommitReadOnly(repo, rev)
	}
	check := storedStandardCheck(r.dir, sha, read)
	for range 39 {
		if !check(true) || check(false) {
			t.Fatal("non-Cargo filtering leaked across workspaces")
		}
	}
	if scans != 1 {
		t.Fatalf("one unchanged admission read ran the repository standard %d times", scans)
	}
	r.write("later.md", "move the trunk\n")
	r.git("update-ref", "refs/remotes/origin/main", r.commit())
	if check(false) || scans != 2 {
		t.Fatalf("moved trunk did not force another read: %d", scans)
	}
	if storedStandardCheck(r.dir, sha, read)(false) || scans != 3 {
		t.Fatal("a separate receipt read inherited the earlier answer")
	}
	if exists(p("cache", "standard-rs.json")) {
		t.Fatal("read-only verification populated the build cache")
	}
}
