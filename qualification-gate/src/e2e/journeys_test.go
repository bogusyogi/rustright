package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The command line: every verb of STAGE-CONTRACTS, its exit codes, and what a bad request is told.

func TestCLIVersionAndHelp(t *testing.T) {
	b := newBox(t)
	if code, out, _ := b.gate("version"); code != 0 || !strings.Contains(out, "0.6.13") {
		t.Fatalf("version: %d %s", code, out)
	}
	code, out, _ := b.gate("help")
	if code != 0 {
		t.Fatalf("help: %d", code)
	}
	for _, verb := range []string{"preflight", "build", "ci", "remote", "wait", "status", "cancel", "stored", "standard", "fetch", "lock", "doctor", "standin", "version"} {
		if !strings.Contains(out, "gate "+verb) {
			t.Errorf("help does not name %q", verb)
		}
	}
}

func TestCLIAnUnknownVerbOrFlagIsRefusedWithExit2(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	b.commit("a repository")
	for _, args := range [][]string{{"bogus"}, {"serve"}, {"run"}, {"preflight", "--bogus"}, {"build", "--to", "nowhere"}, {"ci", "--to", "build"},
		{"status"}, {"wait"}, {"cancel"}, {"stored", "--to", "ci"}} {
		if code, out, _ := b.gate(args...); code != 2 || strings.Contains(out, `"status": "pass"`) {
			t.Errorf("gate %v: exit %d, not 2 (%s)", args, code, out)
		}
	}
}

func TestCLIARunThatIsNotKnownIsExit2ForStatusWaitAndCancel(t *testing.T) {
	b := newBox(t)
	for _, verb := range []string{"status", "wait", "cancel"} {
		if code, _, errOut := b.gate(verb, "no-such-run"); code != 2 || !strings.Contains(errOut, "no such run") {
			t.Errorf("gate %s: exit %d, %q", verb, code, errOut)
		}
	}
}

func TestCLIDoctorNamesTheGateAndTheHomeNeedsNoService(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	b.commit("a repository")
	_, _, _ = b.gate("standin", "block", b.cargoHome)
	code, out, errOut := b.gate("doctor")
	if code != 0 || !strings.Contains(out, "0.6.13") {
		t.Fatalf("gate doctor: %d %s %s", code, out, errOut)
	}
	if exists(filepath.Join(b.home, "state", "gate.alive")) {
		t.Fatalf("doctor started a service")
	}
}

func TestCLIStandinStatusAndUnblockTouchOnlyTheGatesOwnBlock(t *testing.T) {
	b := newBox(t)
	config := filepath.Join(b.cargoHome, "config.toml")
	mine := "[build]\njobs = 3\n"
	if err := os.WriteFile(config, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := b.gate("standin", "status"); code != 0 || !strings.Contains(out, "none") {
		t.Fatalf("standin status: %d %s", code, out)
	}
	if code, _, _ := b.gate("standin", "unblock"); code != 0 {
		t.Fatalf("standin unblock: %d", code)
	}
	if raw, _ := os.ReadFile(config); string(raw) != mine {
		t.Fatalf("the user's own Cargo config was changed: %q", raw)
	}
	if code, _, _ := b.gate("standin", "bogus"); code != 2 {
		t.Fatalf("standin bogus: %d", code)
	}
}

// The step list: what a commit may say, and what makes it exit 2 before anything runs.

func TestStepListsAreRefusedBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]string{
		"an unknown top-level key":          "bogus = 1\n[[check]]\nid = \"one\"\ncmd = \"x\"\n",
		"not TOML":                          "[[check]\n",
		"a check with no command":           "[[check]]\nid = \"one\"\n",
		"a duplicate check id":              "[[check]]\nid = \"a\"\ncmd = \"x\"\n[[check]]\nid = \"a\"\ncmd = \"x\"\n",
		"a read that leaves the repository": "[[check]]\nid = \"a\"\ncmd = \"x\"\nreads = [\"../outside\"]\n",
		"a step longer than an hour":        "[[check]]\nid = \"a\"\ncmd = \"x\"\ntimeout_s = 99999\n",
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.write(".gate.toml", cfg)
			b.commit("a step list the gate refuses")
			code, out, errOut := b.gate("preflight", "--json")
			if code != 2 || strings.Contains(out, `"status": "pass"`) || len(strings.TrimSpace(out+errOut)) == 0 {
				t.Fatalf("exit %d, not 2: %s %s", code, out, errOut)
			}
			if exists(filepath.Join(b.home, "results")) {
				t.Fatalf("a result was written for a step list that was refused")
			}
		})
	}
}

