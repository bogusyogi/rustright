package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReuseStopsAtFirstFailedPredicate(t *testing.T) {
	for _, tc := range []struct {
		record M
		want   string
	}{
		{nil, "record_missing_or_unreadable"},
		{M{"key": "old", "status": "pass"}, "key_mismatch"},
		{M{"key": "k", "status": "fail"}, "record_not_pass"},
		{M{"key": "k", "status": "pass"}, "revision_mismatch"},
	} {
		got := cacheRecordDecision(tc.record, "k", func(M) bool {
			if tc.want != "revision_mismatch" {
				t.Fatal("unexpected revision read")
			}
			return false
		})
		if got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
	for _, tc := range []struct {
		record              string
		setup, runner       bool
		reject, want, calls string
	}{
		{"key_mismatch", false, true, "", "key_mismatch", ""},
		{"hit", false, true, "", "setup_invalid", ""},
		{"hit", true, true, "a", "target_key_mismatch", "a"},
		{"hit", true, true, "b", "test_executables_not_kept", "ab"},
		{"hit", true, true, "c", "outputs_not_stored", "abc"},
		{"hit", true, false, "c", "outputs_not_stored", "c"},
		{"hit", true, true, "", "hit", "abc"},
	} {
		calls := ""
		probe := func(id string) func() bool { return func() bool { calls += id; return id != tc.reject } }
		if got := reuseDecision(tc.record, tc.setup, tc.runner, probe("a"), probe("b"), probe("c")); got != tc.want || calls != tc.calls {
			t.Fatal(tc, got, calls)
		}
	}
}

func TestGateDecisionIsNotCargoForecast(t *testing.T) {
	h := pendingObserver()
	span := h.stage("b", "ws", h.native, 0)
	step := planStep{Class: "b", Key: strings.Repeat("a", 64), Run: true}
	before := digestOf(step)
	step.cacheReason = "target_key_mismatch"
	if digestOf(step) != before {
		t.Fatal("observation changed plan identity")
	}
	span.stepInputs(step)
	span.finish(M{"status": "not-run", "key": step.Key})
	d := h.pending[len(h.pending)-1].data
	if d["reason"] != step.cacheReason || d["planned_cache_hit"] != false || d["expected_cache"] != "unknown" || d["recorded_status"] != "not-run" {
		t.Fatal(d)
	}
}

func TestRegistrySeparatesFailuresFromNeverStarted(t *testing.T) {
	h := pendingObserver()
	start := h.started
	end := start.Add(10 * time.Second)
	h.pinRegistry("attempt", start, end, map[string]*pinRequest{
		"one":   {source: "crate", began: start, ended: start.Add(time.Second)},
		"two":   {source: "crate", began: start, ended: end, published: published{why: "private detail"}},
		"three": {source: "crate"},
		"four":  {source: "go", began: start, ended: start.Add(2 * time.Second)},
	}, context.DeadlineExceeded)
	if len(h.pending) != 2 {
		t.Fatal(len(h.pending))
	}
	for _, e := range h.pending {
		d := e.data
		if e.kind != "gate.input.observed" || d["occurrence"] != "attempt" || d["completed"] != 1 || strings.Contains(string(encodeJSON(d)), "private") {
			t.Fatal(d)
		}
		switch d["role"] {
		case "crate":
			if d["input_count"] != 3 || d["failed"] != 1 || d["unrun"] != 1 || d["elapsed_ms"] != float64(10000) || d["reason"] != "shared_deadline" {
				t.Fatal(d)
			}
		case "go":
			if d["input_count"] != 1 || d["elapsed_ms"] != float64(2000) || d["reason"] != nil {
				t.Fatal(d)
			}
		default:
			t.Fatal(d)
		}
	}
}

func TestDiscoveryFailureBeforePreflight(t *testing.T) {
	old := history
	defer func() { history = old }()
	history = pendingObserver()
	doc := checkPins(t.TempDir(), "invalid-revision")
	if doc["status"] != "not-checked" || len(history.pending) != 1 {
		t.Fatal(doc, len(history.pending))
	}
	d := history.pending[0].data
	if d["input_kind"] != "pin_discovery" || d["status"] != "list_failed" || d["elapsed_ms"] == nil {
		t.Fatal(d)
	}
}

func TestPrewarmRequiresMatchingImmutableTree(t *testing.T) {
	r := newRepo(t)
	r.write("app/Cargo.toml", "[package]\nname = \"old\"\nversion = \"0.1.0\"\n")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{Dir: "."}
	r.write("app/Cargo.toml", "[package]\nname = \"new\"\nversion = \"0.1.0\"\n")
	next := r.commit()
	changed, err := treeOf(r.dir, next)
	if err != nil {
		t.Fatal(err)
	}
	if warmMembers(r.dir, "HEAD", tree, tree, ws) || warmMembers(r.dir, sha, tree, changed, ws) {
		t.Fatal("accepted movable or mismatched input")
	}
	if !warmMembers(r.dir, sha, tree, tree, ws) {
		t.Fatal("matching tree not prepared")
	}
	if got := packageMembers(r.dir, sha, ws); got["old"] != "app" || len(got) != 1 {
		t.Fatal(got)
	}
	if got := packageMembers(r.dir, next, ws); got["new"] != "app" || len(got) != 1 {
		t.Fatal(got)
	}
}

func TestPreparationIsNotStageWork(t *testing.T) {
	h := pendingObserver()
	h.preparation(M{"id": h.native, "workspace": "ws", "repo": "private/path"}, "member_claim", time.Now(), "complete")
	e := h.pending[0]
	if e.kind != "gate.input.observed" || e.data["job_id"] != h.native || e.data["role"] != "member_claim" || e.data["workspace"] != nil || e.data["repo"] != nil || e.data["elapsed_ms"] == nil {
		t.Fatal(e)
	}
}

func TestMachinePreflightStillRevalidates(t *testing.T) {
	r := stageRun{cfg: &Config{Checks: []Check{{Workspace: "app", ID: "release-required"}}}, asked: []string{"app"}}
	if reason := r.preflightDecision(); reason != "machine_revalidation" {
		t.Fatal(reason)
	}
}

func TestMalformedMemberNeverWarmsLockedSubset(t *testing.T) {
	r := newRepo(t)
	r.write("valid/Cargo.toml", "[package]\nname = \"valid\"\nversion = \"0.1.0\"\n")
	r.write("broken/Cargo.toml", "[package\n")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{Dir: "."}
	for range 2 {
		if warmMembers(r.dir, sha, tree, tree, ws) {
			t.Fatal("partial answer marked ready")
		}
		if got := packageMembers(r.dir, sha, ws); len(got) != 1 || got["valid"] != "valid" {
			t.Fatal(got)
		}
		if _, ok := fixedAnswers.Load(strings.Join([]string{"members", r.dir, tree, "."}, "\x00")); ok {
			t.Fatal("partial answer cached")
		}
	}
}

func TestWorkspaceDotPairCannotRejectPreparation(t *testing.T) {
	h := pendingObserver()
	ws := Workspace{ID: "app..nested"}
	cfg := &Config{Workspaces: []Workspace{ws}}
	h.snapshot(&stageRun{cfg: cfg}, []string{ws.ID})
	h.selection([]*Workspace{&ws})
	span := h.stage("b", ws.ID, h.native, 0)
	span.finish(M{"status": "pass"})
	h.preparation(M{"id": h.native, "workspace": ws.ID}, "folder_enter", time.Now(), "complete")
	for _, e := range h.pending {
		if strings.Contains(string(encodeJSON(e.data)), ws.ID) {
			t.Fatal(e)
		}
	}
	if h.pending[len(h.pending)-1].data["job_id"] != h.native {
		t.Fatal("lost job identity")
	}
}

func TestWarmDuplicateMemberStillExcluded(t *testing.T) {
	r := newRepo(t)
	for _, dir := range []string{"app", "fixture"} {
		r.write(dir+"/Cargo.toml", "[package]\nname = \"shared\"\nversion = \"0.1.0\"\n")
	}
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{Dir: "."}
	if !warmMembers(r.dir, sha, tree, tree, ws) {
		t.Fatal("valid tree refused")
	}
	if got := packageMembers(r.dir, sha, ws); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestMissingMemberBlobDoesNotPublish(t *testing.T) {
	r := newRepo(t)
	r.write("app/Cargo.toml", "[package]\nname = \"missing_blob_case\"\nversion = \"0.1.0\"\n# "+digestOf(r.dir)+"\n")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(r.git("rev-parse", sha+":app/Cargo.toml"))
	if !historySHA.MatchString(id) {
		t.Fatal(id)
	}
	path := filepath.Join(r.dir, ".git", "objects", id[:2], id[2:])
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{Dir: "."}
	if warmMembers(r.dir, sha, tree, tree, ws) {
		t.Fatal("missing blob marked ready")
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	if got := packageMembers(r.dir, sha, ws); got["missing_blob_case"] != "app" {
		t.Fatal(got)
	}
}
