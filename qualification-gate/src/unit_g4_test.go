package main

// Group 4 of the e2e-to-unit move: the rules that setup_test.go, integrity_test.go, regressions_test.go and
// steps_test.go held through real services are asserted here in one process. A request is pipelineRun, a job is
// execute, and the commands a step list names are this test program, started as a step (g4Cmd), so no service,
// broker or runner is started and nothing waits on a clock.

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const g4Mode = "g4step"

func g4Q(s string) string { return fmt.Sprintf("%q", s) }

// g4Cmd is the command a step list names: this test program, running TestG4StepProgram as the stand-in step.
func g4Cmd(args ...string) string {
	exe, _ := os.Executable()
	parts := []string{g4Q(exe), g4Q("-test.run=TestG4StepProgram"), g4Q("--"), g4Q(g4Mode)}
	for _, a := range args {
		parts = append(parts, g4Q(a))
	}
	return strings.Join(parts, " ")
}

func g4Append(ledger string, ev map[string]any) {
	if ledger == "" {
		return
	}
	raw, _ := json.Marshal(ev)
	if f, err := os.OpenFile(ledger, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Close()
	}
}

// TestG4StepProgram is the stand-in step: it does nothing unless it was started by g4Cmd. The modes are the ones
// e2e/testdata/teststep has, those these tests use.
func TestG4StepProgram(t *testing.T) {
	args := flag.Args()
	if len(args) < 2 || args[0] != g4Mode {
		return
	}
	mode, args := args[1], args[2:]
	target := os.Getenv("CARGO_TARGET_DIR") // GATE_TARGET_DIR is cleared by TestMain; the gate sets both
	fail := func(code int, said ...any) {
		fmt.Println(said...)
		os.Exit(code)
	}
	switch mode {
	case "pass":
	case "fail":
		fail(1, "forced failure")
	case "setup": // setup <ledger> <name> <src>: leaves <name>-installed.txt with what <src> holds
		g4Append(args[0], map[string]any{"kind": "setup", "name": args[1]})
		text, err := os.ReadFile(args[2])
		if err != nil || os.WriteFile(args[1]+"-installed.txt", text, 0o644) != nil {
			fail(1, "setup could not install:", err)
		}
	case "bundle": // bundle <ledger> <src> <out>: writes <out> only when what <src> holds differs
		g4Append(args[0], map[string]any{"kind": "setup", "name": "bundle"})
		text, err := os.ReadFile(args[1])
		if old, _ := os.ReadFile(args[2]); err != nil || (string(old) != string(text) && os.WriteFile(args[2], text, 0o644) != nil) {
			fail(1, "bundle could not write:", err)
		}
	case "needs": // needs <file>: fails unless the file is there
		if _, err := os.ReadFile(args[0]); err != nil {
			fail(1, err)
		}
	case "edit": // edit <file> <content>
		_ = os.MkdirAll(filepath.Dir(args[0]), 0o755)
		if os.WriteFile(args[0], []byte(args[1]), 0o644) != nil {
			os.Exit(1)
		}
	case "made": // made <name> <text>: writes a file into the step's build folder
		if os.WriteFile(filepath.Join(target, args[0]), []byte(args[1]), 0o644) != nil {
			os.Exit(1)
		}
	case "unmade": // unmade <name>: removes a file from the step's build folder
		if os.Remove(filepath.Join(target, args[0])) != nil {
			os.Exit(1)
		}
	case "litter": // a product, a file in Cargo's deps folder, and one in its scratch folder
		for rel, text := range map[string]string{"release/deps/libx-0123456789abcdef.rlib": "x", "tmp/scratch.txt": "s", "bundle.bin": "app"} {
			path := filepath.Join(target, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				fail(1, err)
			}
		}
	case "check": // check <ledger> <name> <files...>: fails if a file says BAD
		g4Append(args[0], map[string]any{"kind": "check", "name": args[1]})
		var bad []string
		for _, f := range args[2:] {
			if raw, err := os.ReadFile(f); err == nil && strings.Contains(string(raw), "BAD") {
				bad = append(bad, f)
			}
		}
		if len(bad) > 0 {
			fail(1, "BAD found in", strings.Join(bad, ", "))
		}
	case "step": // step <ledger> <label> <src>: a product named for the label, with what <src> holds
		text, _ := os.ReadFile(args[2])
		if target != "" {
			_ = os.MkdirAll(filepath.Join(target, "release"), 0o755)
			_ = os.WriteFile(filepath.Join(target, "release", args[1]+".out"), text, 0o644)
			_ = os.WriteFile(filepath.Join(target, args[1]+".out"), text, 0o644)
		}
		g4Append(args[0], map[string]any{"kind": "step", "label": args[1]})
	default:
		fail(2, "unknown mode:", mode)
	}
	os.Exit(0)
}

// g4Box is a repository, a gate home of its own, and the means to put a request to the gate and run what it queues.
type g4Box struct {
	t      *testing.T
	r      *testRepo
	ledger string
}

func newG4Box(t *testing.T) *g4Box {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	cache := t.TempDir() // the compile lane is the user account's, found in its cache folder
	t.Setenv("LOCALAPPDATA", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("GATE_DISK_FLOOR_MB", "256")
	t.Setenv("GATE_UNKNOWN_MEMORY_SHARE", "0.02")
	ensureHome()
	g := &g4Box{t: t, r: newRepo(t), ledger: filepath.Join(t.TempDir(), "ledger.jsonl")}
	exe, _ := os.Executable()
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw) // every machine pins a floor (mandate 6): here the stand-in step, run as "pass"
	if err := writeJSON(p("floor.json"), M{"cmd": []string{exe, "-test.run=TestG4StepProgram", "--", g4Mode, "pass"}, "sha256": []string{fmt.Sprintf("%x", sum)}}); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *g4Box) write(rel, text string) { g.r.write(rel, text) }
