package main

import (
	"strings"
	"testing"
)

func TestGitFileModeChangesObjectIDsAndLsFiles(t *testing.T) {
	r := newRepo(t)
	r.write("script.sh", "#!/bin/sh\necho hi\n")
	sha1 := r.commit()
	r.git("update-index", "--chmod=+x", "script.sh")
	r.git("commit", "-q", "-m", "chmod +x")
	sha2 := r.git("rev-parse", "HEAD")
	ids1, err := objectIDs(r.dir, sha1, []string{"script.sh"})
	if err != nil {
		t.Fatal(err)
	}
	ids2, err := objectIDs(r.dir, sha2, []string{"script.sh"})
	if err != nil {
		t.Fatal(err)
	}
	if ids1[0][1] == ids2[0][1] {
		t.Fatalf("executable bit change did not change objectIDs: %v vs %v", ids1, ids2)
	}
	files1, err := lsFiles(r.dir, sha1, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	files2, err := lsFiles(r.dir, sha2, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if files1[0][1] == files2[0][1] {
		t.Fatalf("executable bit change did not change lsFiles: %v vs %v", files1, files2)
	}
}

func TestFingerprintCheckFailsClosed(t *testing.T) {
	cfg := &Config{Fingerprints: []string{"exit 7"}}
	if err := cfg.checkContext(); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("expected fingerprint failure error, got %v", err)
	}
}

func TestSetupFailsWhenDeclaredOutputMissing(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "hi\n")
	sha := r.commit()
	steps := []Step{{Cmd: "echo ok", Reads: []string{"a.txt"}, Outputs: []string{"missing.out"}}}
	report, ok := setupRun(r.dir, sha, steps, r.dir, t.TempDir(), stepEnv(nil), t.TempDir(), 30, "checks", Context{}, nil, nil)
	if ok || len(report) != 1 || report[0]["status"] != "fail" || !strings.Contains(str(report[0], "tail"), "declared output") {
		t.Fatalf("missing setup output should fail closed: ok=%v report=%v", ok, report)
	}
}

func TestNoteAnomalyWritesGitHubStepSummaryInActions(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GITHUB_ACTIONS", "true")
	summary := t.TempDir() + "/summary.md"
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	noteAnomalyGitHub(t.TempDir(), "deadbeef123456", "main", "build:1", "job1", "0123456789abcdef", []M{{"crate": "foo v1.0.0", "reason": "mystery"}})
	got := readText(summary)
	if !strings.Contains(got, "Gate cache anomaly") || !strings.Contains(got, "foo v1.0.0") || !strings.Contains(got, "0123456789abcdef") {
		t.Fatalf("GITHUB_STEP_SUMMARY missing anomaly line: %q", got)
	}
}
