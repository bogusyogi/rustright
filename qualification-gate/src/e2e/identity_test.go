package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// From the review of 9c854ca on the Dell, 11 December 2026 (findings 1.1 and 1.2). A stored result is the result
// of one repository on one toolchain: what the keys did not name, another repository or another compiler was
// given as its own.

// fakeRustc puts a compiler on the path that says of itself what says does, and returns how to change that.
func fakeRustc(b *envBox, says string) func(string) {
	dir := filepath.Join(b.tmp, "toolchain-bin")
	_ = os.MkdirAll(dir, 0o755)
	raw, err := os.ReadFile(testStepBin)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rustc"+exeExt), raw, 0o755); err != nil {
		b.t.Fatal(err)
	}
	set := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "rustc-says.txt"), []byte(text+"\n"), 0o644); err != nil {
			b.t.Fatal(err)
		}
	}
	set(says)
	b.env["PATH"] = dir + string(os.PathListSeparator) + b.env["PATH"]
	return set
}

func identityRepo(t *testing.T) *envBox {
	b := newBox(t)
	b.write("ws1/src.txt", "one\n")
	b.write("notes.md", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "scan", "reads": []string{"ws1"}, "cmd": stepCmd("check", b.ledger, "scan", "ws1/src.txt")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			"b": []string{stepCmd("step", b.ledger, "ws1-b", "src.txt")},
		}},
	})
	b.commit("one check and one workspace")
	return b
}

func ran(b *envBox, kind, name string) (n int) {
	for _, ev := range b.ledgerEvents(kind) {
		if ev["name"] == name || ev["label"] == name {
			n++
		}
	}
	return n
}

// The same request again runs nothing: that is the reuse. A compiler that says something else of itself is
// another toolchain, and neither a check's pass nor a built step of the old one is given for it, though no file
// of the commit changed and nothing in the step list names the compiler.
func TestIdentityAnotherCompilerIsNotGivenWhatTheFirstBuilt(t *testing.T) {
	b := identityRepo(t)
	says := fakeRustc(b, "rustc 1.99.1 (58cf8f9c3 2026-10-13)\nhost: here\nrelease: 1.99.1")
	for i := 0; i < 2; i++ {
		if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
			t.Fatalf("request %d: %v", i+1, reply)
		}
	}
	if ran(b, "check", "scan") != 1 || ran(b, "step", "ws1-b") != 1 {
		t.Fatalf("the same request again must run nothing: the check ran %d times, the step %d", ran(b, "check", "scan"), ran(b, "step", "ws1-b"))
	}
	says("rustc 1.100.1 (20ddd0171 2026-11-25)\nhost: here\nrelease: 1.100.1")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("with another compiler: %v", reply)
	}
	if ran(b, "check", "scan") != 1 || ran(b, "step", "ws1-b") != 2 { // Stage 1 asks no compiler (S13): only Stage 2's key moves
		t.Fatalf("another compiler was given what the first built, or Stage 1 asked for it: the check ran %d times, the step %d", ran(b, "check", "scan"), ran(b, "step", "ws1-b"))
	}
}

// A commit that changes only the toolchain file at the repository's root, which no step's reads name, is a commit
// on another toolchain: the steps below that folder run again.
func TestIdentityAChangedToolchainFileRunsTheStepsBelowItAgain(t *testing.T) {
	b := identityRepo(t)
	fakeRustc(b, "rustc 1.99.1")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.98.0\"\n")
	b.commit("a pinned toolchain")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the first build: %v", reply)
	}
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.99.1\"\n")
	b.commit("another pinned toolchain")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("on the other toolchain: %v", reply)
	}
	if ran(b, "check", "scan") != 2 || ran(b, "step", "ws1-b") != 2 {
		t.Fatalf("the toolchain file changed and nothing ran again: the check ran %d times, the step %d", ran(b, "check", "scan"), ran(b, "step", "ws1-b"))
	}
	b.write("notes.md", "two\n") // and a file no step reads, with the same toolchain: nothing runs
	b.commit("documents")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" || ran(b, "check", "scan") != 2 || ran(b, "step", "ws1-b") != 2 {
		t.Fatalf("a commit of documents ran something: %v; the check ran %d times, the step %d", reply["final"], ran(b, "check", "scan"), ran(b, "step", "ws1-b"))
	}
}