func (g *g4Box) commit() string         { return g.r.commit() }

// writeConfig writes the step list, with the machine's standard check first as every list carries it.
func (g *g4Box) writeConfig(cfg map[string]any) {
	g.t.Helper()
	m := map[string]any{}
	for k, v := range cfg {
		m[k] = v
	}
	checks := []any{map[string]any{"id": "standard", "standard": true}}
	switch list := m["checks"].(type) {
	case []map[string]any:
		for _, c := range list {
			checks = append(checks, c)
		}
	case []any:
		checks = append(checks, list...)
	}
	m["checks"] = checks
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		g.t.Fatal(err)
	}
	g.write(configFile, string(raw))
}

// g4JSON is a reply or a result as the gate's JSON says it, so that it is read as the e2e tests read it.
func g4JSON(v any) map[string]any {
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

// ask is one request: Class A, then what has to be built is queued.
func (g *g4Box) ask(to string, only ...string) map[string]any {
	g.t.Helper()
	return g4JSON(pipelineRun(g.r.dir, to, only, ""))
}

// run runs the jobs a reply queued, one after another, and returns their results.
func (g *g4Box) run(reply map[string]any) []map[string]any {
	g.t.Helper()
	var results []map[string]any
	jobs, _ := reply["jobs"].([]any)
	for _, j := range jobs {
		id := j.(map[string]any)["job"].(string)
		queued := p("queue", id+".json")
		job := jobFile(queued, id)
		dir := p("jobs", id)
		_ = os.MkdirAll(dir, 0o755)
		result := execute(job, dir, nil, func() {})
		remove(queued)
		remove(testingPath(id))
		for _, f := range []string{"workspace", "to"} { // as finishJob adds them to a result
			result[f] = job[f]
		}
		results = append(results, g4JSON(result))
	}
	return results
}

// cancel takes a queued job's place away, as `gate cancel` does.
func (g *g4Box) cancel(reply map[string]any) {
	for _, j := range reply["jobs"].([]any) {
		remove(p("queue", j.(map[string]any)["job"].(string)+".json"))
	}
}

// passes asks, runs what is queued, and holds that every job passed.
func (g *g4Box) passes(why, to string, only ...string) []map[string]any {
	g.t.Helper()
	reply := g.ask(to, only...)
	if reply["status"] != "queued" && reply["status"] != "pass" {
		g.t.Fatalf("%s: %v", why, reply)
	}
	results := g.run(reply)
	for _, r := range results {
		if r["status"] != "pass" {
			g.t.Fatalf("%s: %v", why, r)
		}
	}
	return results
}

func (g *g4Box) events(kind string) []map[string]any {
	f, err := os.Open(g.ledger)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev["kind"] == kind {
			out = append(out, ev)
		}
	}
	return out
}

func (g *g4Box) setupsRun() string {
	var names []string
	for _, ev := range g.events("setup") {
		names = append(names, fmt.Sprint(ev["name"]))
	}
	return strings.Join(names, " ")
}

// builds is the folder of the gate's copies of the repository.
func (g *g4Box) builds() []string {
	found, _ := filepath.Glob(p("builds", "*"))
	return found
}

func g4StepNamed(result map[string]any, name string) map[string]any {
	steps, _ := result["steps"].([]any)
	for _, s := range steps {
		if step := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}

// g4ClassA is a reply's Class A checks and counts, the machine's standard check left out.
func g4ClassA(reply map[string]any) (checks []map[string]any, counts map[string]any) {
	ca, _ := reply["class_a"].(map[string]any)
	counts = map[string]any{}
	if all, ok := ca["counts"].(map[string]any); ok {
		for k, v := range all {
			counts[k] = v
		}
	}
	for _, c := range ca["checks"].([]any) {
		if c.(map[string]any)["id"] == "standard" {
			for _, k := range []string{"total", c.(map[string]any)["status"].(string)} {
				if n, ok := counts[k].(float64); ok {
					counts[k] = n - 1
				}
			}
			continue
		}
		checks = append(checks, c.(map[string]any))
	}
	return checks, counts
}

// g4Out runs a command of the gate that prints, and returns its exit code and what it printed.
func g4Out(t *testing.T, run func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	said := make(chan string, 1)
	go func() { raw, _ := io.ReadAll(r); said <- string(raw) }()
	code := run()
	_ = w.Close()
	os.Stdout = old
	return code, <-said
}

// ---- setup_test.go ----

func (g *g4Box) setupConfig() map[string]any {
	return map[string]any{
		"setup":  []map[string]any{{"cmd": g4Cmd("setup", g.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"deps-installed.txt"}}},
		"checks": []map[string]any{{"id": "needs-deps", "reads": []string{"ws1"}, "cmd": g4Cmd("needs", "deps-installed.txt")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "lock.txt"},
			"setup": []map[string]any{{"cmd": g4Cmd("setup", g.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"ws-installed.txt"}}},
			"b":     []string{g4Cmd("needs", "ws-installed.txt"), g4Cmd("step", g.ledger, "ws1-b", "src.txt")},
		}},
	}
}

