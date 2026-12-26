//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cargoStandInA is a cargo that records each call's arguments in calls, then runs script.
func cargoStandInA(t *testing.T, bin, calls, script string) {
	t.Helper()
	writeFakeTool(t, bin, "cargo", "echo \"$@\" >> "+calls+"\n"+script, "")
}

// callsA is how many times the cargo stand-in was called: a missing record is no call.
func callsA(calls string) int {
	return strings.Count(readText(calls), "\n")
}

// fmtItemA is a fmt check of one crate in the folder ".", reading that crate's folder.
func fmtItemA(id, crate string, named bool) *planItem {
	return &planItem{check: &Check{ID: id, Dir: ".", Cmd: "cargo fmt -p " + crate + " -- --check", Reads: []string{crate}, Named: named}}
}

// Unnoticed breaks 16-A (#14): only plain fmt checks of one folder share a run. A named check, or a check whose id is not fmt-, runs alone.
// The control shows that two plain checks do share one run, so the stand-in is reached before the named ones are found not to.
func TestMutants16AOnlyPlainFmtChecksOfOneFolderAreShared(t *testing.T) {
	repo := t.TempDir()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	cargoStandInA(t, bin, calls, "exit 0\n")
	env := Env{"PATH": bin}
	run := func(items ...*planItem) map[*planItem]outcome {
		return runFmtTogether(repo, items, t.TempDir(), env, now()+60, make([]time.Time, len(items)), make([]time.Time, len(items)))
	}
	if got := run(fmtItemA("fmt-a", "a", false), fmtItemA("fmt-b", "b", false)); len(got) != 2 || callsA(calls) != 1 {
		t.Fatalf("control: two plain fmt checks gave %d outcomes and %d cargo calls, want 2 and 1", len(got), callsA(calls))
	}
	if got := run(fmtItemA("fmt-a", "a", true), fmtItemA("fmt-b", "b", true)); len(got) != 0 {
		t.Errorf("two named fmt checks were settled by a shared run: %d outcomes", len(got))
	}
	if got := run(fmtItemA("lint-a", "a", false), fmtItemA("fmt-b", "b", false)); len(got) != 0 {
		t.Errorf("a check whose id is not fmt- was settled by a shared run: %d outcomes", len(got))
	}
	if n := callsA(calls); n != 1 {
		t.Errorf("cargo was called %d times, want 1: the named and the non-fmt checks ran no cargo", n)
	}
}

// Unnoticed break 16-A (#22): a shared fmt run is a command run in the environment it is given, so cargo is found on that PATH.
func TestMutants16AFmtBatchRunsTheCommandInItsOwnPath(t *testing.T) {
	repo := t.TempDir()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	cargoStandInA(t, bin, calls, "exit 0\n")
	todo := []*planItem{fmtItemA("fmt-a", "a", false), fmtItemA("fmt-b", "b", false)}
	out := fmtBatch(repo, todo, []int{0, 1}, t.TempDir(), Env{"PATH": bin}, now()+60)
	if len(out) != 2 || out[0].code != 0 || out[1].code != 0 {
		t.Errorf("a shared run in the environment's PATH: outcomes %+v, want both passed", out)
	}
	if n := callsA(calls); n != 1 {
		t.Errorf("cargo was called %d times, want 1", n)
	}
}

// Unnoticed break 16-A (#26): a red crate whose only own line is its header is named by that line, and passes or fails with its own log.
func TestMutants16ARedCrateWithOnlyItsHeaderIsNamed(t *testing.T) {
	repo := t.TempDir()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	cargoStandInA(t, bin, calls, "case \" $* \" in *\" -p b \"*) echo 'Diff in "+repo+"/b/lib.rs:1:'; exit 1;; esac\nexit 0\n")
	todo := []*planItem{fmtItemA("fmt-a", "a", false), fmtItemA("fmt-b", "b", false), fmtItemA("fmt-c", "c", false)}
	out := fmtBatch(repo, todo, []int{0, 1, 2}, t.TempDir(), Env{"PATH": bin}, now()+60)
	if out[1].code == 0 || !strings.Contains(readText(out[1].logPath), "Diff in") {
		t.Errorf("b, whose diff is its header alone: exit %d, log %q; want red with its own line", out[1].code, readText(out[1].logPath))
	}
	if out[0].code != 0 || out[2].code != 0 {
		t.Errorf("a and c pass once b is left out: got %d and %d", out[0].code, out[2].code)
	}
	if n := callsA(calls); n != 2 {
		t.Errorf("cargo was called %d times, want 2 (all three, then a and c)", n)
	}
}

// Unnoticed break 16-A (#20): a crate left alone after a red round is still run, by the batch, and settled there.
func TestMutants16ALastCrateOfARoundIsRun(t *testing.T) {
	repo := t.TempDir()
	calls := filepath.Join(t.TempDir(), "calls")
	bin := fmtStandIn(t, repo, calls, "b", "c")
	env := Env{"PATH": bin}
	items := []*planItem{fmtItemA("fmt-a", "a", false), fmtItemA("fmt-b", "b", false), fmtItemA("fmt-c", "c", false)}
	out := runFmtTogether(repo, items, t.TempDir(), env, now()+60, make([]time.Time, 3), make([]time.Time, 3))
	if len(out) != 3 {
		t.Fatalf("%d crates settled by the batch, want 3: a is left by the second round and must be run there", len(out))
	}
	if n := callsA(calls); n != 3 {
		t.Errorf("cargo was called %d times, want 3", n)
	}
}

