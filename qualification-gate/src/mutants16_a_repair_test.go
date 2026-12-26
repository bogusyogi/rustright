package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// Unnoticed breaks 16-A (#50, #51, #54): a panic in a check leaves a log line, exit 1 and the reason "panicked".
func TestMutants16APanicInACheckIsItsOwnFail(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}}, Checks: []Check{
		{ID: "boom", Workspace: "app", Cmd: "echo never", Reads: []string{"."}},
	}}
	beforeCheck = func(item *planItem) {
		if item.check.ID == "boom" {
			panic("injected")
		}
	}
	defer func() { beforeCheck = nil }()
	doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60)
	if err != nil {
		t.Fatalf("a panic in one check became an error of the run: %v", err)
	}
	rows, _ := doc["checks"].([]M)
	if len(rows) != 1 {
		t.Fatalf("%d check rows, want 1", len(rows))
	}
	row := rows[0]
	if row["status"] != "fail" || row["reason"] != "panicked" || row["exit"] != 1 {
		t.Errorf("a panicking check: status %v, reason %v, exit %v; want fail, panicked, 1", row["status"], row["reason"], row["exit"])
	}
	if log := readText(str(row, "log")); !strings.Contains(log, "gate: the check panicked: injected") {
		t.Errorf("the log of a panicking check does not say so: %q", log)
	}
}

// Unnoticed break 16-A (#47): a file outside the folder keeps its path with ../; a file that only shares a prefix with it is outside.
func TestMutants16ARelToFolderOutsideTheFolderKeepsItsPath(t *testing.T) {
	if got := relToFolder("/a", "/a/b/x.rs"); got != "b/x.rs" {
		t.Errorf("a file in the folder /a: %q, want b/x.rs", got)
	}
	if got := relToFolder("/a", "/bb/b/x.rs"); !strings.HasPrefix(got, "../") {
		t.Errorf("a file outside the folder /a: %q, want a path that starts with ../", got)
	}
}

// Unnoticed break 16-A (#13): the command line of a shared fmt run is at most 8000 characters (20 + (4 + len) per crate): 8000 fits, 8001 does not.
func TestMutants16AFmtBatchesCutAboveTheLineLimit(t *testing.T) {
	item := func(crate string) *planItem {
		return &planItem{check: &Check{ID: "fmt-" + crate, Dir: ".", Cmd: "cargo fmt -p " + crate + " -- --check"}}
	}
	for _, c := range []struct{ long, batches int }{{7971, 1}, {7972, 2}} {
		todo := []*planItem{item(strings.Repeat("a", c.long)), item("b")}
		if got := len(fmtBatches(todo, []int{0, 1})); got != c.batches {
			t.Errorf("crates of %d and 1 characters made %d batches, want %d", c.long, got, c.batches)
		}
	}
}

// Unnoticed break 16-A (#12): a check whose folder is not there is exit 127, the tool-missing code, and runs nothing.
func TestMutants16ARunCheckOfAMissingFolderIs127(t *testing.T) {
	item := &planItem{check: &Check{ID: "gone", Dir: "missing", Cmd: "true"}}
	if got := runCheck(t.TempDir(), item, t.TempDir(), Env{}, now()+60); got.code != 127 {
		t.Errorf("a check in a folder that is not there: exit %d, want 127", got.code)
	}
}

// Unnoticed breaks 16-A (#375, #376, #377): passed, failed and filtered out are each read from their own column; ignored is counted as ignored.
func TestMutants16ATestTotalsCountEachColumn(t *testing.T) {
	if problem, _ := testsRan("test result: ok. 2 passed; 0 failed; 1 ignored; 0 measured; 0 filtered out\n"); problem != "" {
		t.Errorf("two passed tests and one ignored with no reason: %q, want no problem", problem)
	}
	if problem, _ := testsRan("test result: ok. 0 passed; 2 failed; 0 ignored; 0 measured; 3 filtered out\n"); problem != "" {
		t.Errorf("two failed tests and three filtered out: %q, want no problem", problem)
	}
	if problem, _ := testsRan("test result: ok. 0 passed; 0 failed; 2 ignored; 0 measured; 3 filtered out\n"); !strings.Contains(problem, "5 test(s) were left out") {
		t.Errorf("two ignored and three filtered out: %q, want 5 left out", problem)
	}
}