// setupPassedOnce is a repository with setup steps, built once and then answered whole from what is stored. It
// returns the gate's folder of that repository's copies.
func g4SetupPassedOnce(t *testing.T) (*g4Box, string) {
	t.Helper()
	g := newG4Box(t)
	g.write("lock.txt", "v1\n")
	g.write("ws1/src.txt", "one\n")
	g.writeConfig(g.setupConfig())
	g.commit()
	g.passes("the first build", "b")
	if again := g.ask("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 || g.setupsRun() != "deps ws" {
		t.Fatalf("the same request again: %v; setup ran: %s", again["status"], g.setupsRun())
	}
	builds := g.builds()
	if len(builds) != 1 {
		t.Fatalf("the gate's copies: %v", builds)
	}
	return g, builds[0]
}

func TestG4SetupARemovedOutputStopsTheWholeRequestBeingReused(t *testing.T) {
	g, builds := g4SetupPassedOnce(t)
	if err := os.Remove(filepath.Join(builds, "src", "ws1", "ws-installed.txt")); err != nil {
		t.Fatal(err)
	}
	reply := g.ask("b")
	if reply["status"] != "queued" { // not "pass" on the strength of a key
		t.Fatalf("a setup output was removed: %v", reply)
	}
	results := g.run(reply)
	ranAgain := ""
	for _, s := range results[0]["steps"].([]any) {
		if step := s.(map[string]any); strings.HasPrefix(fmt.Sprint(step["name"]), "setup") {
			ranAgain += fmt.Sprint(step["status"]) + " "
		}
	}
	if results[0]["status"] != "pass" || g.setupsRun() != "deps ws ws" || ranAgain != "pass " {
		t.Fatalf("after a setup output was removed: %v, setup ran: %s, the job's setup steps: %s", results[0]["status"], g.setupsRun(), ranAgain)
	}
}

func TestG4SetupAnOutputWithOtherContentIsNotWhatWasLeft(t *testing.T) {
	g, builds := g4SetupPassedOnce(t)
	path := filepath.Join(builds, "src", "ws1", "ws-installed.txt")
	stamp, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(path, []byte("v2\n"), stamp.Mode())   // the same size
	_ = os.Chtimes(path, stamp.ModTime(), stamp.ModTime()) // and the same time
	reply := g.ask("b")
	if reply["status"] != "queued" {
		t.Fatalf("a setup output with other content, its size and time kept: %v", reply)
	}
	if g.run(reply); g.setupsRun() != "deps ws ws" {
		t.Fatalf("setup ran: %s", g.setupsRun())
	}
}

func TestG4SetupARemovedOutputOfTheChecksSetupRunsTheChecksAgain(t *testing.T) {
	g, builds := g4SetupPassedOnce(t)
	if err := os.Remove(filepath.Join(builds, "check-src", "deps-installed.txt")); err != nil {
		t.Fatal(err)
	}
	reply := g.ask("check")
	// The app's checks run again; the standard check, which never stands on the app's setup, is answered.
	if _, counts := g4ClassA(reply); reply["class_a"].(map[string]any)["status"] != "pass" || counts["cached"] != 0.0 || g.setupsRun() != "deps ws deps" {
		t.Fatalf("after the checks' setup output was removed: %v; setup ran: %s", reply["class_a"], g.setupsRun())
	}
}

func TestG4SetupAPerFileCheckRunsOnEveryFileAgainWhenItsSetupRunsAgain(t *testing.T) {
	g := newG4Box(t)
	g.write("lock.txt", "v1\n")
	g.write("ws1/src.txt", "one\n")
	cfg := g.setupConfig()
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "each", "reads": []string{"ws1"}, "files": []string{"*.txt"}, "cmd": g4Cmd("check", g.ledger, "each")})
	g.writeConfig(cfg)
	g.commit()
	if reply := g.ask("check"); reply["status"] != "pass" {
		t.Fatalf("the first check: %v", reply)
	}
	builds := g.builds()
	if err := os.Remove(filepath.Join(builds[0], "check-src", "deps-installed.txt")); err != nil {
		t.Fatal(err)
	}
	reply := g.ask("check")
	each := 0
	for _, ev := range g.events("check") {
		if ev["name"] == "each" {
			each++
		}
	}
	if reply["status"] != "pass" || g.setupsRun() != "deps deps" || each != 2 {
		t.Fatalf("after the setup ran again: %v; setup ran: %s; the per-file check ran %d times, want 2", reply["status"], g.setupsRun(), each)
	}
}

func TestG4SetupAStepThatChangesACommittedFileFailsClassA(t *testing.T) {
	g := newG4Box(t)
	g.write("data.txt", "BAD\n")
	g.writeConfig(map[string]any{
		"setup":  []map[string]any{{"cmd": g4Cmd("edit", "data.txt", "fine"), "reads": []string{"data.txt"}}},
		"checks": []map[string]any{{"id": "no-bad", "reads": []string{"data.txt"}, "cmd": g4Cmd("check", g.ledger, "no-bad", "data.txt")}},
	})
	g.commit()
	reply := g.ask("check")
	said, _ := json.Marshal(reply)
	if reply["status"] == "pass" || !strings.Contains(string(said), "a setup step changed the commit's files") || !strings.Contains(string(said), "data.txt") {
		t.Fatalf("a setup step rewrote a committed file so that the check would pass: %s", said)
	}
}

