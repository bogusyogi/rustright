package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Guard the different admission points while sharing FIFO mechanics. No
// real Gate home, process, compiler, or SDK is used by these fixture locks.
func TestSharedLockWaitPreservesRepoAndJobStopPolicies(t *testing.T) {
	dir := t.TempDir()
	beforeStop, beforeArmed := stopping.Swap(true), endOnStop
	t.Cleanup(func() { stopping.Store(beforeStop); endOnStop = beforeArmed })
	endOnStop = false

	repo := &stageRun{}
	path := filepath.Join(dir, "repo.lock")
	release, err := repo.lockRepo(path, "fixture repository")
	if err != nil || release == nil {
		t.Fatalf("repo already ready keeps its historical admission: %v", err)
	}
	release()
	holder := &OsLock{path: path}
	if !holder.acquire() {
		t.Fatal("fixture could not hold the repository")
	}
	t.Cleanup(holder.release)
	release, err = repo.lockRepo(path, "fixture repository")
	if release != nil || err == nil || err.Error() != "cancelled while it waited for fixture repository" {
		t.Fatalf("repo wait did not honor an unarmed stop: %v", err)
	}

	endOnStop = true
	job := &OsLock{path: filepath.Join(dir, "job.lock")}
	t.Cleanup(job.release)
	if why := takeJobLock(job, nil, "fixture job", 0); why != "cancelled by name while it waited for fixture job" || lockHeld(job.path) {
		t.Fatalf("job must honor stop and release an acquired fixture lock: %q", why)
	}
	stopping.Store(false)
	if why := takeJobLock(job, M{"deadline": now() - 1}, "fixture toolchain", 0); !strings.HasPrefix(why, "over-deadline:") || lockHeld(job.path) {
		t.Fatalf("toolchain deadline must release an acquired fixture lock: %q", why)
	}
}
