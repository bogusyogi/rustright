package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Rule-level checks that were end-to-end tests (fixes_test.go, floor_test.go): a whole request, Class A and the
// queue's door, run in this process by pipelineRun with no service, no broker and no waiting. The checks and the
// floor's program are this test program itself, called as `<exe> _g5 <command> ...` (g5Helper below).

func init() {
	if len(os.Args) > 2 && os.Args[1] == "_g5" {
		os.Exit(g5Helper(os.Args[2:]))
	}
}

// g5Helper is what a check or the floor's program runs as: lint <ledger> <files...> (a per-file check that fails
// every file when policy/mode says strict), floor <ledger>, mark <ledger> <word>, edit <file> <text>, pass.
func g5Helper(args []string) int {
	mark := func(path, word string) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString(word + "\n")
			_ = f.Close()
		}
	}
	switch args[0] {
	case "lint":
		mark(args[1], "lint")
		if mode, _ := os.ReadFile(filepath.Join("policy", "mode")); strings.TrimSpace(string(mode)) == "strict" {
			return 1
		}
	case "floor":
		mark(args[1], "floor")
	case "mark":
		mark(args[1], args[2])
	case "edit":
		if os.WriteFile(args[1], []byte(args[2]+"\n"), 0o644) != nil {
			return 1
		}
	}
	return 0
}

func g5Cmd(args ...string) string {
	exe, _ := os.Executable()
	parts := []string{shellQuote(exe), "_g5"}
	for _, a := range args {
		parts = append(parts, shellQuote(filepath.ToSlash(a)))
	}
	return strings.Join(parts, " ")
}

func g5Count(ledger, word string) int {
	return strings.Count("\n"+readText(ledger), "\n"+word+"\n")
}

// g5Floor pins program (this test program unless another is named) as the machine's standard check, run as
// `<program> _g5 floor <ledger>`, with its digest as it is on the disk now.
func g5Floor(t *testing.T, program, ledger string) {
	t.Helper()
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	g5FloorWith(t, program, sha256Hex(raw), ledger)
}

func g5FloorWith(t *testing.T, program, sum, ledger string) {
	t.Helper()
	if err := writeJSON(p("floor.json"), M{"cmd": []string{program, "_g5", "floor", filepath.ToSlash(ledger)}, "sha256": []string{sum}}); err != nil {
		t.Fatal(err)
	}
}

// g5List is a step list as a migrated app's is: the standard check first.
func g5List(checks []M, workspaces []M) string {
	raw, _ := json.Marshal(M{"checks": append([]M{{"id": "standard", "standard": true}}, checks...), "workspaces": workspaces})
	return string(raw)
}

// g5Home gives the test a gate home of its own, with a floor that runs this program, and returns the floor's ledger.
func g5Home(t *testing.T) (ledger string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	exe, _ := os.Executable()
	ledger = filepath.Join(t.TempDir(), "floor-ledger")
	g5Floor(t, exe, ledger)
	return ledger
}

// g5Checks is the app's own checks of a Class A reply, and how many of them were cached, ran, failed: the standard
// check, which admission runs first and Class A answers from that run, is left out.
func g5Checks(t *testing.T, reply M) (checks []M, cached, ran, failed int) {
	t.Helper()
	classA, _ := reply["class_a"].(M)
	rows, _ := classA["checks"].([]M)
	for _, row := range rows {
		if row["id"] == "standard" {
			continue
		}
		checks = append(checks, row)
		switch row["status"] {
		case "cached":
			cached++
		case "pass":
			ran++
		case "fail":
			ran, failed = ran+1, failed+1
		}
	}
	return
}

func g5Commit(r *testRepo, rel, text string) string {
	r.write(rel, text)
	return r.commit()
}