// A setup step that runs again for a reason that is not its inputs (a declared variable changed) on a commit the
// copy had to move to runs over what it left; what a step left is removed on a move only when its inputs differ.
func TestG4SetupThatRunsAgainForAVariableRunsOverWhatItLeft(t *testing.T) {
	g := newG4Box(t)
	g.write("web.txt", "the bundle\n")
	g.write("ws1/src.txt", "one\n")
	g.write("notes.md", "one\n")
	g.writeConfig(map[string]any{
		"env":    []string{"FLAVOUR"},
		"checks": []map[string]any{{"id": "ok", "reads": []string{"ws1"}, "cmd": g4Cmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "web.txt"},
			"setup": []map[string]any{{"cmd": g4Cmd("bundle", g.ledger, "../web.txt", "dist.txt"), "reads": []string{"web.txt"}, "outputs": []string{"dist.txt"}}},
			"b":     []string{g4Cmd("needs", "dist.txt"), g4Cmd("step", g.ledger, "ws1-b", "src.txt")},
		}},
	})
	g.commit()
	t.Setenv("FLAVOUR", "a")
	g.passes("the first build", "b")
	found, _ := filepath.Glob(p("builds", "*", "src", "ws1", "dist.txt"))
	if len(found) != 1 {
		t.Fatalf("what the setup step left: %v", found)
	}
	left, _ := os.Stat(found[0])
	stamp := func() string { info, _ := os.Stat(found[0]); return fmt.Sprint(info.ModTime().UnixNano()) }

	// another commit, nothing the step reads changed, and the declared variable differs: the step runs again
	g.write("notes.md", "two\n")
	g.commit()
	t.Setenv("FLAVOUR", "b")
	g.passes("the variable changed on a new commit", "b")
	if got := g.setupsRun(); got != "bundle bundle" {
		t.Fatalf("the setup step must run again for the variable; it ran: %s", got)
	}
	if got := stamp(); got != fmt.Sprint(left.ModTime().UnixNano()) {
		t.Fatalf("the step ran over nothing: what it left was removed first, and the same bytes have a new time")
	}

	// a commit that changes what the step reads: what it left goes, and the new bundle is the commit's
	g.write("web.txt", "another bundle\n")
	g.commit()
	g.passes("the step's input changed", "b")
	if raw, _ := os.ReadFile(found[0]); string(raw) != "another bundle\n" || stamp() == fmt.Sprint(left.ModTime().UnixNano()) {
		t.Fatalf("after its input changed the step left %q", raw)
	}
}

// G2: a Tauri app's frontend sits above src-tauri, so its setup's outputs are above the workspace's folder, and
// they are kept between commits.
func TestG4SetupAFrontendAboveTheWorkspaceFolderIsKeptBetweenCommits(t *testing.T) {
	g := newG4Box(t)
	g.write("app/frontend.txt", "ui v1\n")
	g.write("app/src-tauri/main.txt", "one\n")
	g.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "reads": []string{"app"}, "cmd": g4Cmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "tauri", "dir": "app/src-tauri", "reads": []string{"app"},
			"setup": []map[string]any{{"cmd": g4Cmd("setup", g.ledger, "../front", "../frontend.txt"), "reads": []string{"app/frontend.txt"}, "outputs": []string{"../front-installed.txt"}}},
			"b":     []string{g4Cmd("needs", "../front-installed.txt"), g4Cmd("step", g.ledger, "tauri-b", "main.txt")},
		}},
	})
	g.commit()
	g.passes("the first build", "b")
	g.write("app/src-tauri/main.txt", "two\n")
	g.commit()
	g.passes("after an edit to the Rust side", "b")
	if got := g.setupsRun(); got != "../front" {
		t.Fatalf("the frontend's setup ran %q: it was not kept above the workspace folder", got)
	}
}

// G10: a setup step that declares no outputs is held to what it made.
func TestG4SetupAStepWithNoOutputsIsHeldToWhatItMade(t *testing.T) {
	g := newG4Box(t)
	g.write("lock.txt", "v1\n")
	g.write("ws1/src.txt", "one\n")
	cfg := g.setupConfig()
	ws := cfg["workspaces"].([]map[string]any)[0]
	ws["setup"] = []map[string]any{{"cmd": g4Cmd("setup", g.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}}}
	g.writeConfig(cfg)
	g.commit()
	g.passes("the first build", "b")
	builds := g.builds()
	if len(builds) != 1 {
		t.Fatalf("the gate's copies: %v", builds)
	}
	if err := os.Remove(filepath.Join(builds[0], "src", "ws1", "ws-installed.txt")); err != nil {
		t.Fatal(err)
	}
	g.write("ws1/src.txt", "two\n")
	g.commit()
	results := g.passes("after what the setup step made was removed", "b")
	if got := g.setupsRun(); got != "deps ws deps ws" && got != "deps ws ws" {
		t.Fatalf("after what the setup step made was removed: %v; setup ran: %s", results, got)
	}
}

// ---- integrity_test.go ----