// Two repositories with the same files and the same step list, on one machine: the second is not given the
// first's Class A pass. Its check runs, in it.
func TestIdentityASecondRepositoryWithTheSameFilesRunsItsOwnChecks(t *testing.T) {
	b := identityRepo(t)
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the first repository: %v", reply)
	}
	other := filepath.Join(b.tmp, "other")
	b.gitIn(b.tmp, "clone", "-q", b.repo, other)
	code, out, errOut := b.gate("ci", other, "--to", "b", "--json")
	if code != 0 || !strings.Contains(out, `"final": "pass"`) && !strings.Contains(out, `"final":"pass"`) {
		t.Fatalf("the second repository: %d %s%s", code, out, errOut)
	}
	if ran(b, "check", "scan") != 2 {
		t.Fatalf("the second repository was given the first's pass: its check ran %d times in all, not 2", ran(b, "check", "scan"))
	}
	if ran(b, "step", "ws1-b") != 2 {
		t.Fatalf("the second repository's step ran %d times in all, not 2", ran(b, "step", "ws1-b"))
	}
}

// From the same review (1.5). gate trim goes by the last use. A per-file check's record of what passed was read
// on every request and never marked as used, so after two weeks of daily hits trim removed it and every file was
// checked again.
func TestIdentityAPerFileRecordThatIsUsedIsNotTrimmed(t *testing.T) {
	b := newBox(t)
	b.write("ws1/one.txt", "one\n")
	b.write("ws1/two.txt", "two\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "each", "reads": []string{"ws1"}, "files": []string{"*.txt"}, "cmd": stepCmd("check", b.ledger, "each")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("a per-file check")
	ask := func(what string) {
		if code, reply := b.ciJSON("check"); code != 0 || reply["final"] != "pass" {
			t.Fatalf("%s: %v", what, reply)
		}
	}
	ask("the first request")
	first := ran(b, "check", "each")
	records, _ := filepath.Glob(filepath.Join(b.home, "cache", "files", "*.json"))
	if first == 0 || len(records) != 1 {
		t.Fatalf("the per-file check ran %d times and left %v", first, records)
	}
	old := time.Now().AddDate(0, 0, -21)
	if err := os.Chtimes(records[0], old, old); err != nil {
		t.Fatal(err)
	}
	ask("three weeks later, the same commit") // every file is on record: nothing runs, and the record is used
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("gate trim: %d %s%s", code, out, errOut)
	}
	ask("after the trim")
	if got := ran(b, "check", "each"); got != first {
		t.Fatalf("a record in use was trimmed: the per-file check ran %d times, %d before the trim", got, first)
	}
}

// From the same review (1.4). gate trim looks for jobs, then removes old build folders under a lock nothing else
// took: a job started just after it looked could have its folder removed under it. A job now waits for that lock
// before it touches its build folder.
func TestIdentityAJobWaitsWhileGateTrimHoldsTheBuildFolders(t *testing.T) {
	b := identityRepo(t)
	if err := os.MkdirAll(filepath.Join(b.home, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	release := hold(t, filepath.Join(b.home, "state", "workspace-retention.lock")) // as gate trim holds it
	asked := make(chan string, 1)
	go func() {
		code, out, errOut := b.gate("ci", b.repo, "--to", "b", "--json")
		asked <- fmt.Sprint(code, " ", out, errOut)
	}()
	select {
	case got := <-asked:
		release()
		t.Fatalf("the job ran while the build folders were held: %s", got)
	case <-time.After(3 * time.Second):
	}
	if n := ran(b, "step", "ws1-b"); n != 0 {
		release()
		t.Fatalf("the job's step ran %d times while the build folders were held", n)
	}
	release()
	if got := <-asked; !strings.HasPrefix(got, "0 ") || ran(b, "step", "ws1-b") != 1 {
		t.Fatalf("once the folders were let go the job must run and pass: %s", got)
	}
}