func TestStepListGateTOMLRulesAndIsHeldToTheSameKeys(t *testing.T) {
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"toml_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gate.toml", "[[check]]\nid = \"from-toml\"\ncmd = '"+stepCmd("pass")+"'\nbogus = 1\n")
	b.commit("a .gate.toml with a misspelt key")
	if code, out, _ := b.gate("preflight", "--json"); code != 2 {
		t.Fatalf("an unknown key in .gate.toml: exit %d %s", code, out)
	}
	b.write(".gate.toml", "[[check]]\nid = \"from-toml\"\ncmd = '"+stepCmd("pass")+"'\n")
	sha := b.commit("a .gate.toml")
	code, doc := gateJSON(t, b, "preflight", "--json")
	rows := checkRows(doc)
	if code != 0 || rows["from-toml"] == nil || readResult(t, stageDir(t, b, sha), "snapshot")["steps_from"] != ".gate.toml" {
		t.Fatalf(".gate.toml: %d %v", code, doc)
	}
}

// gate.json is retired: a commit that holds one, even beside a .gate.toml, is refused before anything runs.
func TestStepListGateJSONIsRetiredAndRefused(t *testing.T) {
	b := newBox(t)
	b.write("gate.json", `{"checks":[{"id":"from-json","cmd":"x"}]}`)
	b.write(".gate.toml", "[[check]]\nid = \"from-toml\"\ncmd = '"+stepCmd("pass")+"'\n")
	b.commit("a gate.json next to a .gate.toml")
	code, out, errOut := b.gate("preflight", "--json")
	if code != 2 || !strings.Contains(out+errOut, "gate.json is retired; move overrides to .gate.toml") {
		t.Fatalf("a committed gate.json: exit %d %s %s", code, out, errOut)
	}
	if exists(filepath.Join(b.home, "results")) {
		t.Fatalf("a result was written for a retired gate.json")
	}
}

// What a check is: its command, what it reads, and when its answer is kept.

func TestChecksAChangedReadRunsTheCheckAgainAndAnUnreadFileDoesNot(t *testing.T) {
	b := newBox(t)
	b.write("src/a.txt", "one\n")
	b.write("docs/readme.md", "one\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "reader", "cmd": stepCmd("check", b.ledger, "reader"), "reads": []string{"src"}}}})
	b.commit("a check that reads src")
	run := func(want bool, why string) {
		t.Helper()
		code, doc := gateJSON(t, b, "preflight", "--json")
		if code != 0 || checkRows(doc)["reader"]["cached"] == want {
			t.Fatalf("%s: %d %v", why, code, checkRows(doc)["reader"])
		}
	}
	run(true, "the first run is not from the store")
	b.write("docs/readme.md", "two\n")
	b.commit("an unread file")
	run(false, "an unread file changed")
	b.write("src/a.txt", "two\n")
	b.commit("a read file")
	run(true, "a read file changed")
	if ran := len(b.ledgerEvents("check")); ran != 2 {
		t.Fatalf("the check ran %d times, not 2", ran)
	}
}

func TestChecksAFailedCheckIsNotKeptAndRunsAgainOnceFixed(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "flaky", "cmd": stepCmd("fail", "1"), "reads": []string{"src"}}}})
	b.write("src/a.txt", "one\n")
	b.commit("a failing check")
	for i := 0; i < 2; i++ {
		if code, doc := gateJSON(t, b, "preflight", "--json"); code != 1 || checkRows(doc)["flaky"]["cached"] == true {
			t.Fatalf("run %d of a failing check: %d %v", i, code, doc)
		}
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "flaky", "cmd": stepCmd("pass"), "reads": []string{"src"}}}})
	b.commit("fixed")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("the fixed commit: %d %v", code, doc)
	}
}