func g4ToyConfig(g *g4Box) map[string]any {
	ws := func(name string) map[string]any {
		return map[string]any{
			"id":    name,
			"dir":   name,
			"reads": []string{name, "shared"},
			"b":     []string{g4Cmd("step", g.ledger, name+"-b", "src.txt")},
			"build": []string{g4Cmd("step", g.ledger, name+"-build", "src.txt")},
			"package": []map[string]any{
				{"cmd": g4Cmd("step", g.ledger, name+"-pack", "src.txt"), "outputs": []string{name + "-pack.out"}},
			},
		}
	}
	return map[string]any{
		"env": []string{"GATE_TEST_SLEEP"},
		"checks": []map[string]any{
			{"id": "ws1-clean", "cmd": g4Cmd("check", g.ledger, "ws1-clean", "ws1/src.txt"), "reads": []string{"ws1"}},
			{"id": "ws2-clean", "cmd": g4Cmd("check", g.ledger, "ws2-clean", "ws2/src.txt"), "reads": []string{"ws2"}},
			{"id": "docs", "cmd": g4Cmd("check", g.ledger, "docs", "docs/readme.txt"), "reads": []string{"docs"}},
		},
		"workspaces": []any{ws("ws1"), ws("ws2")},
	}
}

func g4SeedToy(g *g4Box) {
	g.write("ws1/src.txt", "ws1 ok\n")
	g.write("ws2/src.txt", "ws2 ok\n")
	g.write("shared/lib.txt", "shared ok\n")
	g.write("docs/readme.txt", "docs ok\n")
	g.writeConfig(g4ToyConfig(g))
	g.commit()
}

func TestG4IntegrityAStoredOutputThatWasChangedIsRebuiltNotServed(t *testing.T) {
	g := newG4Box(t)
	g4SeedToy(g)
	ask := func() (map[string]any, []map[string]any) {
		t.Helper()
		reply := g.ask("package", "ws1")
		results := g.run(reply)
		for _, r := range results {
			if r["status"] != "pass" {
				t.Fatalf("a package request did not pass: %v", results)
			}
		}
		return reply, results
	}
	_, results := ask()
	stored := filepath.Join(fmt.Sprint(g4StepNamed(results[0], "package:1")["artifacts"]), "ws1-pack.out")
	good, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if reply, _ := ask(); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 { // intact: served, nothing runs
		t.Fatalf("an intact stored output was not served: %v", reply)
	}
	f, _ := os.OpenFile(stored, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("tampered")
	_ = f.Close()
	reply, results := ask()
	if len(results) != 1 {
		t.Fatalf("a changed stored output was served: %v", reply)
	}
	again := g4StepNamed(results[0], "package:1")
	if again == nil || !strings.Contains(fmt.Sprint(again["why"]), "no longer what was stored") {
		t.Fatalf("the package step after its stored output was changed: %v", again)
	}
	if now, _ := os.ReadFile(stored); string(now) != string(good) {
		t.Fatalf("the stored output after the rebuild: %q", now)
	}
	packs := 0
	for _, ev := range g.events("step") {
		if ev["label"] == "ws1-pack" {
			packs++
		}
	}
	if packs != 2 {
		t.Fatalf("the package step ran %d times, want 2", packs)
	}
	if reply, _ := ask(); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("asked again after the rebuild: %v", reply)
	}
}

// editsTheCommit builds a workspace whose one step is cmd, and holds that the job fails as having edited the commit.
func g4EditsTheCommit(t *testing.T, g *g4Box) (map[string]any, map[string]any) {
	t.Helper()
	reply := g.ask("b")
	results := g.run(reply)
	if len(results) != 1 {
		t.Fatalf("the request: %v", reply)
	}
	steps := results[0]["steps"].([]any)
	step := steps[len(steps)-1].(map[string]any)
	if results[0]["status"] != "fail" || step["status"] != "fail" || step["reason"] != "edited-the-commit" {
		t.Fatalf("a step that changed the commit: %v %v", results[0]["status"], step)
	}
	return step, reply
}

func TestG4IntegrityABuildStepThatChangesTheCommitsFilesFails(t *testing.T) {
	g := newG4Box(t)
	g.write("ws/src.txt", "as committed\n")
	g.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": g4Cmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{g4Cmd("edit", "src.txt", "changed by the build")}}},
	})
	g.commit()
	step, _ := g4EditsTheCommit(t, g)
	if fmt.Sprint(step["edited"]) != "[ws/src.txt]" {
		t.Fatalf("the step does not name the file it edited: %v", step["edited"])
	}
	copies := 0
	_ = filepath.Walk(p("builds"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == "src.txt" {
			copies++
			if got, _ := os.ReadFile(path); string(got) != "as committed\n" { // put back as committed
				t.Errorf("%s was left as the step wrote it: %q", path, got)
			}
		}
		return nil
	})
	if got, _ := os.ReadFile(filepath.Join(g.r.dir, "ws", "src.txt")); copies == 0 || string(got) != "as committed\n" {
		t.Fatalf("%d copies found; the repository's own file: %q", copies, got)
	}
	reply := g.ask("b") // no pass was stored
	if reply["status"] != "queued" {
		t.Fatalf("a pass was stored for a step that edited the commit: %v", reply)
	}
	g.cancel(reply)
}

func TestG4IntegrityAStepThatMovesHeadToAnotherCommitWithTheSameFilesFails(t *testing.T) {
	// The files matched the commit, so the gate reported success, though the copy's HEAD was elsewhere.
	g := newG4Box(t)
	g.write("ws/src.txt", "as committed\n")
	g.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": g4Cmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b": []string{"git -c user.email=t@example.com -c user.name=test commit -q --allow-empty -m other-commit-same-files"}}},
	})
	sha := g.commit()
	if step, _ := g4EditsTheCommit(t, g); !strings.Contains(fmt.Sprint(step["tail"]), "HEAD was moved off the commit") {
		t.Fatalf("the failure does not say HEAD was moved: %v", step["tail"])
	}
	if now := g.r.git("rev-parse", "HEAD"); now != sha { // the developer's repository is untouched
		t.Fatalf("the repository's own HEAD moved: %s", now)
	}
	g4EditsTheCommit(t, g) // no pass was stored, the copy was put back, and it is caught again
}

