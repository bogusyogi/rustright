package main

import (
	"slices"
	"testing"
)

// wantVerdict checks fmtVerdicts on a text: the crates (by position in reads) whose own lines are kept, those asked alone, or all of them.
func wantVerdict(t *testing.T, said, cwd string, reads [][]string, own, asked []int, all bool) {
	t.Helper()
	gotOwn, gotAsked, gotAll := fmtVerdicts(said, cwd, reads)
	if gotAll != all {
		t.Fatalf("all = %v, want %v (own %v, asked %v)", gotAll, all, gotOwn, gotAsked)
	}
	if all {
		return
	}
	for k := range reads {
		if (len(gotOwn[k]) > 0) != slices.Contains(own, k) || gotAsked[k] != slices.Contains(asked, k) {
			t.Fatalf("crate %d: own %v asked %v, want own %v asked %v", k, gotOwn[k], gotAsked[k], slices.Contains(own, k), slices.Contains(asked, k))
		}
	}
}

var threeCrates = [][]string{{"a"}, {"b"}, {"c"}}

// P003: rustfmt 1.11 writes `Diff in <path>:<line>:`; the one before it wrote `at line`. Either names the crate of its file.
func TestP003NewHeaderNamesOneCrate(t *testing.T) {
	wantVerdict(t, "Diff in /repo/b/lib.rs:1:\n-old\n+new\n", "/repo", threeCrates, []int{1}, nil, false)
}

func TestP003OldHeaderNamesOneCrate(t *testing.T) {
	wantVerdict(t, "Diff in /repo/b/lib.rs at line 1:\n-old\n+new\n", "/repo", threeCrates, []int{1}, nil, false)
}

// P003: a Windows path has a colon after its drive, and may come with a \\?\ prefix; the last :<digits>: ends the path.
func TestP003WindowsPathNamesOneCrate(t *testing.T) {
	wantVerdict(t, `Diff in \\?\C:\repo\b\lib.rs:1:`+"\n-old\n+new\n", `C:\repo`, threeCrates, []int{1}, nil, false)
	wantVerdict(t, `Diff in C:\repo\b\lib.rs:1:`+"\n-old\n+new\n", `C:\repo`, threeCrates, []int{1}, nil, false)
}

func TestP003TwoCratesNamedAreRedWithTheirOwnLines(t *testing.T) {
	wantVerdict(t, "Diff in /repo/a/x.rs:1:\n-a\nDiff in /repo/c/y.rs:2:\n-c\n", "/repo", threeCrates, []int{0, 2}, nil, false)
}

// P003: a line that belongs to no file's diff tells no crate apart, so every crate is asked alone.
func TestP003UnattributedLineAsksAllAlone(t *testing.T) {
	wantVerdict(t, "warning: unused\nDiff in /repo/b/lib.rs:1:\n+new\n", "/repo", threeCrates, nil, nil, true)
}

// P003: an error line tells no crate apart, so every crate is asked alone.
func TestP003ErrorLineAsksAllAlone(t *testing.T) {
	wantVerdict(t, "Diff in /repo/b/lib.rs:1:\n+new\nerror: could not parse\n", "/repo", threeCrates, nil, nil, true)
}

// P003: a file that lies under the folders of no crate is not any crate's, so every crate is asked alone.
func TestP003FileUnderNoCrateAsksAllAlone(t *testing.T) {
	wantVerdict(t, "Diff in /repo/z/q.rs:1:\n+x\n", "/repo", threeCrates, nil, nil, true)
}

// P003: the log of a run begins with its command, "$ cargo fmt ...", which is not output: with it the first line would be a line of
// nobody's, and every red run would ask all crates alone. The text is what runLogged writes.
func TestP003RealLogFirstLineIsNotOutput(t *testing.T) {
	cmd := "cargo fmt -p a -p b -p c -- --check"
	log := "$ " + cmd + "\nDiff in /repo/b/lib.rs:1:\n+new\n"
	wantVerdict(t, fmtOutput(log, cmd), "/repo", threeCrates, []int{1}, nil, false)
}