func TestG5AChangedPolicyFileIsNotAnsweredWithAStalePass(t *testing.T) {
	// 0.4.0 answered the second run "cached pass": the per-file record left out every file the check reads
	// other than the matched ones.
	ledger := g5Home(t)
	r := newRepo(t)
	r.write("policy/mode", "ok\n")
	r.write("src/a.txt", "one\n")
	r.write("src/b.txt", "two\n")
	r.write(configFile, g5List([]M{{"id": "lint", "cmd": g5Cmd("lint", ledger+".lint"), "reads": []string{"src", "policy"}, "files": []string{"*.txt"}}}, nil))
	r.commit()
	if reply := pipelineRun(r.dir, "check", nil, ""); reply["status"] != "pass" {
		t.Fatalf("the first check: %v", reply)
	}
	g5Commit(r, "policy/mode", "strict\n") // the policy now fails every file; no source changed
	reply := pipelineRun(r.dir, "check", nil, "")
	checks, cached, _, _ := g5Checks(t, reply)
	if reply["status"] != "class-a-failed" || len(checks) != 1 || checks[0]["files"] != "2 of 2" || cached != 0 {
		t.Fatalf("a changed policy file was answered from the old pass: %v", reply)
	}
	g5Commit(r, "policy/mode", "ok\n") // back to the first policy
	reply = pipelineRun(r.dir, "check", nil, "")
	if _, _, ran, _ := g5Checks(t, reply); reply["status"] != "pass" || ran != 0 {
		t.Fatalf("the first policy again: %v", reply)
	}
}

func TestG5AQueuedJobIsNotRefusedBecauseAnotherCommitWasChecked(t *testing.T) {
	// 0.4.0 kept only the latest commit's files in the per-file record, so the job queued for the first commit
	// was refused at the broker's door with class-a-not-passed. The door is classAPassed.
	ledger := g5Home(t)
	r := newRepo(t)
	r.write("src/a.txt", "one\n")
	r.write("src/b.txt", "two\n")
	r.write(configFile, g5List([]M{{"id": "lint", "cmd": g5Cmd("lint", ledger+".lint"), "reads": []string{"src"}, "files": []string{"*.txt"}}},
		[]M{{"id": "ws", "dir": "src", "reads": []string{"src"}, "b": []string{g5Cmd("mark", ledger+".b", "b")}}}))
	first := r.commit()
	reply := pipelineRun(r.dir, "b", nil, "")
	if reply["status"] != "queued" {
		t.Fatalf("the first request: %v", reply)
	}
	g5Commit(r, "src/a.txt", "one, edited\n") // a second commit, checked while the first job waits
	second := pipelineRun(r.dir, "check", nil, "")
	if second["status"] != "pass" {
		t.Fatalf("the second commit's check: %v", second)
	}
	for _, sha := range []string{first, r.git("rev-parse", "HEAD")} {
		cfg, _, err := resolveConfig(r.dir, sha)
		if err != nil {
			t.Fatal(err)
		}
		if !classAPassed(r.dir, sha, cfg) {
			t.Fatalf("the broker's door would refuse commit %s with class-a-not-passed", sha[:8])
		}
	}
	if queued := namesIn(p("queue"), ".json"); len(queued) != 1 {
		t.Fatalf("the job queued for the first commit: %v", queued)
	}
}

func g5EditConfig(ledger, runs string) string {
	pass := func(id, dir string) M {
		return M{"id": id, "reads": []string{dir}, "cmd": g5Cmd("mark", ledger+".x", id)}
	}
	return g5List([]M{
		{"id": "fixer", "reads": []string{"ws1"}, "cmd": g5Cmd("edit", "ws1/src.txt", "rewritten by a check")},
		{"id": "counted", "reads": []string{"docs"}, "cmd": g5Cmd("mark", runs, "ran")},
		pass("ws1-clean", "ws1"), pass("ws2-clean", "ws2"), pass("docs", "docs"),
	}, []M{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{g5Cmd("mark", ledger+".b", "b")}}})
}