// E2: right-release publishes only bytes whose SHA-256 the gate recorded for the commit. Every passing package
// step's entry, the reply for a cached workspace and `gate stored` say both the stored package and its digests.
func TestG4IntegrityTheStoredPackageAndItsDigestsAreNamedBuiltOrCached(t *testing.T) {
	g := newG4Box(t)
	g4SeedToy(g)
	results := g.passes("the package request", "package", "ws1")
	step := g4StepNamed(results[0], "package:1")
	folder := fmt.Sprint(step["artifacts"])
	raw, err := os.ReadFile(filepath.Join(folder, "ws1-pack.out"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if got := fmt.Sprint(step["sha256"].(map[string]any)["ws1-pack.out"]); got != digest {
		t.Fatalf("the built step's recorded digest: %s, the file's %s", got, digest)
	}
	// The same request again: nothing runs, and the reply still says where the package is and what it is.
	reply := g.ask("package", "ws1")
	if reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the identical request ran something: %v", reply)
	}
	kept := reply["stored"].(map[string]any)["ws1"].([]any)
	var pack map[string]any
	for _, k := range kept {
		if k.(map[string]any)["step"] == "package:1" {
			pack = k.(map[string]any)
		}
	}
	if pack == nil || pack["folder"] != folder || fmt.Sprint(pack["sha256"].(map[string]any)["ws1-pack.out"]) != digest {
		t.Fatalf("the cached workspace's reply: %v", reply["stored"])
	}
	// gate stored reads the same, runs nothing, and passes only with Class A passed and every output kept.
	code, out := g4Out(t, func() int { return cmdStored([]string{g.r.dir, "--workspace", "ws1"}) })
	if code != 0 || !strings.Contains(out, digest) || !strings.Contains(out, `"class_a": "pass"`) {
		t.Fatalf("gate stored: %d\n%s", code, out)
	}
	g.write("ws1/src.txt", "a commit not packaged\n")
	g.commit()
	if reply := g.ask("check"); reply["status"] != "pass" { // Class A passes; nothing is packaged
		t.Fatalf("Class A of the second commit: %v", reply)
	}
	if code, out := g4Out(t, func() int { return cmdStored([]string{g.r.dir, "--workspace", "ws1"}) }); code == 0 || !strings.Contains(out, `"class_a": "pass"`) ||
		!strings.Contains(out, "package:1") {
		t.Fatalf("gate stored for a commit never packaged: %d\n%s", code, out)
	}
}

// Savant B1: a test step's declared output is held to what was stored, as a build's is. Deleted or changed after
// it passed, it is not answered as stored (gate stored exits 1 and names the step), and the test step runs again.
func TestG4IntegrityATestStepsStoredOutputDeletedOrChangedIsNotStored(t *testing.T) {
	for _, harm := range []string{"deleted", "changed"} {
		t.Run(harm, func(t *testing.T) {
			g := newG4Box(t)
			g.write("app/a.txt", "1\n")
			g.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": g4Cmd("pass"), "reads": []string{"app"}}},
				"workspaces": []map[string]any{{"id": "app", "dir": "app", "reads": []string{"app"}, "b": []string{g4Cmd("pass")},
					"package": []string{g4Cmd("pass")},
					"tests":   []map[string]any{{"cmd": g4Cmd("step", g.ledger, "report", "a.txt"), "outputs": []string{"report.out"}}}}}})
			g.commit()
			g.passes(harm+": the first run", "package")
			stored := func() (int, string) {
				return g4Out(t, func() int { return cmdStored([]string{g.r.dir, "--to", "package"}) })
			}
			if code, out := stored(); code != 0 || !strings.Contains(out, "report.out") {
				t.Fatalf("%s: the stored output after a pass: %d %s", harm, code, out)
			}
			kept, _ := filepath.Glob(p("artifacts", "*", "report.out"))
			if len(kept) != 1 {
				t.Fatalf("%s: the stored copy: %v", harm, kept)
			}
			if harm == "deleted" {
				_ = os.Remove(kept[0])
			} else {
				_ = os.WriteFile(kept[0], []byte("tampered\n"), 0o644)
			}
			code, out := stored()
			if code == 0 || !strings.Contains(out, `"not_stored"`) || !strings.Contains(out, "test:1") {
				t.Fatalf("%s: a test step's output was answered as stored: %d %s", harm, code, out)
			}
			reply := g.ask("package")
			if results := g.run(reply); len(results) != 1 || g4StepNamed(results[0], "test:1")["status"] != "pass" {
				t.Fatalf("%s: the test step did not run again: %v", harm, reply)
			}
		})
	}
}

// ---- regressions_test.go and steps_test.go ----

// g4BuiltToy is the toy repository built once, and the target folder of ws1.
func g4BuiltToy(t *testing.T) (*g4Box, string) {
	t.Helper()
	g := newG4Box(t)
	g4SeedToy(g)
	reply := g.ask("build")
	if reply["status"] != "queued" {
		t.Fatalf("first build: %v", reply)
	}
	for _, r := range g.run(reply) {
		if r["status"] != "pass" {
			t.Fatalf("first build did not pass: %v", r)
		}
		if r["workspace"] == "ws1" {
			return g, r["target"].(string)
		}
	}
	t.Fatalf("no job for ws1: %v", reply)
	return nil, ""
}

