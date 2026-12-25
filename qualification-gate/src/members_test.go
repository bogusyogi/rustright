package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

// A part tested beside the compiles of others loses none of its time to what those wait in line (the review of 0.6.37): its deadline was set
// before they waited. What it waited itself is in its deadline already.
func TestTimeInLineOfOtherPartsIsNotATestsTime(t *testing.T) {
	ws, before := &Workspace{TimeoutS: 3600}, inLine.Load()
	defer func() { inLine.Store(before); inLineSince.Store(0) }()
	job := M{"deadline": now() + 10, "in_line": inLineS()}
	near := func(what string, want float64) {
		if got := capFor(job, ws); got < want-2 || got > want+2 {
			t.Errorf("%s: %.0f s are left, not %.0f", what, got, want)
		}
	}
	near("nobody waited", 10)
	inLine.Add(int64(100 * time.Second))
	near("another part waited 100 s", 110)
	inLineSince.Store(time.Now().Add(-50 * time.Second).UnixNano())
	near("and one waits since 50 s", 160)
	delete(job, "in_line")
	near("a part that is compiled goes by its deadline alone", 10)
}

// A list of packages that cannot be read was taken for an empty one: every other package lost its folder, and what an older copy had built passed as built from this one.
func TestAListOfPackagesThatCannotBeReadIsNoEmptyOne(t *testing.T) {
	isolateAccountCache(t)
	unit := func(name string) string {
		at := filepath.Join(buildDir(), "release", "build", name, "0123456789abcdef")
		if err := os.MkdirAll(filepath.Join(at, "fingerprint"), 0o755); err != nil {
			t.Fatal(err)
		}
		return at
	}
	app, lib, other := unit("app"), unit("lib"), unit("other")
	if err := writeBytes(membersFile(), []byte(`{"app": {"repo_key": "k", "rel_d`)); err != nil {
		t.Fatal(err)
	}
	if why := claimMembers("k", "folder", map[string]string{"app": "."}); why != "" || exists(app) || !exists(lib) {
		t.Fatalf("the first claim after it: %q, app's units there: %v, lib's: %v", why, exists(app), exists(lib))
	}
	app = unit("app")
	if why := claimMembers("k", "folder", map[string]string{"app": ".", "lib": "lib"}); why != "" || !exists(app) || exists(lib) || !exists(other) {
		t.Fatalf("the next claim: %q, app %v, lib %v, other %v", why, exists(app), exists(lib), exists(other))
	}
}
