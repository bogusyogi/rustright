package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Second round of six (26 December 2026). A file a step changed while it ran is judged against the start of the step, read from the file
// system's own clock, and against the program its dep-info stands beside (changedDuringA). The fixture is readsRepoA: the program app is made
// at a set time, its dep-info names dist/a.txt (ignored), src/lib.rs (committed, so not counted) and gone.txt (missing).

// setTimeA sets a file's modification time.
func setTimeA(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// six2Base is an hour ago, so the times the tests set are fixed and in the past.
func six2Base() time.Time {
	return time.Now().Add(-time.Hour).Truncate(time.Second)
}

// TestSix2A1AnotherCratesTrackedSourceIsNotChanged (26 December 2026): a tracked source of the target's other crate, edited during the step
// and later than the program, is the commit's business (mixed), not this step's changed file: the step passes.
func TestSix2A1AnotherCratesTrackedSourceIsNotChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	setTimeA(t, filepath.Join(target, "release", "app"), base)
	setTimeA(t, filepath.Join(repo, "src", "lib.rs"), base.Add(10*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || len(got) != 0 {
		t.Fatalf("a tracked source of another crate counted as changed during the step: %v %v", got, err)
	}
}

// TestSix2A2AnotherCratesIgnoredFileBeforeTheStepIsNotChanged (26 December 2026): an ignored file another crate reads, changed before this
// step started, is what Cargo compared itself: the step passes.
func TestSix2A2AnotherCratesIgnoredFileBeforeTheStepIsNotChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	setTimeA(t, filepath.Join(target, "release", "app"), base.Add(time.Second))
	setTimeA(t, filepath.Join(repo, "dist", "a.txt"), base.Add(-5*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || len(got) != 0 {
		t.Fatalf("an ignored file changed before the step counted as changed during it: %v %v", got, err)
	}
}

// TestSix2A3IgnoredFileChangedAfterTheLinkIsChanged (26 December 2026): an ignored file the program reads, rewritten during the step after
// the program was linked, is changed under the step's hands: named, and its pass is not kept.
func TestSix2A3IgnoredFileChangedAfterTheLinkIsChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	setTimeA(t, filepath.Join(target, "release", "app"), base.Add(10*time.Second))
	setTimeA(t, filepath.Join(repo, "dist", "a.txt"), base.Add(20*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || !slices.Equal(got, []string{"dist/a.txt"}) {
		t.Fatalf("an ignored file rewritten after the link was not named: %v %v", got, err)
	}
}

// TestSix2A4FileMadeBeforeTheCompileIsNotChanged (26 December 2026): a file the step made before it linked the program (a step's output
// written before the compile, such as a Tauri beforeBuildCommand's dist) is part of what the program was built from: the step passes.
func TestSix2A4FileMadeBeforeTheCompileIsNotChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	setTimeA(t, filepath.Join(repo, "dist", "a.txt"), base.Add(5*time.Second))
	setTimeA(t, filepath.Join(target, "release", "app"), base.Add(20*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || len(got) != 0 {
		t.Fatalf("a file made before the program was linked counted as changed: %v %v", got, err)
	}
}

// TestSix2A5EqualTimeIsNotLater (26 December 2026): on a file system with coarse times a file as old as its program is not later.
func TestSix2A5EqualTimeIsNotLater(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	setTimeA(t, filepath.Join(target, "release", "app"), base.Add(10*time.Second))
	setTimeA(t, filepath.Join(repo, "dist", "a.txt"), base.Add(10*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || len(got) != 0 {
		t.Fatalf("a file as late as its program was named: %v %v", got, err)
	}
}

// TestSix2A6StepStartIsTheFileSystemsTime (26 December 2026): the start is the marker's time as the file system wrote it, so a file written
// after the marker is later than the start, on the same clock.
func TestSix2A6StepStartIsTheFileSystemsTime(t *testing.T) {
	target := t.TempDir()
	start := stepStartA(target)
	info, err := os.Stat(filepath.Join(target, ".gate-step-start"))
	if err != nil {
		t.Fatal(err)
	}
	if start.IsZero() || !start.Equal(info.ModTime()) {
		t.Fatalf("the start %v is not the marker's time %v", start, info.ModTime())
	}
	if time.Since(start) > time.Minute {
		t.Fatalf("the start %v is not near the clock now", start)
	}
}

// TestSix2A7MissingFileThatAppearsIsAChange (26 December 2026): gone.txt is named by the dep-info and missing when the pass is made. Recorded
// as missing, its appearing later is a change, and the stored pass no longer stands.
func TestSix2A7MissingFileThatAppearsIsAChange(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	reads, _, err := readsOfA(repo, sha, target)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, read := range reads {
		found = found || (str(read, "path") == "gone.txt" && str(read, "sha256") == "")
	}
	if !found {
		t.Fatalf("a missing file named by the dep-info is not recorded as missing: %v", reads)
	}
	k := "six2missing0123456"
	recordRustA(t, repo, sha, target, k)
	if changed, _ := readsDiffA(repo, k); len(changed) != 0 {
		t.Fatalf("a pass with a missing file is changed before anything changed: %v", changed)
	}
	writeReadsA(t, filepath.Join(repo, "gone.txt"), "now here\n")
	if changed, _ := readsDiffA(repo, k); !slices.Contains(changed, "gone.txt") {
		t.Fatalf("a file that appeared after the pass was not named as changed: %v", changed)
	}
}

// TestSix2A8ProgramThatIsNotThereCountsAsNeverBuilt (26 December 2026): a dep-info whose program is not there (the step did not link it) makes
// every listed file later than the start a change: no pass is kept on what was not made.
func TestSix2A8ProgramThatIsNotThereCountsAsNeverBuilt(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	base := six2Base()
	if err := os.Remove(filepath.Join(target, "release", "app")); err != nil {
		t.Fatal(err)
	}
	setTimeA(t, filepath.Join(repo, "dist", "a.txt"), base.Add(5*time.Second))
	if got, err := changedDuringA(repo, sha, target, base); err != nil || !slices.Equal(got, []string{"dist/a.txt"}) {
		t.Fatalf("with no program, a file later than the start was not named: %v %v", got, err)
	}
}