// g4Rebuilt asks again and holds that exactly ws1 is built again, passes, and leaves its product as the commit has it.
func g4Rebuilt(t *testing.T, g *g4Box, target, why string) {
	t.Helper()
	reply := g.ask("build")
	jobs, _ := reply["jobs"].([]any)
	if reply["status"] != "queued" || len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "ws1" {
		t.Fatalf("%s: answered from what was stored instead of building ws1 again: %v", why, reply)
	}
	for _, r := range g.run(reply) {
		if r["status"] != "pass" {
			t.Fatalf("%s: the rebuild did not pass: %v", why, r)
		}
	}
	if got, err := os.ReadFile(filepath.Join(target, "ws1-build.out")); err != nil || string(got) != "ws1 ok\n" {
		t.Fatalf("%s: the product after the rebuild: %q, %v", why, got, err)
	}
	if reply = g.ask("build"); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("%s: the same request again was not answered from what is stored: %v", why, reply)
	}
}

func TestG4RegressionADeletedTargetIsNotAnIdenticalPass(t *testing.T) {
	g, target := g4BuiltToy(t)
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	// Even an empty folder another tool made again is not the target that passed.
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	g4Rebuilt(t, g, target, "the target folder was deleted and made again empty")
}

func TestG4RegressionADeletedOutputIsBuiltAgain(t *testing.T) {
	g, target := g4BuiltToy(t)
	if err := os.Remove(filepath.Join(target, "ws1-build.out")); err != nil {
		t.Fatal(err)
	}
	g4Rebuilt(t, g, target, "a product was deleted")
}

func TestG4RegressionAProductReplacedAtTheSameSizeIsNotReused(t *testing.T) {
	for _, keepTime := range []bool{false, true} { // G3: a product is known by its content, not its size, time and mode
		t.Run(fmt.Sprint("keepTime=", keepTime), func(t *testing.T) {
			g, target := g4BuiltToy(t)
			product := filepath.Join(target, "ws1-build.out")
			before, err := os.Stat(product)
			if err != nil {
				t.Fatal(err)
			}
			original, _ := os.ReadFile(product)
			if err := os.WriteFile(product, append([]byte("bad"), original[3:]...), before.Mode()); err != nil {
				t.Fatal(err)
			}
			when := before.ModTime()
			if !keepTime {
				when = when.Add(2 * time.Second)
			}
			_ = os.Chtimes(product, when, when)
			if after, _ := os.Stat(product); after.Size() != before.Size() || (keepTime && !after.ModTime().Equal(before.ModTime())) {
				t.Fatalf("the fixture did not keep the size (and time): %v then %v", before, after)
			}
			g4Rebuilt(t, g, target, map[bool]string{false: "a product was replaced at the same size", true: "a product was replaced with its size, time and mode kept"}[keepTime])
		})
	}
}

func TestG4RegressionATamperedVerdictRefusesTheJob(t *testing.T) {
	g := newG4Box(t)
	g4SeedToy(g)
	sha := g.r.git("rev-parse", "HEAD")
	reply := g.ask("build", "ws1") // the request is taken and queued; nothing builds yet
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	vcode, vout := g4Out(t, func() int { return cmdVerdictPath([]string{g.r.dir}) })
	if vcode != 0 {
		t.Fatalf("verdict-path: %d", vcode)
	}
	path := strings.ReplaceAll(strings.TrimSpace(vout), "{commit}", sha)
	var verdict map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &verdict) != nil || verdict["schema"] != "rightkit.class-a-verdict/1" {
		t.Fatalf("the verdict at %s: %v %v", path, err, verdict["schema"])
	}
	scans := verdict["scans"].([]any)
	verdict["scans"] = scans[:len(scans)-1]
	edited, _ := json.Marshal(verdict)
	if err := os.WriteFile(path, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	results := g.run(reply)
	if len(results) != 1 || results[0]["status"] != "refused" {
		t.Fatalf("a job whose Class A verdict was edited after it was queued: %v", results)
	}
	if steps := g.events("step"); len(steps) != 0 {
		t.Fatalf("steps ran under an edited verdict: %v", steps)
	}
}

// Gate boss's Savant finding, 12 December (broker.go): a later step that removes or rewrites a file an earlier step
// with no declared outputs made took that step's evidence away but left it marked as built, so the next request
// reused it with its product gone. The earlier step must run again.
func TestG4RegressionAProductALaterStepRemovesOrRewritesIsBuiltAgain(t *testing.T) {
	for _, later := range [][]string{{"unmade", "x.out"}, {"made", "x.out", "two"}} {
		t.Run(later[0], func(t *testing.T) {
			g := newG4Box(t)
			g.write("app/a.txt", "1\n")
			g.writeConfig(map[string]any{
				"checks": []map[string]any{{"id": "c1", "cmd": g4Cmd("pass"), "reads": []string{"app"}}},
				"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{g4Cmd("pass")},
					"build": []string{g4Cmd("made", "x.out", "one"), g4Cmd(later...)}}},
			})
			g.commit()
			g.passes(later[0]+": first build", "build")
			reply := g.ask("build")
			jobs, _ := reply["jobs"].([]any)
			steps, _ := json.Marshal(jobs)
			if len(jobs) != 1 || !strings.Contains(string(steps), `"build:1"`) {
				t.Fatalf("%s: build:1's product is gone, yet it was reused: %v", later[0], reply)
			}
			g.cancel(reply)
		})
	}
}

