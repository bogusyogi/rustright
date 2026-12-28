package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// What a check is given, when it is asked again, and what is said of one that fails.
func TestJourneyChecksAndTheirAnswers(t *testing.T) {
	j := newJourney(t)
	reader := either(runtime.GOOS == "windows", "sort", "cat") // ends only at the end of its input

	j.step("checks run beside each other with the environment they name", func(t *testing.T) {
		j.clear()
		j.env["GATE_E2E_SECRET"], j.env["GATE_E2E_NAMED"] = "hidden", "shown"
		if runtime.GOOS == "windows" { // Windows' own spelling: with the gate's PATH beside it, a step got either of the two
			j.env["Path"] = either(j.env["Path"] != "", j.env["Path"], j.env["PATH"])
			delete(j.env, "PATH")
		}
		const dumps = 8 // which of the two it got was chance
		checks := []map[string]any{check("reads-input", reader, "timeout_s", 30), check("warns", "echo warning: not signed 1>&2")}
		for i := 0; i < dumps; i++ {
			checks = append(checks, check(fmt.Sprintf("env%d", i), stepCmd("envdump", j.ledger, "check", "GATE_E2E_SECRET", "GATE_E2E_NAMED", "PATH")))
		}
		for _, id := range []string{"a", "b", "c", "d"} {
			checks = append(checks, check(id, stepCmd("sleep", "2")))
		}
		cfg := planOf(checks)
		cfg["env"] = []string{"GATE_E2E_NAMED"}
		j.plan(cfg)
		in, open, err := os.Pipe() // a terminal nobody types into: never written, closed only when the step ends
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = in.Close(); _ = open.Close() }()
		c := fixtureCommand(j.bin, "preflight")
		c.Dir, c.Env, c.Stdin = j.repo, j.envList(), in
		raw, err := c.CombinedOutput()
		said := string(raw)
		_, tail, found := strings.Cut(said, " failed  (")
		text, _, _ := strings.Cut(tail, " s)")
		total, bad := strconv.ParseFloat(text, 64)
		if err != nil || !found || bad != nil {
			t.Fatalf("a check was given the caller's input, or a warning needed approval: %v %s", err, said)
		}
		seen := j.ledgerEvents("env")
		if len(seen) != dumps {
			t.Fatalf("the env events: %v", seen)
		}
		path := at(seen[0], "env", "PATH")
		for _, ev := range seen {
			if at(ev, "env", "GATE_E2E_SECRET") != nil || at(ev, "env", "GATE_E2E_NAMED") != "shown" || path == nil || at(ev, "env", "PATH") != path {
				t.Errorf("what the check was given: %v", ev)
			}
		}
		records, _ := filepath.Glob(filepath.Join(j.home, "results", "*", "*", "preflight.json"))
		if len(records) != 1 {
			t.Fatalf("the records of one preflight: %v", records)
		}
		var doc map[string]any
		_ = json.Unmarshal([]byte(readText(t, records[0])), &doc)
		sum, longest := 0.0, 0.0
		for _, row := range checkRows(doc) {
			s := row["seconds"].(float64)
			sum, longest = sum+s, max(longest, s)
		}
		if total >= sum-1 || total < longest { // on three cores or more
			t.Errorf("elapsed %.2f s, longest check %.2f, sum %.2f", total, longest, sum)
		}
	})

	lost := check("lost", "gate-toy-no-such-tool --version")
	j.step("a failure, a limit and a missing tool are told apart", func(t *testing.T) {
		j.clear()
		j.plan(planOf([]map[string]any{lost, check("ok", stepCmd("pass"))}))
		contains(t, "a missing tool", j.say(2, "preflight"), "tool-missing: ")
		j.plan(planOf([]map[string]any{lost, check("bad", stepCmd("fail", "3")), check("slow", stepCmd("sleep", "30"), "timeout_s", 1)}))
		if said := j.say(1, "preflight"); strings.Contains(said, "tool-missing: ") {
			t.Errorf("a missing tool hid code that failed: %s", said)
		}
		rows := checkRows(j.ask(1, "preflight")) // a failed check is not kept: it runs again
		if rows["bad"]["status"] != "fail" || rows["bad"]["cached"] == true || rows["slow"]["status"] != "fail" || rows["slow"]["seconds"].(float64) > 20 {
			t.Errorf("the failed checks: %v", rows)
		}
		if why := fmt.Sprint(rows["bad"]["reason"], ",", rows["slow"]["reason"], ",", rows["lost"]["reason"]); why != ",timed-out,tool-missing" {
			t.Errorf("why each did not pass: %s", why)
		}
		contains(t, "the limit that ended it", readText(t, fmt.Sprint(rows["slow"]["log"])),
			"over the 1 s wall-clock cap: its own limit, or what was left of the request's work time. Time in line is not counted.")
		j.plan(planOf([]map[string]any{check("bad", stepCmd("pass"))}))
		if doc := j.ask(0, "preflight"); doc["status"] != "pass" {
			t.Errorf("the fixed check: %v", doc)
		}
	})

	j.step("a check of one workspace runs only when that one is named", func(t *testing.T) {
		j.clear()
		j.write("a/in.txt", "1\n")
		j.write("b/in.txt", "1\n")
		j.plan(planOf([]map[string]any{check("of-a", j.note("of-a"), "workspace", "wa", "reads", []string{"a"}), check("of-b", j.note("of-b"), "workspace", "wb", "reads", []string{"b"}),
			check("of-all", j.note("of-all"), "reads", []string{"src.txt"})},
			map[string]any{"id": "wa", "dir": "a", "kind": "node", "reads": []string{"a"}, "b": []string{stepCmd("pass")}},
			map[string]any{"id": "wb", "dir": "b", "kind": "node", "reads": []string{"b"}, "b": []string{stepCmd("pass")}}))
		ask := func(name, ran, rows string) {
			t.Helper()
			_ = os.WriteFile(j.ledger, nil, 0o644)
			doc := j.ask(0, "preflight", "--workspace", name)
			var shown []string
			for _, row := range asList(doc["checks"]) {
				if id := row["id"].(string); id != "standard" {
					shown = append(shown, id)
				}
			}
			did := strings.Split(j.noted(), ",")
			sort.Strings(did)
			if strings.Join(did, ",") != ran || strings.Join(shown, ",") != rows {
				t.Errorf("%s: ran %v of %v, want %s of %s", name, did, shown, ran, rows)
			}
		}
		ask("wa", "of-a,of-all", "of-a,of-all")
		ask("wb", "of-b", "of-a,of-b,of-all") // the same files: what was asked for before stays asked, and is not run again
		j.write("b/in.txt", "2\n")
		ask("wa", "", "of-a,of-all")
		ask("wb", "of-b", "of-a,of-b,of-all")
	})

	j.step("a check that edits is named and its neighbour keeps its pass", func(t *testing.T) {
		j.clear()
		j.plan(planOf([]map[string]any{check("editor", stepCmd("sleep", "2")+" && "+stepCmd("edit", "src.txt", "changed"), "reads", []string{"src.txt"}),
			check("sibling", j.note("sibling"), "reads", []string{"src.txt"})}))
		rows := checkRows(j.ask(1, "preflight"))
		if j.noted() != "sibling" || rows["editor"]["status"] != "fail" || rows["sibling"]["status"] != "pass" {
			t.Errorf("the editing check is not told apart: %v, ran %s", rows, j.noted())
		}
	})

	j.step("a check is asked again when what it reads has changed", func(t *testing.T) {
		j.clear()
		tool := filepath.Join(j.tmp, "tool-version")
		says := func(version string) {
			if err := os.WriteFile(tool, []byte(version), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		says("tool 1")
		cfg := planOf([]map[string]any{check("reader", j.note("reader"), "reads", []string{"src"})})
		cfg["fingerprints"] = []string{stepCmd("print", tool)}
		j.write("src/a.sh", "#!/bin/sh\necho one\n")
		j.write("docs/readme.md", "one\n")
		j.plan(cfg)
		j.write(".gate.toml", readText(t, filepath.Join(j.repo, ".gate.toml"))+"\n[[check]]\nid = \"history\"\ncmd = '"+j.note("history")+"'\nreads = [\"src\"]\nreads_commit = true\n")
		first := j.commit("two checks")
		ask := func(why, want string) map[string]any {
			t.Helper()
			_ = os.WriteFile(j.ledger, nil, 0o644)
			doc := j.ask(0, "preflight")
			got := map[string]bool{}
			for _, name := range strings.Split(j.noted(), ",") {
				got[name] = true
			}
			for _, name := range []string{"reader", "history"} {
				if got[name] != strings.Contains(want, name) {
					t.Errorf("%s: %q ran, want %q", why, j.noted(), want)
				}
			}
			return doc
		}
		doc := ask("the first run", "reader history")
		owners := map[string]bool{}
		files, _ := filepath.Glob(filepath.Join(j.home, "cache", "*", "*.json"))
		for _, file := range files {
			var rec map[string]any
			if err := json.Unmarshal([]byte(readText(t, file)), &rec); err != nil {
				t.Fatal(err)
			}
			if rec["key"] != strings.TrimSuffix(filepath.Base(file), ".json") {
				t.Errorf("a stored pass without its key: %s %v", file, rec)
			}
			if id := fmt.Sprint(rec["id"]); strings.HasSuffix(id, "/reader") && rec["first_commit"] != first {
				t.Errorf("a stored pass without its commit: %v", rec)
			}
			owners[fmt.Sprint(rec["id"])] = true
		}
		if key := stageKey(t, j.envBox); !owners[key+"/reader"] || !owners[key+"/standard"] {
			t.Errorf("stored passes do not name their owners: %v", owners)
		}
		release := heldOpen(t, j.envBox, filepath.Join(j.resultsOf(doc), "preflight.json"))
		again := ask("nothing changed, and another program reads the result", "")
		if disk := readResult(t, j.resultsOf(again), "preflight"); checkRows(disk)["reader"]["cached"] != true {
			t.Errorf("a new read does not see the replaced result: %v", disk)
		}
		release()
		j.git("commit", "-q", "--allow-empty", "-m", "a new message, the same files")
		ask("a new commit of the same files", "history")
		j.write("docs/readme.md", "two\n")
		ask("a file neither reads", "history")
		j.write("src/a.sh", "#!/bin/sh\necho two\n")
		ask("the file both read", "reader history")
		if runtime.GOOS == "windows" { // git keeps the mode there; the disk has none
			j.git("add", "-A")
			j.git("update-index", "--chmod=+x", "src/a.sh")
		} else if err := os.Chmod(filepath.Join(j.repo, "src", "a.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		ask("only its mode", "reader history")
		says("tool 2")
		ask("another tool", "reader history")
		files, _ = filepath.Glob(filepath.Join(j.home, "cache", "*", "*.json"))
		for _, file := range files {
			var rec map[string]any
			_ = json.Unmarshal([]byte(readText(t, file)), &rec)
			rec["key"] = "made-under-another-schema"
			raw, _ := json.Marshal(rec)
			if err := os.WriteFile(file, raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ask("passes stored under other rules", "reader history")
		j.bin = gateAltBin
		if doc := ask("a newer Gate", ""); doc["schema"] != "rustright.preflight/1" {
			t.Errorf("the newer gate's answer: %v", doc)
		}
		if err := os.Remove(tool); err != nil {
			t.Fatal(err)
		}
		contains(t, "a tool that cannot be asked", j.say(2, "preflight"), "fingerprint")
	})

	j.step("hidden files, line endings and new files are what is on disk", func(t *testing.T) {
		j.clear()
		j.write("src/a.txt", "committed\n")
		j.plan(planOf([]map[string]any{check("reads", j.note("reads"), "reads", []string{"src"})}))
		sha := j.commit("committed")
		if doc := j.ask(0, "preflight"); doc["commit"] != sha {
			t.Errorf("a folder that is the commit is checked as %v", doc["commit"])
		}
		trees := map[string]bool{}
		differs := func(what string) {
			t.Helper()
			doc := j.ask(0, "preflight")
			if trees[doc["tree"].(string)] || checkRows(doc)["reads"]["cached"] != false {
				t.Errorf("%s was not checked as it is on disk: %v", what, doc)
			}
			trees[doc["tree"].(string)] = true
		}
		j.write("src/a.txt", "committed again\n")
		sha = j.commit("committed again")
		j.write("src/a.txt", "committed AGAIN\n") // the same size, in the same second
		differs("a file edited as soon as it was committed")
		j.write("src/a.txt", "committed\r\n")
		differs("a file with other line endings")
		j.write("src/untracked.txt", "new\n")
		differs("a file git does not know")
		for i, hide := range []string{"skip-worktree", "assume-unchanged"} { // git's status does not name an edit under these
			j.git("update-index", "--"+hide, "src/a.txt")
			j.write("src/a.txt", fmt.Sprintf("hidden edit %d\n", i))
			differs("a file under " + hide)
			j.git("update-index", "--no-"+hide, "src/a.txt")
		}
		j.write("src/a.txt", "never checked\n")
		unchecked := j.commit("never checked")
		j.write("src/a.txt", "something else\n")
		contains(t, "a commit that is not on disk and was never checked", j.say(2, "preflight", "--commit", unchecked), "folder-")
		j.git("checkout", "-q", "-f", sha)
		j.write(".legion/cache/ground-index.json", "{}\n") // Legion writes its notes while a chat works
		_ = os.Remove(filepath.Join(j.repo, "src", "untracked.txt"))
		if code, doc := gateJSONIn(t, j.envBox, j.tmp, "preflight", j.repo, "--commit", sha, "--json"); code != 0 || doc["commit"] != sha {
			t.Errorf("a commit that is on disk, asked from another folder: %d %v", code, doc)
		}
		j.git("checkout", "-q", "-")
	})

	j.step("git is not asked more often when there are more files", func(t *testing.T) {
		j.clear()
		write := func(files int, text string) {
			for i := 0; i < files; i++ {
				j.write(fmt.Sprintf("src/f%d.txt", i), fmt.Sprintf("%s %d of %d\n", text, i, files))
			}
		}
		j.plan(planOf([]map[string]any{check("c", stepCmd("pass"), "reads", []string{"src"})}, map[string]any{"id": "ws", "dir": ".", "reads": []string{"src"}, "b": []string{stepCmd("pass")}}))
		run := 0
		build := func() int {
			run++
			trace := filepath.Join(j.tmp, fmt.Sprintf("trace-%d", run))
			j.env["GIT_TRACE2_EVENT"] = trace
			defer delete(j.env, "GIT_TRACE2_EVENT")
			j.say(0, "build", "--workspace", "ws")
			return strings.Count(readText(t, trace), `"event":"start"`)
		}
		var starts [2][4]int
		for i, files := range []int{3, 300} {
			write(files, "one")
			starts[i][0], starts[i][1] = build(), build()
			j.commit("files")
			starts[i][2] = build()
			write(files, "two")
			starts[i][3] = build()
		}
		for k := range starts[0] {
			if starts[0][k] == 0 || starts[1][k] > starts[0][k]+2 {
				t.Errorf("git starts grew with the files: 3 files %v, 300 files %v", starts[0], starts[1])
			}
		}
	})
}

func longStepProgress(out string) bool {
	if !strings.Contains(out, "ws b:1 runs, log ") {
		return false
	}
	_, logPath, started := strings.Cut(out, "ws build:1 runs, log ")
	logPath, _, complete := strings.Cut(logPath, "\n")
	logPath = strings.TrimSpace(logPath)
	if !started || !complete || logPath == "" {
		return false
	}
	for line := range strings.SplitSeq(out, "\n") {
		elapsed, ok := strings.CutPrefix(strings.TrimSpace(line), "still running after ")
		if !ok {
			continue
		}
		seconds, heartbeatPath, found := strings.Cut(elapsed, " s: ")
		n, err := strconv.Atoi(seconds)
		if found && err == nil && n >= 10 && strings.TrimSpace(heartbeatPath) == logPath {
			return true
		}
	}
	return false
}

func TestLongStepProgress(t *testing.T) {
	const started = "ws b:1 runs, log prep.log\r\nws build:1 runs, log work.log\r\n"
	for _, tc := range []struct {
		line string
		want bool
	}{
		{"", false},
		{"still running after 9 s: work.log\r\n", false},
		{"still running after 11 s: prep.log\r\n", false},
		{"still running after 10 s: work.log\r\n", true},
		{"still running after 11 s: work.log\r\n", true},
	} {
		if got := longStepProgress(started + tc.line); got != tc.want {
			t.Errorf("heartbeat %q: got %t, want %t", tc.line, got, tc.want)
		}
	}
}

func TestJourneyCompilerQueueIsShared(t *testing.T) {
	// OD-27 includes the test harness itself. Both disposable binaries
	// must see the actual fixed machine cache, even under another home.
	b := newBox(t)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(me.HomeDir, ".cache", "RustRight")
	switch runtime.GOOS {
	case "darwin":
		if info, err := os.Stat("/Volumes/D"); err == nil && info.IsDir() {
			want = "/Volumes/D/RustRight/cache"
		}
	case "windows":
		if info, err := os.Stat(`D:\`); err == nil && info.IsDir() {
			want = `D:\RustRightGate\cache`
		}
	}
	for _, bin := range []string{gateBin, gateAltBin} {
		b.bin = bin
		b.env["GATE_CACHE_DIR"] = filepath.Join(b.tmp, "override")
		if got := b.sharedDir(); got != want {
			t.Fatalf("fixture cache for %s is %s, want %s", bin, got, want)
		}
	}
}

// What a build step is given, what is said while it runs, and what is left when it ends.
func TestJourneyWhatABuildStepIsGiven(t *testing.T) {
	j := newJourney(t)

	// RightKit, 23 December 2026: a version raise of one crate reran the tests of its CI scripts in every build, 31 to 261 s on the Dell.
	j.step("a check does not read what its reads exclude, and an entry that names nothing is refused", func(t *testing.T) {
		j.clear()
		j.write("src/a.txt", "one\n")
		j.write("src/versions.json", "{\"v\": 1}\n")
		j.write("src/made/out.txt", "one\n")
		with := func(reads string) {
			j.write(".gate.toml", "[[check]]\nid = \"skipper\"\ncmd = '"+j.note("skipper")+"'\nreads = ["+reads+"]\n")
		}
		with(`"src", "!src/versions.json", "!src/made"`)
		ran := func(why string, want bool) {
			t.Helper()
			_ = os.WriteFile(j.ledger, nil, 0o644)
			j.ask(0, "preflight")
			if got := j.noted() == "skipper"; got != want {
				t.Errorf("%s: the check ran %v, want %v", why, got, want)
			}
		}
		ran("the first time", true)
		ran("nothing changed", false)
		j.write("src/versions.json", "{\"v\": 2}\n")
		j.write("src/made/out.txt", "two\n")
		ran("the excluded file and folder changed", false)
		j.write("src/a.txt", "two\n")
		ran("a file beside them changed", true)
		for reads, want := range map[string]string{`"src/*.json"`: "names nothing", `"src", "!docs/notes.md"`: "lies in no folder this check reads", `"src", "!src/*.json"`: "names nothing"} {
			with(reads)
			contains(t, "reads = ["+reads+"]", j.say(2, "preflight"), want, "checks[")
		}
	})

	j.step("the machine's folder, cores and priority, whatever the caller says", func(t *testing.T) {
		mine := filepath.Join(j.tmp, "mine")
		for _, name := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR", "CARGO_BUILD_BUILD_DIR", "GATE_CACHE_DIR", "GATE_BUILD_DIR", "GATE_TARGET_DIR"} {
			j.env[name] = mine
		}
		want := strconv.Itoa(max(1, runtime.NumCPU()*8/10))
		if runtime.GOOS == "linux" && os.Getenv("GITHUB_ACTIONS") == "true" {
			want = strconv.Itoa(runtime.NumCPU())
		}
		me, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(me.HomeDir, ".cache", "RustRight")
		fixed := map[string][2]string{"darwin": {"/Volumes/D", "/Volumes/D/RustRight/cache"}, "windows": {`D:\`, `D:\RustRightGate\cache`}}[runtime.GOOS]
		if disk, err := os.Stat(fixed[0]); fixed[0] != "" && err == nil && disk.IsDir() {
			root = filepath.FromSlash(fixed[1])
		}
		own := fixtureCommand(testStepBin, "priority", j.ledger, "caller")
		own.Env = j.envList()
		if out, err := own.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		j.clear()
		standardStub(j.write)
		cfg := planOf(nil, space("ws", map[string]any{"kind": "node",
			"b":     []string{stepCmd("priority", j.ledger, "b") + " && " + stepCmd("envdump", j.ledger, "step", "CARGO_BUILD_JOBS", "GATE_JOBS")},
			"build": []string{stepCmd("step", j.ledger, "build", "src.txt", "1") + " && " + stepCmd("priority", j.ledger, "build")},
			"tests": []string{stepCmd("priority", j.ledger, "tests") + " && " + stepCmd("sleep", "1")}}))
		cfg["env"] = []string{"CARGO_BUILD_JOBS", "GATE_JOBS"}
		j.plan(cfg)
		for _, asked := range []string{"NaN", "100000"} {
			j.env["CARGO_BUILD_JOBS"], j.env["GATE_JOBS"] = asked, asked
			doc := j.ask(0, "build", "--workspace", "ws")
			if asked == "100000" { // its own time, and the whole run's: what neither a step nor a wait explains can be seen
				steps, _ := at(doc, "build", "workspaces", "ws", "steps").([]any)
				var took float64
				for _, s := range steps {
					if at(s, "name") == "build:1" {
						took, _ = at(s, "seconds").(float64)
					}
				}
				if total, _ := doc["seconds"].(float64); took < 0.9 || total < 2 {
					t.Errorf("a build step of a second took %v, the run %v", took, doc["seconds"])
				}
			}
		}
		shares, builds := j.ledgerEvents("env"), j.ledgerEvents("step")
		if len(shares) != 2 || len(builds) != 2 {
			t.Fatalf("two values of a named variable did not run the steps twice: %v %v", shares, builds)
		}
		for _, ev := range shares {
			if at(ev, "env", "CARGO_BUILD_JOBS") != want || at(ev, "env", "GATE_JOBS") != want {
				t.Errorf("the caller's share reached a step: %v, want %s", ev, want)
			}
		}
		for _, ev := range builds {
			target, _ := ev["target"].(string)
			if ev["build_dir"] != filepath.Join(root, "cargo-build") || !strings.HasPrefix(target, filepath.Join(j.home, "builds")) || ev["jobs"] != want {
				t.Errorf("a step builds in %v with target %v and %v jobs; want %s, the gate's own and %s", ev["build_dir"], target, ev["jobs"], filepath.Join(root, "cargo-build"), want)
			}
		}
		said := j.ledgerEvents("priority")
		if len(said) != 7 {
			t.Fatalf("want the caller and six steps: %v", said)
		}
		for _, step := range said[1:] {
			// the tests' own priority is measured in the queue journey: this suite is itself run as a test
			if (step["where"] != "tests" || runtime.GOOS == "windows") && step["value"] != said[0]["value"] {
				t.Errorf("%v runs at priority %v, its caller at %v", step["where"], step["value"], said[0]["value"])
			}
		}
	})

	j.step("a long step says it is running, and its failure keeps the step", func(t *testing.T) {
		j.clear()
		hold := j.held(filepath.Join(j.tmp, "hold"))
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{stepCmd("pass")}, "build": []string{stepCmd("hold", hold) + " && " + stepCmd("fail", "7")}})))
		run := j.start(j.repo, "build", "--workspace", "ws", "--json")
		deadline := time.NewTimer(45 * time.Second)
		defer deadline.Stop()
		poll := time.NewTicker(50 * time.Millisecond)
		defer poll.Stop()
		for !longStepProgress(run.err()) {
			select {
			case <-run.ended:
				t.Fatalf("build ended before reporting live progress:\n%s%s", run.out(), run.err())
			case <-deadline.C:
				t.Errorf("build did not report live progress within 45 s:\n%s%s", run.out(), run.err())
				letGo(t, hold)
				t.FailNow()
			case <-poll.C:
			}
		}
		id := fmt.Sprint(at(j.ask(0, "status", "--folder", j.repo), "running", 0, "run_id"))
		jobs, _ := os.ReadDir(filepath.Join(j.home, "jobs"))
		job := jobs[len(jobs)-1].Name()
		for _, name := range []string{id, job} {
			if rec := j.ask(0, "status", name); rec["state"] != "running" || rec["run_id"] != id {
				t.Errorf("gate status %s of a running build: %v", name, rec)
			}
		}
		letGo(t, hold)
		if code := run.ends(); code != 1 {
			t.Fatalf("the held step that fails: exit %d", code)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(run.out()), &doc); err != nil {
			t.Fatalf("the machine answer: %v %s", err, run.out())
		}
		step := at(doc, "build", "workspaces", "ws", "steps", 1)
		_, log, _ := strings.Cut(run.err(), "ws build:1 runs, log ")
		log, _, _ = strings.Cut(log, "\n")
		if at(step, "name") != "build:1" || at(step, "status") != "fail" || !strings.Contains(readText(t, strings.TrimSpace(log)), "forced failure") {
			t.Errorf("the failed step and its reason were not kept: %v", step)
		}
	})

	j.step("a failure after a stored preflight shows its step and the end of its output", func(t *testing.T) {
		j.clear()
		var lines []string
		for i := 0; i < 40; i++ {
			lines = append(lines, stepCmd("say", "LINE-"+strconv.Itoa(100+i)))
		}
		j.plan(planOf([]map[string]any{check("ok", stepCmd("pass"), "reads", []string{"src.txt"})},
			space("ws", map[string]any{"build": []string{strings.Join(lines, " && ") + " && " + stepCmd("fail", "1")}})))
		j.ask(0, "preflight", "--workspace", "ws")
		judge := func(how, text string) {
			t.Helper()
			contains(t, how, text, "workspace ws: fail", "fail     build:1", "LINE-139")
			if strings.Contains(text, "LINE-105") {
				t.Errorf("%s: the tail is not bounded:\n%s", how, text)
			}
		}
		judge("the build", j.say(1, "build", "--workspace", "ws"))
		id := strings.TrimSpace(j.say(0, "build", "--workspace", "ws", "--detach"))
		j.say(1, "wait", id, "--timeout", "2400")
		judge("the detached run's log", readText(t, runStatusOf(t, j.envBox, id)["log"].(string)))
	})

	j.step("a build from a folder inside the project, with spaces in its name", func(t *testing.T) {
		spaced := j.project("repo with spaces")
		spaced.write("sub dir/in there.txt", "one\n")
		spaced.write("apps/deep/here.txt", "a\n")
		spaced.plan(planOf(nil, map[string]any{"id": "spaced", "dir": "sub dir", "reads": []string{"sub dir"},
			"build": []string{stepCmd("needs", "in there.txt"), j.note("built")}}))
		sha := spaced.commit("paths with spaces")
		code, doc := gateJSONIn(t, spaced, j.tmp, "build", spaced.repo, "--workspace", "spaced", "--json")
		if code != 0 || doc["commit"] != sha || j.noted() != "built" {
			t.Errorf("a path with spaces did not resolve: %d %v", code, doc)
		}
		if code, doc := gateJSONIn(t, spaced, filepath.Join(spaced.repo, "apps", "deep"), "build", "--workspace", "spaced", "--json"); code != 0 || doc["commit"] != sha || j.noted() != "built" {
			t.Errorf("asked from a nested folder: %d %v", code, doc)
		}
	})

	j.step("a build below an alias of its folder", func(t *testing.T) {
		j.clear()
		alias := filepath.Join(j.tmp, "alias")
		if runtime.GOOS == "windows" {
			if out, err := fixtureCommand("cmd", "/c", "mklink", "/J", alias, j.tmp).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		} else if err := os.Symlink(j.tmp, alias); err != nil {
			t.Fatal(err)
		}
		j.env["GATE_HOME"] = filepath.Join(alias, "not", "made", "yet")
		j.plan(planOf(nil, space("ws", map[string]any{"build": []any{makes(stepCmd("made", "in.txt", "ok"), "in.txt")}})))
		aliased := filepath.Join(alias, "repo")
		for _, args := range [][]string{{"preflight", "--workspace", "ws"}, {"build", "--workspace", "ws"}, {"stored", "--to", "build"}} {
			if code, out, errOut := j.gateIn(aliased, args...); code != 0 {
				t.Errorf("gate %v below an alias, home not made yet: %d %s %s", args, code, out, errOut)
			}
		}
		j.say(0, "stored", "--to", "build") // the real path finds what the alias stored
		if code, doc := gateJSON(t, j.envBox, "status", "--folder", filepath.Join(aliased, "not", "there", "yet.txt"), "--json"); code != 0 || doc["running"] == nil {
			t.Errorf("status of a child not made yet below an alias: %d %v", code, doc)
		}
	})
}

// The trunk moves while a build waits and again after it passed: a fetch does it, and so does a push of the commit itself. The build had then
// been refused for want of its own preflight, and what it stored was no longer found (the review of 0.6.36, 25 December 2026).
func TestJourneyTheTrunkMovesUnderABuild(t *testing.T) {
	j := newJourney(t)
	const trunk = "git update-ref refs/remotes/origin/main "
	j.write("src.txt", "one\n")
	j.plan(planOf(nil, space("ws", map[string]any{"build": []string{stepCmd("pass")}})))
	// The check moves the trunk itself, which is what a fetch between the checks and the build's turn does.
	j.write(".gate.toml", readText(t, filepath.Join(j.repo, ".gate.toml"))+"\n[[check]]\nid = \"history\"\ncmd = '"+trunk+"HEAD && "+j.note("history")+"'\nreads = [\"src.txt\"]\nreads_commit = true\n")
	first := j.commit("a check that reads history")
	j.step("the build goes on under what its checks were asked", func(t *testing.T) {
		if doc := j.ask(0, "build", "--workspace", "ws"); at(doc, "build", "status") != "pass" {
			t.Errorf("the build: %v", at(doc, "build"))
		}
	})
	j.step("what it stored is found after the trunk has moved again", func(t *testing.T) {
		j.write("other.txt", "two\n")
		second := j.commit("another")
		j.git("update-ref", "refs/remotes/origin/main", second)
		j.ask(0, "stored", "--commit", first, "--to", "build", "--workspace", "ws")
	})
	j.step("a new preflight asks the check anew", func(t *testing.T) {
		j.git("reset", "-q", "--hard", first)
		_ = os.WriteFile(j.ledger, nil, 0o644)
		j.ask(0, "preflight", "--workspace", "ws")
		if got := j.noted(); !strings.Contains(got, "history") {
			t.Errorf("the check was answered from another trunk: %q", got)
		}
	})
}