func TestChecksATimeoutStopsTheCheckAndFailsPreflight(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("sleep", "30"), "timeout_s": 1}}})
	b.commit("a check with a one second cap")
	code, doc := gateJSON(t, b, "preflight", "--json")
	row := checkRows(doc)["slow"]
	if code != 1 || row["status"] != "fail" || row["seconds"].(float64) > 20 {
		t.Fatalf("a check past its cap: %d %v", code, row)
	}
	// "over the 356 s wall-clock cap" named neither the request's limit nor the line it had waited in (Prana, 22 December 2026).
	if log := readText(t, fmt.Sprint(row["log"])); !strings.Contains(log, "over the 1 s wall-clock cap: its own limit, or what was left of the request's 3600 s of work. Time in line is not counted.") {
		t.Fatalf("which limit ended it is not said: %s", log)
	}
}

// A program that is not on PATH is the machine's fault, exit 2, and never reported as code that failed (RightPass, 22 December 2026).
func TestChecksAMissingToolIsNotTheCodesFailure(t *testing.T) {
	b := newBox(t)
	lost := map[string]any{"id": "lost", "cmd": "gate-toy-no-such-tool --version"}
	b.writeConfig(map[string]any{"checks": []map[string]any{lost, {"id": "ok", "cmd": stepCmd("pass")}}})
	b.commit("a check whose tool is missing")
	if code, out, said := b.gate("preflight"); code != 2 || !strings.Contains(said, "tool-missing: ") {
		t.Fatalf("a missing tool: %d\n%s%s", code, out, said)
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{lost, {"id": "bad", "cmd": stepCmd("fail", "1")}}})
	b.commit("and one that fails by itself")
	if code, out, said := b.gate("preflight"); code != 1 || strings.Contains(said, "tool-missing: ") {
		t.Fatalf("a missing tool hid code that failed: %d\n%s%s", code, out, said)
	}
}

// A run says what it is doing while it does it, and `gate status` knows it by its run and by its job. A build printed nothing until it ended, so
// slow, stuck and failed looked alike, and status answered "no such run" (CodeRight, HeardRight, Legion, Prana, 22 December 2026).
func TestBuildSaysWhatItRunsWhileItRuns(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("a.txt", "a\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"a.txt"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("hold", hold)}}}})
	b.commit("a build that takes a while")
	saidTo := filepath.Join(b.tmp, "said.txt")
	out, err := os.Create(saidTo)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	c := exec.Command(b.bin, "build", "--workspace", "ws")
	c.Dir, c.Env, c.Stderr = b.repo, b.envList(), out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ws b:1 runs, log ", "ws build:1 runs, log ", "still running after 10 s: "} {
		for end := time.Now().Add(hangGuard); !strings.Contains(readText(t, saidTo), want); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("a running build never said %q:\n%s", want, readText(t, saidTo))
			}
		}
	}
	_, doc := gateJSON(t, b, "status", "--folder", b.repo, "--json")
	run := fmt.Sprint(doc["running"].([]any)[0].(map[string]any)["run_id"])
	jobs, _ := os.ReadDir(filepath.Join(b.home, "jobs"))
	if len(jobs) != 1 {
		t.Fatalf("the jobs of one build: %v", jobs)
	}
	for _, id := range []string{run, jobs[0].Name()} {
		if code, rec := gateJSON(t, b, "status", id, "--json"); code != 0 || rec["state"] != "running" || rec["run_id"] != run {
			t.Fatalf("gate status %s of a running build: %d %v", id, code, rec)
		}
	}
	_ = os.Remove(hold)
	if err := c.Wait(); err != nil {
		t.Fatalf("the build: %v\n%s", err, readText(t, saidTo))
	}
}

// Go ends a package's tests after 10 minutes by itself; on a busy Dell that failed three of Legion's packages (22 December 2026).
func TestDiscoverAGoSuiteIsNotEndedByGosOwnLimit(t *testing.T) {
	b := newBox(t)
	b.write("go.mod", "module probe\n\ngo 1.21\n")
	b.write("a.go", "package probe\n")
	b.write(".gate.toml", "[workspace.probe]\ndir = \".\"\nkind = \"go\"\ntoolchain = \""+goToolchain(t)+"\"\n")
	b.commit("a Go module that names no test step")
	if code, out, said := b.gate("preflight", "--dry-run"); code != 0 || !strings.Contains(out, "go test -count=1 -timeout=55m ./...") {
		t.Fatalf("the steps of a Go module: %d\n%s%s", code, out, said)
	}
}