// ---- steps_test.go ----

// asked sends a request and returns the names of the steps of each job it queued, and leaves nothing queued.
func (g *g4Box) asked(only ...string) ([][]string, map[string]any) {
	g.t.Helper()
	reply := g.ask("build", only...)
	var out [][]string
	for _, j := range reply["jobs"].([]any) {
		var names []string
		for _, s := range j.(map[string]any)["steps"].([]any) {
			names = append(names, fmt.Sprint(s))
		}
		out = append(out, names)
	}
	return out, reply
}

func TestG4StepsAChangedProductRerunsOnlyTheStepThatMadeIt(t *testing.T) {
	g, target := g4BuiltToy(t)
	product := filepath.Join(target, "ws1-b.out")
	f, err := os.OpenFile(product, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("changed outside the gate\n")
	_ = f.Close()
	steps, reply := g.asked("ws1")
	if fmt.Sprint(steps) != "[[b:1]]" {
		t.Fatalf("one step's product changed: the job's steps are %v (%v)", steps, reply["status"])
	}
	for _, r := range g.run(reply) {
		if r["status"] != "pass" {
			t.Fatalf("the rerun: %v", r)
		}
	}
	if got, _ := os.ReadFile(product); string(got) != "ws1 ok\n" {
		t.Fatalf("the product after its step ran again: %q", got)
	}
	if steps, reply = g.asked("ws1"); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("asked again: %v %v", reply["status"], steps)
	}
}

func TestG4StepsWhatNoStepWroteAndWhatIsCargosOwnVoidsNothing(t *testing.T) {
	g := newG4Box(t)
	g.write("src.txt", "one\n")
	g.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": g4Cmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "b": []string{g4Cmd("litter")}}},
	})
	g.commit()
	results := g.passes("the first build", "build")
	target := results[0]["target"].(string)
	stray := filepath.Join(target, "release", "left-by-a-tool.txt")
	put := func(path, text string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for round := 0; round < 2; round++ {
		// a file a tool leaves, then takes away; a file in deps changed and one added; Cargo's scratch rewritten
		if round == 0 {
			put(stray, "left here by something that is not a step")
		} else if err := os.Remove(stray); err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(target, "release", "deps", "libx-0123456789abcdef.rlib"), fmt.Sprintf("x changed %d", round))
		put(filepath.Join(target, "release", "deps", fmt.Sprintf("tmp%d.o", round)), "scratch")
		put(filepath.Join(target, "tmp", "scratch.txt"), fmt.Sprintf("rewritten by a test, round %d", round))
		if steps, reply := g.asked(); reply["status"] != "pass" || len(steps) != 0 {
			t.Fatalf("round %d: what no step wrote, or Cargo's own, voided a step: %v %v", round, reply["status"], steps)
		}
		// a commit that changes what the step reads runs it again, with the stray file there
		g.write("src.txt", fmt.Sprintf("round %d\n", round))
		g.commit()
		g.passes("a commit that changes what the step reads", "build")
	}
	// the step's own product, changed, is still caught
	put(filepath.Join(target, "bundle.bin"), "not what the step wrote")
	if steps, reply := g.asked(); fmt.Sprint(steps) != "[[b:1]]" {
		t.Fatalf("the step's own product was changed: %v %v", reply["status"], steps)
	}
}

// g4WithTests is the toy's first workspace alone, its b step reading less than the workspace, with a test step.
func g4WithTests(g *g4Box, pack string) map[string]any {
	cfg := g4ToyConfig(g)
	ws := cfg["workspaces"].([]any)[0].(map[string]any)
	ws["b"] = []map[string]any{{"cmd": g4Cmd("step", g.ledger, "ws1-b", "src.txt"), "reads": []string{"ws1", "docs"}}}
	ws["package"] = []map[string]any{{"cmd": g4Cmd("step", g.ledger, pack, "src.txt"), "outputs": []string{pack + ".out"}}}
	ws["tests"] = []map[string]any{{"cmd": g4Cmd("step", g.ledger, "ws1-test", "src.txt"), "reads": []string{"docs"}}}
	cfg["workspaces"] = []any{ws}
	return cfg
}

func TestG4StepsAPackageCommandChangedDoesNotRerunTheTests(t *testing.T) {
	g := newG4Box(t)
	g4SeedToy(g)
	g.writeConfig(g4WithTests(g, "ws1-pack"))
	g.commit()
	g.passes("the first build", "build")
	g.writeConfig(g4WithTests(g, "ws1-pack2"))
	g.commit()
	if steps, reply := g.asked(); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("a package command changed, asked to build: %v %v", reply["status"], steps)
	}
}

func TestG4StepsAFileOneStepDoesNotReadDoesNotRerunIt(t *testing.T) {
	// b reads only ws1 and docs; the shared file is read by the build, so the test, though it declares only docs,
	// runs on what was built again
	g := newG4Box(t)
	g4SeedToy(g)
	g.writeConfig(g4WithTests(g, "ws1-pack"))
	g.commit()
	g.passes("the first build", "build")
	g.write("shared/lib.txt", "shared, changed\n")
	g.commit()
	if steps, reply := g.asked(); fmt.Sprint(steps) != "[[build:1 test:1]]" {
		t.Fatalf("a file b does not read changed: %v %v", reply["status"], steps)
	}
}
