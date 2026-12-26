package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// detached starts a command with --detach --json and gives the run id it answered with, at once.
func detached(t *testing.T, b *envBox, args ...string) string {
	t.Helper()
	code, doc := gateJSON(t, b, append(args, "--detach", "--json")...)
	id, _ := doc["run_id"].(string)
	if code != 0 || id == "" || doc["state"] != "running" || doc["route"] != args[0] || len(doc["commit"].(string)) != 40 {
		t.Fatalf("gate %v --detach: %d %v", args, code, doc)
	}
	return id
}

func runStatusOf(t *testing.T, b *envBox, id string) map[string]any {
	t.Helper()
	code, doc := gateJSON(t, b, "status", id, "--json")
	if code != 0 {
		t.Fatalf("gate status %s: %d %v", id, code, doc)
	}
	return doc
}

// A run that goes on by itself: started, waited for, asked about, cancelled and killed from other terminals.
func TestJourneyRunsFromAnotherTerminal(t *testing.T) {
	j := newJourney(t)
	hold := filepath.Join(j.tmp, "hold")
	wait := func(want int, ids ...string) string {
		j.t.Helper()
		return j.say(want, append(append([]string{"wait"}, ids...), "--timeout", "2400")...)
	}
	held := func() string {
		j.clear()
		_ = j.held(hold)
		j.plan(planOf([]map[string]any{check("slow", j.note("started")+" && "+stepCmd("hold", hold))}))
		id := detached(j.t, j.envBox, "preflight")
		j.awaits("started")
		return id
	}
	var passed, failed string

	j.step("its id comes at once, and its record tells how it went", func(t *testing.T) {
		passed = held()
		doc := runStatusOf(t, j.envBox, passed)
		if doc["state"] != "running" || doc["status"] != "running" || doc["route"] != "preflight" || doc["run_id"] != passed {
			t.Errorf("a running run: %v", doc)
		}
		j.say(4, "wait", passed, "--timeout", "1")
		record := filepath.Join(j.home, "runs", passed+".json") // success written while the runner lives and holds its lock
		early := map[string]any{}
		for k, v := range doc {
			early[k] = v
		}
		early["state"], early["status"], early["exit_code"] = "pass", "pass", 0
		if err := os.WriteFile(record, must(json.Marshal(early)), 0o644); err != nil {
			t.Fatal(err)
		}
		j.say(4, "wait", passed, "--timeout", "2")
		if err := os.WriteFile(record, must(json.Marshal(doc)), 0o644); err != nil {
			t.Fatal(err)
		}
		letGo(t, hold)
		wait(0, passed)
		doc = runStatusOf(t, j.envBox, passed)
		if doc["state"] != "pass" || doc["status"] != "pass" || doc["exit_code"] != float64(0) || doc["pid"] == float64(0) || !exists(doc["log"].(string)) {
			t.Errorf("an ended run: %v", doc)
		}
		when := func(key string) time.Time {
			text, _ := doc[key].(string)
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				t.Errorf("an ended run has no %s: %v", key, doc)
			}
			return at
		}
		if took := when("finished_at").Sub(when("started_at")); took < time.Second {
			t.Errorf("the interval of a run held for seconds is %s", took)
		}
		contains(t, "gate status in words", j.say(0, "status", passed), passed, "preflight", doc["commit"].(string)[:10])
		contains(t, "cancel of an ended run", j.say(1, "cancel", passed), "nothing to cancel")
		if doc := runStatusOf(t, j.envBox, passed); doc["state"] != "pass" {
			t.Errorf("cancelling an ended run changed it: %v", doc)
		}
	})

	j.step("a wait gives the run's own exit code, and the worst of several", func(t *testing.T) {
		j.clear()
		refused := detached(t, j.envBox, "preflight") // there is no step list
		wait(2, refused)
		j.plan(planOf([]map[string]any{check("bad", stepCmd("fail", "1"))}))
		failed = detached(t, j.envBox, "preflight")
		wait(1, failed)
		j.plan(planOf([]map[string]any{check("good", stepCmd("pass"))}))
		if fields := strings.Fields(j.say(0, "preflight", "--detach")); len(fields) != 1 { // without --json the run id is all that is printed
			t.Errorf("plain --detach: %q", fields)
		} else {
			passed = fields[0]
		}
		wait(1, passed, failed)
		wait(2, passed, failed, "no-such-run")
		for id, want := range map[string]string{passed: "pass", failed: "fail", refused: "refused"} {
			if doc := runStatusOf(t, j.envBox, id); doc["state"] != want {
				t.Errorf("the run that %s: %v", want, doc)
			}
		}
	})

	j.step("a record that cannot be read is named", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(j.home, "runs", failed+".json"), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, out, errOut := j.gate("status", failed)
		if said := out + errOut; !strings.Contains(said, failed+".json") || strings.Contains(said, ": running") {
			t.Errorf("a corrupt run record is not named, or is called running: %s", said)
		}
	})

	j.step("cancelling ends the run once, with its reason", func(t *testing.T) {
		id := held()
		j.say(0, "cancel", id)
		doc := runStatusOf(t, j.envBox, id)
		if why, _ := doc["reason"].(string); doc["state"] != "cancelled" || doc["exit_code"] != float64(2) || doc["finished_at"] == nil || !strings.Contains(why, "cancel") {
			t.Errorf("a cancelled run has no end or no reason: %v", doc)
		}
		if again := runStatusOf(t, j.envBox, id); again["finished_at"] != doc["finished_at"] || again["state"] != doc["state"] {
			t.Errorf("the result changed on a second read: %v then %v", doc, again)
		}
		wait(2, id)
		j.say(1, "cancel", id)
	})

	j.step("clearing up after a dead run leaves other processes alone", func(t *testing.T) {
		bystander := held() // a live process that leads a group of its own
		pid := int(runStatusOf(t, j.envBox, bystander)["pid"].(float64))
		dead := "ssot-dead-run"
		steps := strconv.Itoa(pid) + " Thu Jan  1 00:00:00 1970\n" // the number was recorded for a process of another boot
		for name, data := range map[string][]byte{dead + ".steps": []byte(steps), dead + ".json": must(json.Marshal(map[string]any{"run_id": dead, "route": "preflight",
			"state": "running", "status": "running", "pid": 999999, "started_at": "2000-01-01T00:00:00Z"}))} {
			if err := os.WriteFile(filepath.Join(j.home, "runs", name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if doc := runStatusOf(t, j.envBox, dead); doc["state"] != "unknown" { // nobody asked it to stop, so its end is unknown, not cancelled
			t.Errorf("the dead run was not cleaned up: %v", doc)
		}
		time.Sleep(500 * time.Millisecond)
		if !pidAlive(pid) || runStatusOf(t, j.envBox, bystander)["state"] != "running" {
			t.Error("cleanup ended a process it did not start")
		}
		letGo(t, hold)
		wait(0, bystander)
	})

	j.step("a live process that is no gate holds nothing", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("ws", map[string]any{"build": []string{stepCmd("pass")}})))
		folder := must(filepath.EvalSymlinks(j.repo))
		// records of a run whose lock nobody holds, naming a process that is alive and is no gate: this test
		rec := must(json.Marshal(map[string]any{"run_id": "ssot", "route": "build", "commit": strings.Repeat("a", 40), "folder": folder, "pid": os.Getpid(),
			"repo_key": stageKey(t, j.envBox), "workspaces": []string{"ws"}}))
		for _, dir := range []string{"running", "asked"} {
			if err := os.MkdirAll(filepath.Join(j.home, dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(j.home, dir, "ssot.json"), rec, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if runs := j.runningIn(j.repo); len(runs) != 0 {
			t.Errorf("an unrelated live process was taken for a running gate: %v", runs)
		}
		j.say(0, "build", "--workspace", "ws")
	})

	j.step("cancelling or killing a build ends every program its steps started", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("a shell line that starts two programs in the background is a Unix one")
		}
		for _, how := range []string{"cancel", "kill"} {
			j.clear()
			j.write("src.txt", how+"\n")
			pids := []string{filepath.Join(j.tmp, how+"-one.pid"), filepath.Join(j.tmp, how+"-two.pid")}
			two := stepCmd("child", pids[0], "60") + " & " + stepCmd("child", pids[1], "60") + " & wait"
			j.plan(planOf(nil, space("ws", map[string]any{"b": []string{two}})))
			id := detached(t, j.envBox, "build", "--workspace", "ws")
			gone := []int{0}
			for _, file := range pids {
				until(t, "the step starts "+file, func() bool { return strings.TrimSpace(readOr(file)) != "" })
				gone = append(gone, must(strconv.Atoi(strings.TrimSpace(readOr(file)))))
			}
			gone[0] = int(runStatusOf(t, j.envBox, id)["pid"].(float64)) // now, not when it was asked for: it had no pid yet, and killing the group of 0 ended the tests themselves
			if how == "cancel" {
				j.say(0, "cancel", id)
			} else if err := killGroup(gone[0]); err != nil {
				t.Fatal(err)
			}
			wait(2, id)
			for _, pid := range gone {
				until(t, "a process of the "+how+"ed build ends", func() bool { return !pidAlive(pid) })
			}
			ended := map[string]string{"cancel": "cancelled", "kill": "unknown"}[how] // only a stop that was asked for makes a run cancelled
			if doc := runStatusOf(t, j.envBox, id); doc["state"] != ended || doc["exit_code"] != float64(2) {
				t.Errorf("after %s: %v", how, doc)
			}
		}
	})

	j.step("a build in the foreground that does not answer is ended before its cancel says so", func(t *testing.T) {
		j.clear()
		_ = j.held(hold)
		letGo(t, hold+".pid")
		j.plan(planOf(nil, space("ws", map[string]any{"build": []string{stepCmd("hold", hold)}})))
		stuck := j.start(j.repo, "build", "--workspace", "ws")
		until(t, "its step runs", func() bool { return readOr(hold+".pid") != "" })
		id, _ := at(j.runningIn(j.repo), 0, "run_id").(string)
		if err := freeze(stuck.cmd.Process.Pid); err != nil {
			t.Fatal(err)
		}
		j.say(0, "cancel", id)
		select {
		case <-stuck.ended:
		case <-time.After(5 * time.Second):
			_ = stuck.cmd.Process.Kill()
			t.Error("the cancel said the build was ended, and it was not")
		}
		if left := j.runningIn(j.repo); len(left) != 0 {
			t.Errorf("a cancelled build still holds the folder: %v", left)
		}
		wait(2, id)
	})

	j.step("tests of two workspaces run side by side only where the repository says so", func(t *testing.T) {
		for _, key := range []string{"", "parallel_tests = true\n"} {
			j.clear()
			j.write("src.txt", "beside: "+key) // else the second round's tests are stored passes
			standardStub(j.write)              // a Cargo workspace needs its manifest; the steps are the test's own
			var spaces []map[string]any
			for _, id := range []string{"a", "b"} {
				test := j.note(id+"-start") + " && " + stepCmd("sleep", "3") + " && " + j.note(id+"-end")
				spaces = append(spaces, map[string]any{"id": id, "dir": ".", "kind": "cargo", "reads": []string{"src.txt"},
					"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}, "tests": []string{test}})
			}
			j.plan(planOf(nil, spaces...))
			j.write(".gate.toml", key+readText(t, filepath.Join(j.repo, ".gate.toml")))
			j.commit("two workspaces with tests")
			_ = os.WriteFile(j.ledger, nil, 0o644)
			said := j.say(0, "build", "--workspace", "a", "--workspace", "b")
			ran := strings.Split(j.noted(), ",")
			together := key != "" && runtime.NumCPU() >= 3 // below three cores the gate has one job
			if len(ran) != 4 || strings.HasSuffix(ran[1], "-start") != together {
				t.Errorf("with %q the tests ran as %v", key, ran)
			}
			if a, b := strings.Index(said, "workspace a: pass"), strings.Index(said, "workspace b: pass"); a < 0 || b < a {
				t.Errorf("the answers are not in the order named:\n%s", said)
			}
		}
	})

	j.step("a part's tests run while the tests of the parts after it are compiled, and one that builds alone waits for them", func(t *testing.T) {
		j.clear()
		standardStub(j.write)
		compile := func(id string, slow ...string) string { // the gate reads the words "cargo test" in a step that compiles tests
			steps := append(append([]string{j.note(id + "-start")}, slow...), j.note(id+"-end"), stepCmd("pass", "cargo test --release"))
			return strings.Join(steps, " && ")
		}
		part := func(id, kind string, build []string, test string) map[string]any {
			return map[string]any{"id": id, "dir": ".", "kind": kind, "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "build": build, "tests": []string{test}}
		}
		j.write("src.txt", "early")
		j.plan(planOf(nil,
			part("a", "cargo", []string{compile("a-compile")}, j.note("a-test")),
			part("b", "cargo", []string{compile("b-compile", stepCmd("sleep", "4"))}, j.note("b-test-start")+" && "+stepCmd("sleep", "2")+" && "+j.note("b-test-end")),
			part("c", "node", []string{j.note("c-build")}, j.note("c-test"))))
		j.write(".gate.toml", "parallel_tests = true\n"+readText(t, filepath.Join(j.repo, ".gate.toml")))
		j.commit("tests beside compiles")
		_ = os.WriteFile(j.ledger, nil, 0o644)
		j.say(0, "build", "--workspace", "a", "--workspace", "b", "--workspace", "c")
		ran := strings.Split(j.noted(), ",")
		in := func(a, b string) bool { x, y := slices.Index(ran, a), slices.Index(ran, b); return x >= 0 && x < y }
		if runtime.NumCPU() >= 3 && !in("a-test", "b-compile-end") { // below three cores the gate has one job
			t.Errorf("the tests of a waited for the compile of b's: %v", ran)
		}
		if !in("a-compile-end", "a-test") || !in("b-compile-end", "b-test-start") || !in("b-test-end", "c-build") {
			t.Errorf("a part was tested before it was compiled, or a build that runs alone did not: %v", ran)
		}
		// The tests of b took 2 s, so they are compiled first from then on. A build whose tests are all stored has no time to say.
		log, all := filepath.Join(j.home, "logs", "builds.jsonl"), slices.Sorted(slices.Values(ran))
		again := func(src, first, then string) {
			t.Helper()
			j.write("src.txt", src)
			_ = os.WriteFile(j.ledger, nil, 0o644)
			said := j.say(0, "build", "--workspace", "a", "--workspace", "b", "--workspace", "c")
			if ran = strings.Split(j.noted(), ","); !in(first+"-compile-start", then+"-compile-start") || !slices.Equal(slices.Sorted(slices.Values(ran)), all) {
				t.Errorf("%s: want %s compiled before %s and the same steps as at first: %v", src, first, then, ran)
			}
			if x, y, z := strings.Index(said, "workspace a: pass"), strings.Index(said, "workspace b: pass"), strings.Index(said, "workspace c: pass"); x < 0 || x > y || y > z {
				t.Errorf("%s: the parts are not answered for in their order:\n%s", src, said)
			}
		}
		again("with a time on record", "b", "a")
		j.say(0, "build", "--workspace", "a", "--workspace", "b", "--workspace", "c")
		again("after a build that ran no test", "b", "a")
		if err := os.WriteFile(log, []byte("no record\n{\"repo\":"+strconv.Quote(j.repo)+`,"status":"pass","test_seconds":7}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		again("with a record that cannot be read", "a", "b")
	})

	j.step("no command waits for somebody to type", func(t *testing.T) {
		j.clear()
		reader := either(runtime.GOOS == "windows", "sort", "cat") // ends only at the end of its input
		j.plan(planOf(nil, space("app", map[string]any{"build": []string{reader}})))
		in, open, err := os.Pipe() // a terminal nobody types into
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = in.Close(); _ = open.Close() }()
		var runs []*run
		for _, args := range [][]string{{"build", "--workspace", "app"}, {"version"}, {"help"}, {"doctor"}, {"stored"}, {"status", "--folder", "."}, {"wait", "no-such-run"},
			{"cancel", "no-such-run"}, {"standard"}, {"fetch"}, {"lock", "--offline"}, {"standin", "status"}, {"standin", "unblock"}, {"remote"}, {"ci", "--workspace", "app"}} {
			runs = append(runs, j.startReading(in, j.repo, args...))
		}
		for i, r := range runs {
			select {
			case <-r.ended:
				if i == 0 && r.ends() != 0 {
					t.Errorf("a build step was given the caller's input: %s%s", r.out(), r.err())
				}
			case <-time.After(3 * time.Minute):
				_ = r.cmd.Process.Kill()
				t.Errorf("gate %v waited for an answer:\n%s%s", r.cmd.Args, r.out(), r.err())
			}
		}
	})
}