func TestChecksOnlyTheNamedEnvironmentReachesACheck(t *testing.T) {
	b := newBox(t)
	b.env["GATE_E2E_SECRET"], b.env["GATE_E2E_NAMED"] = "hidden", "shown"
	if runtime.GOOS == "windows" { // Windows' own spelling: with the gate's PATH beside it, a step got either of the two
		b.env["Path"] = either(b.env["Path"] != "", b.env["Path"], b.env["PATH"])
		delete(b.env, "PATH")
	}
	list := "env = [\"GATE_E2E_NAMED\"]\n"
	const checks = 8 // which of the two it got was chance
	for i := 0; i < checks; i++ {
		list += fmt.Sprintf("[[check]]\nid = \"env%d\"\ncmd = ", i) + tomlString(stepCmd("envdump", b.ledger, "check", "GATE_E2E_SECRET", "GATE_E2E_NAMED", "PATH")) + "\n"
	}
	b.write(".gate.toml", list)
	b.commit("a check that dumps its environment")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	seen := b.ledgerEvents("env")
	if len(seen) != checks {
		t.Fatalf("the env events: %v", seen)
	}
	path := seen[0]["env"].(map[string]any)["PATH"]
	for _, ev := range seen {
		got := ev["env"].(map[string]any)
		if got["GATE_E2E_SECRET"] != nil || got["GATE_E2E_NAMED"] != "shown" || path == nil || got["PATH"] != path {
			t.Fatalf("what the check was given: %v", got)
		}
	}
}

func TestChecksOfAnotherSystemAreLeftOut(t *testing.T) {
	b := newBox(t)
	other := map[string]string{"linux": "windows", "darwin": "windows", "windows": "linux"}[runtime.GOOS]
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "here", "cmd": stepCmd("pass")},
		{"id": "elsewhere", "cmd": stepCmd("fail", "1"), "systems": []string{other}}}})
	b.commit("a check for another system")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || checkRows(doc)["elsewhere"] != nil || checkRows(doc)["here"] == nil {
		t.Fatalf("a check of %s: %d %v", other, code, checkRows(doc))
	}
}

