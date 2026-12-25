package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// P099 (the proof that TestJourneyOneMachineManyProfiles gave): a program running from the installed file keeps running when a new
// one replaces it, on every system. The running program is a copy of this test binary that sleeps; the replaced file is dst itself.
func TestP099ReplaceWhileRunning(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "gate"+exeSuffix)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	run := exec.Command(dst, "-test.run=^TestP099Sleeper$")
	run.Env = append(os.Environ(), "GATE_P099_SLEEP=1")
	if err := run.Start(); err != nil {
		t.Fatalf("start the installed program: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- run.Wait() }()
	defer func() {
		_ = run.Process.Kill()
		<-done
	}()
	cand := filepath.Join(dir, "candidate")
	if err := os.WriteFile(cand, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp, err := stageBinary(cand, dst)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := replaceBinary(tmp, dst); err != nil {
		t.Fatalf("replace while it runs: %v", err)
	}
	select {
	case <-done:
		t.Fatal("the program running from the replaced file exited")
	case <-time.After(500 * time.Millisecond):
	}
	if got := readText(dst); got != "new program" {
		t.Fatalf("installed bytes are %q, want the candidate's", got)
	}
	if left, _ := filepath.Glob(dst + ".tmp.*"); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// The program TestP099ReplaceWhileRunning runs from the installed file: it sleeps while asked to, and is a plain pass otherwise.
func TestP099Sleeper(t *testing.T) {
	if os.Getenv("GATE_P099_SLEEP") == "" {
		return
	}
	time.Sleep(120 * time.Second)
}

// P038: the contract's routes answer --help with the usage and exit 0: check (preflight), compile (build) and ci-only (remote) included.
func TestP038(t *testing.T) {
	for _, verb := range []string{"check", "compile", "ci-only"} {
		if code := cliMain([]string{verb, "--help"}); code != exitOK {
			t.Errorf("gate %s --help: exit %d, want 0", verb, code)
		}
	}
}

// P164: a required test with two rows that disagree is no pass, whichever row came last; rows that agree and pass still pass.
func TestP164(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const rkey, tree = "k", "T"
	required := func() map[string]bool { return map[string]bool{"app\x00t": true} }
	record := func(rows ...M) {
		path := resultFile(rkey, tree, "test")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(path, M{"tree": tree, "build_digest": resultDigest(rkey, tree, "build"), "outcomes": rows}); err != nil {
			t.Fatal(err)
		}
	}
	row := func(status string) M { return M{"workspace": "app", "name": "t", "status": status} }
	record(row("pass"), row("fail"))
	if got := testsStatus(rkey, tree, required()); got == "pass" {
		t.Errorf("pass then fail for one test: %q, want no pass", got)
	}
	record(row("fail"), row("pass"))
	if got := testsStatus(rkey, tree, required()); got == "pass" {
		t.Errorf("fail then pass for one test: %q, want no pass", got)
	}
	record(row("pass"), row("pass"))
	if got := testsStatus(rkey, tree, required()); got != "pass" {
		t.Errorf("two passing rows: %q, want pass", got)
	}
}

// captureStdout is what run prints to standard output.
func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	run()
	os.Stdout = saved
	_ = w.Close()
	said, _ := io.ReadAll(r)
	return string(said)
}

// P150 (guard): a stamped gate's version line names its commit; the stamp is set as -X main.commit does.
func TestP150VersionCarriesItsCommit(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	saved := commit
	commit = sha
	defer func() { commit = saved }()
	out := captureStdout(t, func() { cliMain([]string{"version"}) })
	if !regexp.MustCompile(`^simple-gate \d+\.\d+\.\d+ [0-9a-f]{40}\n$`).MatchString(out) || !strings.Contains(out, sha) {
		t.Errorf("version of a stamped gate: %q", out)
	}
}

// P150 (guard): a gate without a stamp says so, or names the revision its build information holds.
func TestP150UnstampedGateSaysSo(t *testing.T) {
	saved := commit
	commit = ""
	defer func() { commit = saved }()
	out := captureStdout(t, func() { cliMain([]string{"version"}) })
	if !strings.HasPrefix(out, "simple-gate "+version+" ") {
		t.Errorf("version of an unstamped gate: %q", out)
	}
	if !strings.Contains(out, "unknown (built without its commit") && !regexp.MustCompile(`[0-9a-f]{40}`).MatchString(out) {
		t.Errorf("an unstamped gate names no commit: %q", out)
	}
}

// P135 (guard): the repository's own .gitignore keeps the four tool folders out of a commit, so a build from a committed copy is not "with changes".
func TestP135ToolFoldersAreIgnored(t *testing.T) {
	root, err := os.ReadFile(filepath.Join("..", "..", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	r.write(".gitignore", string(root))
	for _, f := range []string{".legion/x", ".rightkit/x", "node_modules/x", "target/x"} {
		r.write(f, "tool\n")
	}
	r.write("main.txt", "kept\n")
	r.commit()
	if got := r.git("ls-files"); strings.Contains(got, ".legion/") || strings.Contains(got, ".rightkit/") || strings.Contains(got, "node_modules/") || strings.Contains(got, "target/") {
		t.Errorf("a tool folder was committed:\n%s", got)
	}
}
