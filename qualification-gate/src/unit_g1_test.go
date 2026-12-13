package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Group 1 of the e2e-to-unit move: rules that were driven through a built gate and its services, checked here by
// calling the request (pipelineRun) in process. The programs a step runs are the e2e suite's own stand-in
// (e2e/testdata/teststep), built once.

var g1Step struct {
	once sync.Once
	path string
	err  error
}

func g1StepBin(t *testing.T) string {
	t.Helper()
	g1Step.once.Do(func() {
		dir, err := os.MkdirTemp("", "gate-g1-step-")
		if err != nil {
			g1Step.err = err
			return
		}
		exe := ""
		if runtime.GOOS == "windows" {
			exe = ".exe"
		}
		g1Step.path = filepath.Join(dir, "teststep"+exe)
		c := exec.Command("go", "build", "-trimpath", "-o", g1Step.path, filepath.Join("e2e", "testdata", "teststep", "main.go"))
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := c.CombinedOutput(); err != nil {
			g1Step.err = fmt.Errorf("%v: %s", err, raw)
		}
	})
	if g1Step.err != nil {
		t.Fatalf("building the stand-in step program: %v", g1Step.err)
	}
	return g1Step.path
}

type g1Box struct {
	*testRepo
	ledger string
	step   string
}

// g1Repo is a repository on a machine of its own whose floor pins the stand-in program as the standard check.
func g1Repo(t *testing.T) *g1Box {
	t.Helper()
	step := g1StepBin(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	raw, err := os.ReadFile(step)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeJSON(p("floor.json"), M{"cmd": []string{step, "pass"}, "sha256": []string{sha256Hex(raw)}})
	return &g1Box{testRepo: r, ledger: filepath.Join(t.TempDir(), "ledger.jsonl"), step: step}
}

func (b *g1Box) cmd(args ...string) string {
	parts := []string{fmt.Sprintf("%q", b.step)}
	for _, a := range args {
		parts = append(parts, fmt.Sprintf("%q", a))
	}
	return strings.Join(parts, " ")
}

// config writes gate.json with the machine's standard check first, unless the map says it has none.
func (b *g1Box) config(cfg map[string]any) {
	b.t.Helper()
	if _, without := cfg["_no_standard"]; without {
		delete(cfg, "_no_standard")
	} else {
		checks := []any{map[string]any{"id": "standard", "standard": true}}
		if list, ok := cfg["checks"].([]map[string]any); ok {
			for _, c := range list {
				checks = append(checks, c)
			}
		}
		cfg["checks"] = checks
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		b.t.Fatal(err)
	}
	b.write(configFile, string(raw))
}

func (b *g1Box) events(kind string) []map[string]any {
	raw, _ := os.ReadFile(b.ledger)
	var out []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && ev["kind"] == kind {
			out = append(out, ev)
		}
	}
	return out
}

// check is `gate check` as a request: the reply, and the checks of Class A without the standard one.
func (b *g1Box) check() (M, []M) {
	b.t.Helper()
	reply := pipelineRun(b.dir, "check", nil, "")
	var checks []M
	if ca, ok := reply["class_a"].(M); ok {
		list, _ := ca["checks"].([]M)
		for _, c := range list {
			if c["id"] != "standard" {
				checks = append(checks, c)
			}
		}
	}
	return reply, checks
}

// -- per-file checks ---------------------------------------------------------------------------------------------

// g1EachFile is five source files and one that is not, under a check that is given the files to look at.
func g1EachFile(t *testing.T) *g1Box {
	t.Helper()
	b := g1Repo(t)
	for i := 0; i < 5; i++ {
		b.write(fmt.Sprintf("src/f%d.rs", i), fmt.Sprintf("fn f%d() {}\n", i))
	}
	b.write("src/notes.md", "not a source file\n")
	b.config(map[string]any{"checks": []map[string]any{{"id": "each", "cmd": b.cmd("each", b.ledger), "reads": []string{"src"}, "files": []string{"*.rs"}}}})
	b.commit()
	return b
}

// seen is the files each run of the check was given.
func (b *g1Box) seen() (runs []string) {
	for _, e := range b.events("each") {
		var files []string
		for _, f := range e["files"].([]any) {
			files = append(files, filepath.ToSlash(f.(string)))
		}
		sort.Strings(files)
		runs = append(runs, fmt.Sprint(files))
	}
	return runs
}

func TestG1PerFileOnlyNewAndChangedFilesAreCheckedAgain(t *testing.T) {
	b := g1EachFile(t)
	reply, checks := b.check()
	if reply["status"] != "pass" || fmt.Sprint(b.seen()) != "[[src/f0.rs src/f1.rs src/f2.rs src/f3.rs src/f4.rs]]" || checks[0]["files"] != "5 of 5" {
		t.Fatalf("the first check: %v; given %v", reply, b.seen())
	}
	b.write("src/f3.rs", "fn f3() { let _ = 1; }\n")
	b.write("src/new.rs", "fn new() {}\n")
	b.commit()
	reply, checks = b.check()
	if seen := b.seen(); seen[len(seen)-1] != "[src/f3.rs src/new.rs]" || checks[0]["files"] != "2 of 6" {
		t.Fatalf("after one file changed and one was added: %v; given %v", reply, seen)
	}
	reply, _ = b.check()
	counts, _ := reply["class_a"].(M)["counts"].(ClassACounts)
	if counts.Ran != 0 || len(b.seen()) != 2 {
		t.Fatalf("the same commit again: %v; given %v", reply, b.seen())
	}
}

func TestG1PerFileAnotherFileTheCheckReadsRechecksEveryFile(t *testing.T) {
	// A file under `reads` that the patterns do not match is an input to every file's result (a lint
	// configuration, say), so changing it rechecks them all.
	b := g1EachFile(t)
	b.check()
	b.write("src/notes.md", "still not a source file\n")
	b.commit()
	reply, checks := b.check()
	if reply["status"] != "pass" || checks[0]["files"] != "5 of 5" || checks[0]["why"] != "changed: src/notes.md" || len(b.seen()) != 2 {
		t.Fatalf("after a file the patterns do not match changed: %v; given %v", reply, b.seen())
	}
}

func TestG1PerFileAFailingFileIsCheckedAgainUntilItPasses(t *testing.T) {
	b := g1EachFile(t)
	b.write("src/f1.rs", "BAD\n")
	b.commit()
	if reply, _ := b.check(); reply["status"] != "class-a-failed" {
		t.Fatalf("one bad file: %v", reply)
	}
	if reply, _ := b.check(); reply["status"] != "class-a-failed" { // no pass was stored: it fails again
		t.Fatalf("the same commit again: %v", reply)
	}
	b.write("src/f1.rs", "fn f1() {}\n")
	b.commit()
	if reply, _ := b.check(); reply["status"] != "pass" {
		t.Fatalf("after the fix: %v", reply)
	}
}
