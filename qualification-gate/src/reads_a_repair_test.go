package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The layout these tests write was read from a workspace's folders on Adrian's Mac by the lead (26 December 2026); the Cargo version was not
// recorded with that reading. A finished program or library has one <name>.d beside it in <target>/<profile>/ or <target>/<triple>/<profile>/,
// and the shared build folder keeps build-script output under [<triple>/]release/build/<pkg>/<16 hex>/out/<name>-<hash>.d. There is no
// deps/ folder in any of them. An earlier version of these tests wrote a deps/ folder, which no Cargo writes, and passed without reading it.

// writeReadsA writes a file under a folder that exists or is made here.
func writeReadsA(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readsRepoA is a repository that commits src/lib.rs and ignores dist/. Its target holds one finished program's dep-info in the profile
// folder, which reads the ignored dist/a.txt, the committed src/lib.rs and gone.txt, which is not there.
func readsRepoA(t *testing.T) (repo, sha, target string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write(".gitignore", "dist/\n")
	r.write("src/lib.rs", "pub fn x() {}\n")
	sha = r.commit()
	writeReadsA(t, filepath.Join(r.dir, "dist", "a.txt"), "built one\n")
	target = t.TempDir()
	dep := filepath.Join(target, "release", "app") + ": " + filepath.Join(r.dir, "dist", "a.txt") + " " + filepath.Join(r.dir, "src", "lib.rs") + " " + filepath.Join(r.dir, "gone.txt") + "\n"
	writeReadsA(t, filepath.Join(target, "release", "app.d"), dep)
	writeReadsA(t, filepath.Join(target, "release", "app"), "program\n") // the finished program the dep-info stands beside (26 December 2026)
	return r.dir, sha, target
}

// TestReadsA1ListsTheIgnoredFileTheCommitLacks (26 December 2026): a stored pass keeps the ignored file its program read, with its sum, and
// not the committed file or the one that is not there.
func TestReadsA1ListsTheIgnoredFileTheCommitLacks(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	reads, units, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	// A file the dep-info names that is missing is listed with an empty sum, so its appearing later is a change (26 December 2026).
	if units != "listed" || len(reads) != 2 || str(reads[0], "path") != "dist/a.txt" || str(reads[0], "sha256") != fileDigest(filepath.Join(repo, "dist", "a.txt")) ||
		str(reads[1], "path") != "gone.txt" || str(reads[1], "sha256") != "" {
		t.Fatalf("the files read that the commit lacks (%s): %v", units, reads)
	}
}

// TestReadsA2ChangedOrMissingFileMisses (26 December 2026): a stored pass whose ignored file changed, or went, is not taken.
func TestReadsA2ChangedOrMissingFileMisses(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	k := "abcdef0123456789"
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	reads, units, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := cacheReadsPut(k, reads, units); err != nil {
		t.Fatal(err)
	}
	if !readsStandA(repo, k) {
		t.Fatal("the pass does not stand before anything changed")
	}
	writeReadsA(t, filepath.Join(repo, "dist", "a.txt"), "rebuilt with another setting\n")
	if readsStandA(repo, k) {
		t.Fatal("a changed ignored file kept the pass")
	}
	if err := os.Remove(filepath.Join(repo, "dist", "a.txt")); err != nil {
		t.Fatal(err)
	}
	if readsStandA(repo, k) {
		t.Fatal("a missing ignored file kept the pass")
	}
}

// TestReadsA3UnreadIgnoredFileKeepsPass (26 December 2026): an ignored file that no program read may change, and the pass still counts.
func TestReadsA3UnreadIgnoredFileKeepsPass(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	k := "abcdef0123456789"
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	reads, units, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := cacheReadsPut(k, reads, units); err != nil {
		t.Fatal(err)
	}
	writeReadsA(t, filepath.Join(repo, "dist", "unread.txt"), "a log\n")
	if !readsStandA(repo, k) {
		t.Fatal("a file nobody read kept the pass from standing")
	}
	writeReadsA(t, filepath.Join(repo, "dist", "unread.txt"), "a log that changed\n")
	if !readsStandA(repo, k) {
		t.Fatal("a changed file nobody read kept the pass from standing")
	}
}

// TestReadsA4BlankInPath (26 December 2026): a dep-info path with a blank, written "\ ", is read as one path.
func TestReadsA4BlankInPath(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	writeReadsA(t, filepath.Join(repo, "dist", "a b.txt"), "with a blank\n")
	escaped := strings.ReplaceAll(filepath.Join(repo, "dist", "a b.txt"), " ", "\\ ")
	writeReadsA(t, filepath.Join(target, "release", "app9.d"), "target: "+escaped+"\n")
	reads, _, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, read := range reads {
		found = found || str(read, "path") == "dist/a b.txt"
	}
	if !found {
		t.Fatalf("the path with a blank was not read as one file: %v", reads)
	}
}

// TestReadsA5PassWithoutListRunsOnce (26 December 2026): a pass written before this list has no list, and so runs once more.
func TestReadsA5PassWithoutListRunsOnce(t *testing.T) {
	repo, _, _ := readsRepoA(t)
	k := "abcdef0123456789"
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	if readsStandA(repo, k) {
		t.Fatal("a pass without a list of the files it read was taken")
	}
}

// TestReadsA6OnlyRustStepsAreListed (26 December 2026): a web, Go or test step that names no Rust keeps its stored pass, and a step that
// names cargo, rustc or tauri, or belongs to a workspace that is not web or Go, is listed.
func TestReadsA6OnlyRustStepsAreListed(t *testing.T) {
	node, goKind, cargoKind := &Workspace{ID: "web", Kind: "node"}, &Workspace{ID: "svc", Kind: "go"}, &Workspace{ID: "app"}
	for _, c := range []struct {
		ws   *Workspace
		cmd  string
		want bool
	}{
		{node, "pnpm vite build", false},
		{node, "pnpm test", false},
		{goKind, "go test ./...", false},
		{node, "pnpm tauri build", true},
		{node, "cargo build --release", true},
		{cargoKind, "true", true},
	} {
		if got := listsReadsA(c.ws, c.cmd); got != c.want {
			t.Errorf("listsReadsA(%s, %q) = %v, want %v", c.ws.Kind, c.cmd, got, c.want)
		}
	}
}

// TestReadsA7OnlyTheProfileExamplesAndTriplesAreRead (26 December 2026): dep-info is read directly in <profile>/, in <profile>/examples/, and in
// <triple>/<profile>/ for a folder whose name is a triple (two dashes or more). A .d deeper in any other folder is not read: its file is
// named by none of the .d files that are read, so it would show here. Each read .d names a file of its own.
func TestReadsA7OnlyTheProfileExamplesAndTriplesAreRead(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	for _, name := range []string{"deep.txt", "triple.txt", "example.txt"} {
		writeReadsA(t, filepath.Join(repo, "dist", name), name+"\n")
	}
	writeReadsA(t, filepath.Join(target, "release", "deeper", "x.d"), filepath.Join(target, "release", "deeper", "x")+": "+filepath.Join(repo, "dist", "deep.txt")+"\n")
	writeReadsA(t, filepath.Join(target, "x86_64-apple-darwin", "release", "app.d"), filepath.Join(target, "x86_64-apple-darwin", "release", "app")+": "+filepath.Join(repo, "dist", "triple.txt")+"\n")
	writeReadsA(t, filepath.Join(target, "release", "examples", "ex.d"), filepath.Join(target, "release", "examples", "ex")+": "+filepath.Join(repo, "dist", "example.txt")+"\n")
	reads, _, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dist/a.txt", "dist/example.txt", "dist/triple.txt", "gone.txt"}
	got := []string{}
	for _, read := range reads {
		got = append(got, str(read, "path"))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the files read were %v, want %v (the deeper folder's dist/deep.txt must be absent)", got, want)
	}
}

// TestReadsA8NoDepInfoIsNoneAndKeepsNoList (26 December 2026): a target with no dep-info file at all gives the units "none", which the broker
// turns into no list, so the pass runs once more.
func TestReadsA8NoDepInfoIsNoneAndKeepsNoList(t *testing.T) {
	repo, sha, _ := readsRepoA(t)
	reads, units, err := readsOfA(repo, sha, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if units != "none" || reads != nil {
		t.Fatalf("no dep-info gave %s with %v, not none", units, reads)
	}
}

// TestReadsA9SettleRunsOnlyWhatChanged (26 December 2026): after a step of the job ran, a stored Rust step whose listed file changed runs,
// and a stored web step with the same change stays stored.
func TestReadsA9SettleRunsOnlyWhatChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	reads, units, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	rust, web := "rustkey0123456789", "webkey0123456789ab"
	for _, k := range []string{rust, web} {
		if err := writeJSON(cachePath(k), M{"key": k, "status": "pass"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := cacheReadsPut(rust, reads, units); err != nil {
		t.Fatal(err)
	}
	if err := cacheReadsPut(web, reads, units); err != nil {
		t.Fatal(err)
	}
	writeReadsA(t, filepath.Join(repo, "dist", "a.txt"), "rebuilt by a web step\n")
	steps := []planStep{{Name: "build:1", Cmd: "cargo build", Key: rust}, {Name: "b:1", Cmd: "pnpm vite build", Key: web}}
	ws := &Workspace{ID: "app", Kind: "node"}
	job := M{"ran": true}
	settleReadsA(job, ws, repo, steps)
	if !steps[0].Run {
		t.Error("a stored Rust step whose listed file changed after a step ran was not run")
	}
	if steps[1].Run {
		t.Error("a stored web step with no Rust in its command was run")
	}
}

// recordRustA stores a pass for key k with the list readsOfA reads from the target, as a cargo step's pass is stored.
func recordRustA(t *testing.T, repo, sha, target, k string) {
	t.Helper()
	reads, units, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	if err := cacheReadsPut(k, reads, units); err != nil {
		t.Fatal(err)
	}
}

// TestReadsA11ChangedListRunsTheEarlierStepsOnly (26 December 2026): a file the Rust step embeds changed by hand. The web step before it runs
// too, because it may have made the file; the step after it, whose pass came from the old dist, is not named by this rule and stays stored.
func TestReadsA11ChangedListRunsTheEarlierStepsOnly(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	rust, web, after := "rustkey0123456789", "webkey0123456789ab", "afterkey0123456789"
	recordRustA(t, repo, sha, target, rust)
	writeReadsA(t, filepath.Join(repo, "dist", "a.txt"), "hand\n")
	steps := []planStep{
		{Name: "b:1", Class: "b", Cmd: "pnpm vite build", Key: web},
		{Name: "build:1", Class: "build", Cmd: "cargo build --release", Key: rust},
		{Name: "b:2", Class: "b", Cmd: "pnpm copy", Key: after},
	}
	reasons := rerunChangedA(repo, steps)
	if !steps[0].Run || !steps[1].Run || steps[2].Run {
		t.Fatalf("run flags web=%v rust=%v after=%v, want true, true, false", steps[0].Run, steps[1].Run, steps[2].Run)
	}
	if len(reasons) != 2 || !strings.Contains(reasons[0], "dist/a.txt") || !strings.Contains(reasons[1], "b:1 runs again") {
		t.Errorf("the reasons do not name the file and the step: %v", reasons)
	}
}

// TestReadsA12TestStepsAreNotRerun (26 December 2026): an earlier test step is not made to run by a changed list; a test does not make files.
func TestReadsA12TestStepsAreNotRerun(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	rust, test := "rustkey0123456789", "testkey0123456789a"
	recordRustA(t, repo, sha, target, rust)
	writeReadsA(t, filepath.Join(repo, "dist", "a.txt"), "hand\n")
	steps := []planStep{
		{Name: "test:1", Class: "test", Cmd: "pnpm test", Key: test},
		{Name: "build:1", Class: "build", Cmd: "cargo build --release", Key: rust},
	}
	rerunChangedA(repo, steps)
	if steps[0].Run || !steps[1].Run {
		t.Errorf("a test step ran (%v), or the Rust step did not (%v)", steps[0].Run, steps[1].Run)
	}
}

// TestReadsA13NoEarlierStepRunsOnlyTheRustStep (26 December 2026): when no step before the Rust step can have made the file (here the crate is
// the first step), only the Rust step runs, and it embeds the file as it lies. The reason names the file.
func TestReadsA13NoEarlierStepRunsOnlyTheRustStep(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	rust := "rustkey0123456789"
	recordRustA(t, repo, sha, target, rust)
	if err := os.Remove(filepath.Join(repo, "dist", "a.txt")); err != nil {
		t.Fatal(err)
	}
	steps := []planStep{{Name: "build:1", Class: "build", Cmd: "cargo build --release", Key: rust}}
	reasons := rerunChangedA(repo, steps)
	if !steps[0].Run || len(reasons) != 1 || !strings.Contains(reasons[0], "dist/a.txt") {
		t.Errorf("run %v, reasons %v: the Rust step should run alone, and the reason should name the missing file", steps[0].Run, reasons)
	}
}

// TestReadsA14UnchangedListRunsNothing (26 December 2026): a normal second build, with the list unchanged, keeps every step stored.
func TestReadsA14UnchangedListRunsNothing(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	rust, web := "rustkey0123456789", "webkey0123456789ab"
	recordRustA(t, repo, sha, target, rust)
	steps := []planStep{
		{Name: "b:1", Class: "b", Cmd: "pnpm vite build", Key: web},
		{Name: "build:1", Class: "build", Cmd: "cargo build --release", Key: rust},
	}
	if reasons := rerunChangedA(repo, steps); len(reasons) != 0 || steps[0].Run || steps[1].Run {
		t.Errorf("an unchanged list ran steps: %v", reasons)
	}
}

// TestReadsA10MemoRemembersTheNamesOfAFileNotItsSums (26 December 2026): the names one dep-info file gives are remembered for its size and
// mtime. Same-size content swapped under the same mtime keeps the names it gave first; the sums are still taken fresh by readsOfA.
func TestReadsA10MemoRemembersTheNamesOfAFileNotItsSums(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	file := filepath.Join(target, "release", "app.d")
	first, _, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || str(first[0], "path") != "dist/a.txt" {
		t.Fatalf("first read: %v", first)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	swapped := strings.Replace(string(raw), filepath.Join(repo, "dist", "a.txt"), filepath.Join(repo, "dist", "b.txt"), 1)
	if len(swapped) != len(raw) {
		t.Fatal("the swap changed the size, so the test proves nothing")
	}
	writeReadsA(t, file, swapped)
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	again, _, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 2 || str(again[0], "path") != "dist/a.txt" {
		t.Fatalf("the names were read again, not remembered: %v", again)
	}
}