// Adrian, 22 December 2026: checks and builds run on the files on disk, with no copy, and an agent's hook refuses edits
// there while they run. The folder must hold the commit when a run starts; an edit that slips past the hook costs the
// run its pass and nobody their file; and whoever needs the folder can see what holds it and stop it.
func TestChecksAndBuildsRunInTheFolderAndHoldIt(t *testing.T) {
	b := newBox(t)
	hold := filepath.Join(b.tmp, "hold")
	b.write("src/a.txt", "committed\n")
	b.write(".gitignore", "local.env\n")
	b.write("local.env", "kept out of git\n") // L230: a build sees its folder's ignored files; a copy of the commit had none
	standardStub(b.write)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "reads", "cmd": stepCmd("check", b.ledger, "reads"), "reads": []string{"src"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src"}, "b": []string{stepCmd("pass")},
			"build": []string{stepCmd("needs", "local.env") + " && " + stepCmd("step", b.ledger, "build", "src/a.txt", "0") + " && " + stepCmd("hold", hold)}, "tests": []string{stepCmd("pass")}}}})
	sha := b.commit("committed")
	b.write("src/a.txt", "edited and not committed\n")
	b.write("src/untracked.txt", "new\n")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "src/a.txt, src/untracked.txt") || len(b.ledgerEvents("check")) != 0 {
		t.Fatalf("preflight of a folder that is not the commit: %d %v", code, doc)
	}
	b.git("checkout", "-q", "--", "src/a.txt")
	_ = os.Remove(filepath.Join(b.repo, "src", "untracked.txt"))
	for _, hide := range []string{"skip-worktree", "assume-unchanged"} { // a sparse checkout lacks files that git's status does not name
		b.git("update-index", "--"+hide, "src/a.txt")
		if code, doc := gateJSON(t, b, "preflight", "--json"); code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "src/a.txt") {
			t.Fatalf("preflight of a folder with a file under %s: %d %v", hide, code, doc)
		}
		b.git("update-index", "--no-"+hide, "src/a.txt")
	}
	b.write("src/a.txt", "committed\r\n") // L229: other line endings are other files
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "src/a.txt") {
		t.Fatalf("preflight of a file with other line endings: %d %v", code, doc)
	}
	b.git("checkout", "-q", "--", "src/a.txt")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || doc["commit"] != sha {
		t.Fatalf("preflight of the commit on disk: %d %v", code, doc)
	}
	b.write("src/a.txt", "edited after the pass\n") // a stored pass is the commit's: nothing runs, so nothing is asked of the folder
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || checkRows(doc)["reads"]["cached"] != true {
		t.Fatalf("a stored pass under an edited folder: %d %v", code, doc)
	}
	b.git("checkout", "-q", "--", "src/a.txt")
	beside := filepath.Join(b.tmp, "beside")
	b.git("worktree", "add", "-q", "--detach", beside)
	if code, _, said := b.gateIn(beside, "build", "--workspace", "ws"); code != 2 || !strings.Contains(said, "worktree: builds run only in the main checkout") {
		t.Fatalf("a build in a worktree: %d %s", code, said)
	}
	if code, out, said := b.gateIn(beside, "preflight"); code != 0 {
		t.Fatalf("a preflight in a worktree: %d %s%s", code, out, said)
	}
	running := func(path string) []any {
		t.Helper()
		code, doc := gateJSON(t, b, "status", "--folder", path, "--json")
		if code != 0 {
			t.Fatalf("status --folder %s: %d %v", path, code, doc)
		}
		return doc["running"].([]any)
	}
	start := func(steps int) (ended chan int, said *string) {
		_ = b.held(hold)
		ended, said = make(chan int, 1), new(string)
		go func() {
			code, out, errOut := b.gate("build", "--workspace", "ws")
			*said = out + errOut
			ended <- code
		}()
		for end := time.Now().Add(hangGuard); len(b.ledgerEvents("")) < steps; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the build step never ran")
			}
		}
		return ended, said
	}
	before := len(b.ledgerEvents(""))
	ended, said := start(before + 1)
	runs := running(filepath.Join(b.repo, "src", "not", "there", "yet.txt"))
	if len(runs) != 1 || runs[0].(map[string]any)["route"] != "build" || runs[0].(map[string]any)["commit"] != sha {
		t.Fatalf("what holds the folder of a running build: %v", runs)
	}
	if other := running(beside); len(other) != 0 {
		t.Fatalf("a build holds another worktree of its repository: %v", other)
	}
	b.write("src/a.txt", "somebody's work\n")
	_ = os.Remove(hold)
	if code := <-ended; code != 1 || !strings.Contains(*said, "files changed while this step ran: src/a.txt") {
		t.Fatalf("a build whose folder was edited under it: %d\n%s", code, *said)
	}
	if got := readText(t, filepath.Join(b.repo, "src", "a.txt")); got != "somebody's work\n" {
		t.Fatalf("the edit was not left alone: %q", got)
	}
	if code, out, _ := b.gate("stored", "--workspace", "ws", "--to", "build"); code == 0 {
		t.Fatalf("a build of other files is stored as the commit's: %s", out)
	}
	if left := running(b.repo); len(left) != 0 {
		t.Fatalf("an ended build still holds the folder: %v", left)
	}
	b.git("checkout", "-q", "--", "src/a.txt")
	ended, _ = start(before + 2)
	id := fmt.Sprint(running(b.repo)[0].(map[string]any)["run_id"])
	if code, out, _ := b.gate("cancel", id); code != 0 || <-ended == 0 || len(running(b.repo)) != 0 {
		t.Fatalf("gate cancel of a build in another terminal: %d %s", code, out)
	}
}

func TestChecksPreflightNamesAnEarlierCommitAndARepositoryPath(t *testing.T) {
	b := newBox(t)
	b.write("src/a.txt", "one\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "reads", "cmd": stepCmd("pass"), "reads": []string{"src"}}}})
	first := b.commit("first")
	b.write("src/a.txt", "two\n")
	b.commit("second")
	code, doc := gateJSON(t, b, "preflight", "--commit", first, "--json")
	if code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "folder-moved") {
		t.Fatalf("a commit that is not on disk: %d %v", code, doc)
	}
	b.git("checkout", "-q", first)
	if code, doc = gateJSON(t, b, "preflight", "--commit", first, "--json"); code != 0 || doc["commit"] != first {
		t.Fatalf("--commit: %d %v", code, doc)
	}
	b.git("checkout", "-q", "-")
	b.write(".legion/cache/ground-index.json", "{}\n") // L300: Legion writes its notes while a chat works
	elsewhere := t.TempDir()
	if code, doc = func() (int, map[string]any) { return gateJSONIn(t, b, elsewhere, "preflight", b.repo, "--json") }(); code != 0 || doc["commit"] == first {
		t.Fatalf("a repository path from another folder: %d %v", code, doc)
	}
}