func TestG5ACheckThatEditsATrackedFileFailsAndNoCheckIsRunTwice(t *testing.T) {
	// G2: each check runs once in a request. When files were edited, every check of that run fails and stores
	// no pass; none is run again to find which check did it.
	ledger := g5Home(t)
	runs := filepath.Join(t.TempDir(), "runs")
	r := newRepo(t)
	r.write("ws1/src.txt", "ws1 ok\n")
	r.write("ws2/src.txt", "ws2 ok\n")
	r.write("docs/readme.txt", "docs ok\n")
	r.write(configFile, g5EditConfig(ledger, runs))
	r.commit()
	reply := pipelineRun(r.dir, "b", nil, "")
	if reply["status"] != "class-a-failed" {
		t.Fatalf("a check edited a tracked file: %v", reply)
	}
	if got := readText(runs); got != "ran\n" { // once, not again to name the editor
		t.Fatalf("the counted check ran: %q", got)
	}
	checks, _, _, _ := g5Checks(t, reply)
	byID := map[string]M{}
	for _, c := range checks {
		byID[str(c, "id")] = c
	}
	for _, id := range []string{"fixer", "counted", "ws1-clean", "ws2-clean", "docs"} {
		if byID[id]["status"] != "fail" || fmt.Sprint(byID[id]["edited"]) != "[ws1/src.txt]" {
			t.Fatalf("check %s after the edit: %v", id, byID[id])
		}
	}
	if tail := str(byID["fixer"], "tail"); !strings.Contains(tail, "must leave tracked files") {
		t.Fatalf("the fixer's log does not say why: %q", tail)
	}
	if jobs, _ := reply["jobs"].([]M); len(jobs) != 0 || len(namesIn(p("queue"), ".json")) != 0 {
		t.Fatalf("a job was queued: %v", reply["jobs"])
	}
	// the copy was put back, and the developer's repository never touched
	copies, _ := filepath.Glob(filepath.Join(p("builds"), "*", "check-src", "ws1", "src.txt"))
	for _, path := range append(copies, filepath.Join(r.dir, "ws1", "src.txt")) {
		if got := readText(path); got != "ws1 ok\n" {
			t.Fatalf("%s is not as committed: %q", path, got)
		}
	}
	if len(copies) != 1 || r.git("status", "--porcelain") != "" {
		t.Fatalf("the copy: %v; the repository: %q", copies, r.git("status", "--porcelain"))
	}
	// no pass was stored for any of them, so all run and fail again
	again := pipelineRun(r.dir, "check", nil, "")
	if _, cached, _, _ := g5Checks(t, again); again["status"] != "class-a-failed" || cached != 0 {
		t.Fatalf("the same request again: %v", again)
	}
	if got := readText(runs); got != "ran\nran\n" {
		t.Fatalf("the counted check ran: %q", got)
	}
	if said := g5Printed(func() { printRun(again) }); !strings.Contains(said, "changed tracked files") {
		t.Fatalf("the plain answer does not say what happened: %s", said)
	}
}

func TestG5ASingleCheckThatEditsATrackedFileFails(t *testing.T) {
	g5Home(t)
	r := newRepo(t)
	r.write("a.txt", "as committed\n")
	r.write(configFile, g5List([]M{{"id": "fixer", "cmd": g5Cmd("edit", "a.txt", "rewritten by a check")}}, nil))
	r.commit()
	reply := pipelineRun(r.dir, "check", nil, "")
	checks, _, _, _ := g5Checks(t, reply)
	if reply["status"] != "class-a-failed" || len(checks) != 1 || fmt.Sprint(checks[0]["edited"]) != "[a.txt]" {
		t.Fatalf("a single check edited a tracked file: %v", reply)
	}
}

// g5Printed is what fn writes to standard output.
func g5Printed(fn func()) string {
	rd, wr, err := os.Pipe()
	if err != nil {
		return ""
	}
	stdout := os.Stdout
	os.Stdout = wr
	done := make(chan string)
	go func() {
		raw, _ := io.ReadAll(rd)
		done <- string(raw)
	}()
	func() {
		defer func() { os.Stdout = stdout }()
		fn()
	}()
	_ = wr.Close()
	return <-done
}

func TestG5TheCommitsListIsInForceAndACommitWithoutOneIsRefused(t *testing.T) {
	ledger := g5Home(t)
	r := newRepo(t)
	r.write("ws1/src.txt", "ws1 ok\n")
	r.write(configFile, g5List([]M{{"id": "app", "reads": []string{"ws1"}, "cmd": g5Cmd("mark", ledger, "app")}}, nil))
	r.commit()
	reply := pipelineRun(r.dir, "check", nil, "")
	if reply["status"] != "pass" || reply["steps_from"] != "commit: gate.json" {
		t.Fatalf("the commit's own list: %v", reply)
	}
	r.git("rm", "-q", configFile)
	r.git("commit", "-q", "-m", "no step list")
	ran := readText(ledger) + readText(ledger+".x")
	reply = pipelineRun(r.dir, "check", nil, "")
	if reply["status"] != "no-config" || !strings.Contains(fmt.Sprint(reply["error"]), "no gate.json in the commit") || readText(ledger)+readText(ledger+".x") != ran {
		t.Fatalf("a commit with no step list: %v", reply)
	}
}
