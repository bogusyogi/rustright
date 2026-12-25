package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The members are read from the commit's manifests as text, below the workspace's folder, and a name two manifests
// give is left out.
func TestMembersAreReadFromTheCommitsManifests(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n")
	r.write("crates/app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n")
	r.write("crates/lib/Cargo.toml", "[package]\nname = \"lib_a\"\nversion = \"0.1.0\"\n")
	r.write("fixtures/lib/Cargo.toml", "[package]\nname = \"lib_a\"\nversion = \"0.1.0\"\n")
	r.write("tools/Cargo.toml", "[package]\nname = \"tools\"\nversion = \"0.1.0\"\n")
	sha := r.commit()
	got := packageMembers(r.dir, sha, &Workspace{Dir: "."})
	if len(got) != 2 || got["app"] != "crates/app" || got["tools"] != "tools" {
		t.Fatalf("members of the whole repository: %v", got)
	}
	if got := packageMembers(r.dir, sha, &Workspace{Dir: "crates"}); len(got) != 2 || got["lib_a"] != "crates/lib" {
		t.Fatalf("members below crates: %v", got)
	}
	// A build asks before each of its steps, so the manifests of one set of files are read once; other files are read anew.
	r.write("tools/Cargo.toml", "[package]\nname = \"renamed\"\nversion = \"0.1.0\"\n")
	next := r.commit()
	if err := os.Rename(filepath.Join(r.dir, ".git", "objects"), filepath.Join(r.dir, ".git", "away")); err != nil {
		t.Fatal(err)
	}
	if got := packageMembers(r.dir, sha, &Workspace{Dir: "."}); got["tools"] != "tools" {
		t.Errorf("the manifests were read a second time: %v", got)
	}
	if err := os.Rename(filepath.Join(r.dir, ".git", "away"), filepath.Join(r.dir, ".git", "objects")); err != nil {
		t.Fatal(err)
	}
	if got := packageMembers(r.dir, next, &Workspace{Dir: "."}); got["renamed"] != "tools" || got["tools"] != "" {
		t.Errorf("other files were answered from the first: %v", got)
	}
}

// A package moved to another checkout has its units taken out once; another package's, and the same checkout again, are left.
func TestMembersReassignWipesOnceInTheRegistry(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	unit := func(name, hash string) string {
		dir := filepath.Join(buildDir(), "release", "build", name, hash)
		_ = os.MkdirAll(dir, 0o755)
		return dir
	}
	app, other := unit("app", "0123abcd"), unit("serde", "4567ef01")
	if why := claimMembers("key-one", "folder", map[string]string{"app": "."}); why != "" || !exists(app) {
		t.Fatalf("the first claim: %q", why)
	}
	if why := claimMembers("key-one", "folder", map[string]string{"app": "."}); why != "" || !exists(app) {
		t.Fatalf("the same checkout again: %q", why)
	}
	if why := claimMembers("key-two", "folder", map[string]string{"app": "."}); why != "" || exists(app) || !exists(other) {
		t.Fatalf("a second checkout: %q; app units kept %v, serde units kept %v", why, exists(app), exists(other))
	}
	again := unit("app", "89abcdef")
	if why := claimMembers("key-two", "folder", map[string]string{"app": "."}); why != "" || !exists(again) {
		t.Fatalf("the new owner's claim wiped again: %q", why)
	}
	if got, _ := readJSON(membersFile())["app"].(map[string]any); got["repo_key"] != "key-two" || got["rel_dir"] != "." {
		t.Fatalf("the registry: %v", readJSON(membersFile()))
	}
}
