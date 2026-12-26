package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Break 85 (cli.go:705): a program that cannot be read is an error, not a staged file with no name.
func TestMutants16EStagingAMissingProgramIsAnError(t *testing.T) {
	dir := t.TempDir()
	name, err := stageBinary(filepath.Join(dir, "missing"), filepath.Join(dir, "gate"))
	if err == nil {
		_ = os.Remove(name)
		t.Fatalf("a program that does not exist was staged as %q", name)
	}
}

// Break 83 (cli.go:696): an install that cannot replace the file is an error, never reported as installed. On Linux the replace
// is reached and fails; on macOS and Windows the unsigned test program is refused before the replace, which also reports no install.
func TestMutants16EInstallOntoAFolderIsNotDone(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "gate")
	if err := os.MkdirAll(filepath.Join(dst, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused, err := installSelf(dst)
	if refused == "" && err == nil {
		t.Errorf("an install onto a folder reads as done")
	}
}

// Break 94 (cli.go:730): off Windows a replaced program leaves no old copy behind; on Windows the old copy is moved aside first.
func TestMutants16EReplaceLeavesNoOldCopyOffWindows(t *testing.T) {
	dir := t.TempDir()
	dst, tmp := filepath.Join(dir, "gate"), filepath.Join(dir, "candidate")
	if err := os.WriteFile(dst, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(tmp, dst); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "new program" {
		t.Fatalf("installed bytes are %q (%v), want the candidate's", got, err)
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(dst + ".old"); err == nil {
			t.Errorf("a replaced program left %s.old behind", dst)
		}
	}
}

// Break 97 (cli.go:769): a codesign that fails on its own says what it said, not that it ran out of time. The file is not signed,
// so codesign (or its missing program) fails at once, long before its 60 seconds.
func TestMutants16ECodesignFailureSaysWhatItSaid(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gate")
	if err := os.WriteFile(file, []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	said := codesignProblem(file)
	if said == "" || strings.Contains(said, "ran out of time") {
		t.Errorf("a codesign that failed at once was reported as %q", said)
	}
}

// Break 226 (lints.go:39): the joint lint asks the plan as a runner does. A stored pass the target does not hold is run again,
// so the crate joins the joint lint; with runner false the stored pass alone would skip it.
func TestMutants16ELintJoinsAStoredPassThatIsNotBuilt(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	r := newRepo(t)
	r.write("src.txt", "x\n")
	sha := r.commit()
	cfg, err := parseConfig(`{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "core", "dir": ".", "reads": ["src.txt"], `+
		`"b": ["cargo clippy -p core --all-targets --no-deps --locked --release -- -D warnings"]}]}`, "plan.json")
	if err != nil {
		t.Fatal(err)
	}
	ws := &cfg.Workspaces[0]
	first, err := workspacePlan(r.dir, sha, cfg, ws, "build", true)
	if err != nil {
		t.Fatal(err)
	}
	cachePut(first[0].Key, "b", ws.ID, sha, "", 1, first[0].Cmd, nil, nil)
	run := &stageRun{repo: r.dir, sha: sha, cfg: cfg}
	jobs := []M{{}}
	run.lintTogether("build", []*Workspace{ws}, jobs)
	if jobs[0]["lint_with"] == nil {
		t.Errorf("a crate whose stored pass is not built did not join the joint lint")
	}
}