func TestChecksAGoFailureOfTheTestStageIsExit1AndKeepsTheRecord(t *testing.T) {
	b := newBox(t)
	b.write("go.mod", "module probe\n\ngo 1.21\n")
	b.write("a.go", "package probe\n")
	b.write("a_test.go", "package probe\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"broken on purpose\") }\n")
	b.writeConfig(map[string]any{
		"workspaces": []map[string]any{{"id": "probe", "dir": ".", "kind": "go", "reads": []string{"go.mod", "a.go", "a_test.go"},
			"toolchain": goToolchain(t), "tests": []string{"go test ./..."}}}})
	sha := b.commit("a Go workspace with a failing test")
	code, doc := gateJSON(t, b, "build", "--workspace", "probe", "--json")
	if code != 1 || doc["status"] != "fail" {
		t.Fatalf("a failing Go test: %d %v", code, doc)
	}
	test := readResult(t, stageDir(t, b, sha), "test")
	if test["status"] != "fail" || test["counts"].(map[string]any)["fail"] != float64(1) {
		t.Fatalf("test.json: %v", test)
	}
	if code, _, _ := b.gate("stored", "--to", "build"); code != 2 && code != 1 {
		t.Fatalf("a commit whose tests failed is stored as passing: %d", code)
	}
}

func goToolchain(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// A [package] step belongs to Stage 2's last class: `gate build` leaves it alone, `gate build --to package` runs it,
// and the files it declares are stored in build.json and named by `gate stored --to package`.
func TestGateBuildToPackage(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"pkg_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	b.write("qualification-gate/src/main.go", "package main\n") // R5: only RightKit and the gate itself declare package steps
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.write(".gate.toml", "[workspace.root]\n"+
		"package = [\n  { cmd = '"+stepCmd("made", "pkg.txt", "packed")+"', outputs = [\"pkg.txt\"] },\n  '"+stepCmd("check", b.ledger, "packaged")+"',\n]\n")
	sha := b.commit("a Rust workspace with a package step")
	dir := stageDir(t, b, sha)
	packaged := func() int { return len(b.ledgerEvents("check")) }

	if code, doc := gateJSON(t, b, "build", ".", "--workspace", "root", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("gate build .: %d %v", code, doc)
	}
	if packaged() != 0 {
		t.Fatalf("gate build . ran the [package] step")
	}
	for _, step := range readResult(t, dir, "build")["workspaces"].(map[string]any)["root"].(map[string]any)["steps"].([]any) {
		if strings.HasPrefix(step.(map[string]any)["name"].(string), "package") {
			t.Fatalf("build.json lists a package step after gate build .: %v", step)
		}
	}

	if code, doc := gateJSON(t, b, "build", ".", "--workspace", "root", "--to", "package", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("gate build . --to package: %d %v", code, doc)
	}
	if packaged() != 1 {
		t.Fatalf("gate build . --to package ran the [package] step %d times, not once", packaged())
	}
	var kept map[string]any
	for _, step := range readResult(t, dir, "build")["workspaces"].(map[string]any)["root"].(map[string]any)["steps"].([]any) {
		if s := step.(map[string]any); s["name"] == "package:1" {
			kept, _ = s["sha256"].(map[string]any)
		}
	}
	if kept["pkg.txt"] == nil {
		t.Fatalf("build.json does not record the declared output pkg.txt: %v", kept)
	}
	code, out, _ := b.gate("stored", ".", "--to", "package")
	if code != 0 || !strings.Contains(out, `"pkg.txt"`) || !strings.Contains(out, `"not_stored": []`) {
		t.Fatalf("gate stored --to package: %d %s", code, out)
	}
}