// Unnoticed break 16-A (#43): a diff that two crates read is asked of each alone and is not run again in the batch.
func TestMutants16ASharedFileIsAskedAloneNotRunAgain(t *testing.T) {
	repo := t.TempDir()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	cargoStandInA(t, bin, calls, "red=0\n"+
		"case \" $* \" in *\" -p c \"*) echo 'Diff in "+repo+"/c/lib.rs:1:'; echo '+new'; red=1;; esac\n"+
		"case \" $* \" in *\" -p a \"*) echo 'Diff in "+repo+"/shared/x.rs:1:'; echo '+x'; red=1;; esac\n"+
		"exit $red\n")
	shared := func(id, crate string) *planItem {
		return &planItem{check: &Check{ID: id, Dir: ".", Cmd: "cargo fmt -p " + crate + " -- --check", Reads: []string{"shared"}}}
	}
	todo := []*planItem{shared("fmt-a", "a"), shared("fmt-b", "b"), fmtItemA("fmt-c", "c", false)}
	out := fmtBatch(repo, todo, []int{0, 1, 2}, t.TempDir(), Env{"PATH": bin}, now()+60)
	if len(out) != 1 || out[2].code == 0 {
		t.Errorf("outcomes %v: want only c, red, and a and b left to be asked alone", out)
	}
	if n := callsA(calls); n != 1 {
		t.Errorf("cargo was called %d times, want 1: a and b were asked alone, not together again", n)
	}
}

// Unnoticed break 16-A (#25): a red run that names no crate ends the batch; it does not ask the same crates again.
func TestMutants16ARedRunNamingNoCrateEndsTheBatch(t *testing.T) {
	repo := t.TempDir()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	cargoStandInA(t, bin, calls, "if [ \"$(wc -l < "+calls+" | tr -d ' ')\" -gt 1 ]; then exit 0; fi\nexit 1\n")
	todo := []*planItem{fmtItemA("fmt-a", "a", false), fmtItemA("fmt-b", "b", false), fmtItemA("fmt-c", "c", false)}
	out := fmtBatch(repo, todo, []int{0, 1, 2}, t.TempDir(), Env{"PATH": bin}, now()+60)
	if n := callsA(calls); n != 1 {
		t.Fatalf("cargo was called %d times, want 1: the red run names no crate", n)
	}
	if len(out) != 0 {
		t.Errorf("a red run naming no crate settled %d crates, want none: each is asked alone", len(out))
	}
}

// Unnoticed break 16-A (#46): a folder reached through a link is the same folder as its real path.
func TestMutants16ARelToFolderResolvesALinkedFolder(t *testing.T) {
	real := t.TempDir()
	canonical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if got := relToFolder(link, filepath.ToSlash(filepath.Join(canonical, "b", "lib.rs"))); got != "b/lib.rs" {
		t.Errorf("a file in a folder reached through a link: %q, want b/lib.rs", got)
	}
}

// Unnoticed break 16-A (#234): a build script that cannot be read is named in the error, so the person knows which file's tags are unknown.
// The commit's blob is removed from the object store; the commit's tree is still there, so the path is listed and its text cannot be read.
func TestMutants16AUnreadableBuildScriptIsNamed(t *testing.T) {
	r := newRepo(t)
	r.write("app/build.rs", "fn main() { /* mutants16a: unreadable */ }\n")
	r.write("app/src.txt", "x\n")
	sha := r.commit()
	blob := r.git("rev-parse", sha+":app/build.rs")
	if err := os.Remove(filepath.Join(r.dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("the build script's blob is not a loose object here: %v", err)
	}
	_, err := workspaceTagsDigest(r.dir, sha, &Workspace{ID: "app", Dir: "app", Reads: []string{"app"}})
	if err == nil || !strings.Contains(err.Error(), "app/build.rs") {
		t.Errorf("a build script that cannot be read: error %v, want one that names app/build.rs", err)
	}
}

// Unnoticed breaks 16-A (#270, #272): a request that starts is watched to its end; the ended record is written, and the exit is the run's.
// The stand-in gh answers the dispatch with run 42, which has completed on this commit with success.
func TestMutants16ACompletedRunIsRecordedEndedAndExitsByItsConclusion(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	isolateAccountCache(t)
	r := newRepo(t)
	r.write(".gate.toml", "[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
	r.write("a.txt", "x\n")
	sha := r.commit()
	r.git("remote", "add", "origin", "https://github.com/o/r.git")
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	writeFakeTool(t, bin, "gh", "case \"$*\" in\n"+
		"  *dispatches*) echo '{\"workflow_run_id\": 42}' ;;\n"+
		"  *commits/*) echo "+sha+" ;;\n"+
		"  *actions/runs/42*) printf 'HTTP/2 200\\n\\ncompleted "+sha+" success\\n' ;;\n"+
		"  *repos/o/r*) echo false ;;\n"+
		"  *) exit 1 ;;\nesac\n", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stage := &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey}
	code, ci := stage.dispatchAndWatch("test", "o/r")
	if code != exitOK || ci["status"] != "completed" {
		t.Errorf("a run that completed with success: exit %d, status %v, error %v; want exit %d and completed", code, ci["status"], ci["error"], exitOK)
	}
	if state := str(readJSON(startFile(stage)), "state"); state != "ended" {
		t.Errorf("the start record of a completed run says %q, want ended", state)
	}
}