// Unnoticed break 16-A (#11): a check or test pass is keyed by schema 6 (what a pass now says, P120 and P165). Pinned here: a change of the
// schema is a change of which stored passes are kept, so it must be made on purpose.
func TestMutants16ACacheKeyOfACheckIsSchemaSix(t *testing.T) {
	inputs := [][2]string{{"a", "1"}}
	for _, kind := range []string{"check", "test"} {
		want := digestOf(struct {
			Schema int         `json:"schema"`
			Kind   string      `json:"kind"`
			ID     string      `json:"id"`
			Cmd    string      `json:"cmd"`
			Inputs [][2]string `json:"inputs"`
			Extra  any         `json:"extra"`
		}{6, kind, "id", "cmd", sortedPairs(inputs), nil})
		if got := cacheKey(kind, "id", "cmd", inputs, nil); got != want {
			t.Errorf("the key of a %s is not the schema-6 key", kind)
		}
	}
}

// Unnoticed break 16-A (#264): a refusal asked for as JSON prints the refusal as JSON on stdout, with exit 2.
func TestMutants16ARefusedWithJSONPrintsTheRefusal(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = write
	code := refused(&parsed{flag: map[string]bool{"json": true}}, errors.New("the stage has a reason"))
	os.Stdout = saved
	_ = write.Close()
	out, _ := io.ReadAll(read)
	_ = read.Close()
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("a refusal asked for as JSON printed no JSON: %q (%v)", out, err)
	}
	if doc["status"] != "refused" || doc["error"] != "the stage has a reason" || code != exitUsage {
		t.Errorf("the JSON refusal %v and exit %d; want status refused, its reason, exit %d", doc, code, exitUsage)
	}
}

// Unnoticed break 16-A (#267): a stored preflight pass of this commit and tree is taken by preflightInTurn, which answers true and no error.
func TestMutants16AStoredPreflightPassIsTakenByPreflightInTurn(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true,
		Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60}},
		Checks:     []Check{{ID: "c", Workspace: "app", Cmd: "true", Reads: []string{"."}}}}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	stage := func() *stageRun {
		return &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: []string{"app"}, asked: []string{"app"}}
	}
	if err := stage().runPreflight(); err != nil {
		t.Fatal(err)
	}
	if ok, err := stage().preflightInTurn(false); err != nil || !ok {
		t.Errorf("a stored preflight pass of this commit was not taken: ok %v, error %v", ok, err)
	}
}

// Unnoticed breaks 16-A (#233, #230): a workspace's tags are read from the build script at its own path, and only from the files of its one read.
func TestMutants16ATagsOfAWorkspaceAreReadFromItsOwnFiles(t *testing.T) {
	r := newRepo(t)
	r.write("app/build.rs", "fn main() {}\n")
	r.write("app/src.txt", "x\n")
	r.write("other/build.rs", "// git describe --tags\nfn main() {}\n")
	sha := r.commit()
	digest, err := workspaceTagsDigest(r.dir, sha, &Workspace{ID: "app", Dir: "app", Reads: []string{"app"}})
	if err != nil || digest != "" {
		t.Errorf("a workspace whose build script reads no tags: digest %q, error %v; want no digest and no error", digest, err)
	}
}

// Unnoticed break 16-A (#16): a fmt check alone in its folder is no group and runs in no shared run. The break reads the folder of the
// group from its second member, which a group of one does not have, so this check panics.
func TestMutants16ALoneFmtCheckIsNotShared(t *testing.T) {
	item := &planItem{check: &Check{ID: "fmt-a", Dir: ".", Cmd: "cargo fmt -p a -- --check", Reads: []string{"a"}}}
	out := runFmtTogether(t.TempDir(), []*planItem{item}, t.TempDir(), Env{}, now()+60, make([]time.Time, 1), make([]time.Time, 1))
	if len(out) != 0 {
		t.Errorf("a lone fmt check was settled by a shared run: %d outcomes", len(out))
	}
}
