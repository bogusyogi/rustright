package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// run is a gate command that goes on while the journey does.
type run struct {
	t              *testing.T
	cmd            *exec.Cmd
	guard          sync.Mutex
	stdout, stderr bytes.Buffer
	ended          chan struct{}
}

type into struct {
	r   *run
	buf *bytes.Buffer
}

func (w into) Write(p []byte) (int, error) {
	w.r.guard.Lock()
	defer w.r.guard.Unlock()
	return w.buf.Write(p)
}

func (r *run) out() string { r.guard.Lock(); defer r.guard.Unlock(); return r.stdout.String() }
func (r *run) err() string { r.guard.Lock(); defer r.guard.Unlock(); return r.stderr.String() }

func (b *envBox) start(dir string, args ...string) *run {
	return b.startWith(b.envList(), nil, dir, args...)
}

func (b *envBox) startReading(in *os.File, dir string, args ...string) *run {
	return b.startWith(b.envList(), in, dir, args...)
}

func (b *envBox) startWith(env []string, in *os.File, dir string, args ...string) *run {
	b.t.Helper()
	r := &run{t: b.t, cmd: fixtureCommand(b.bin, args...), ended: make(chan struct{})}
	r.cmd.Dir, r.cmd.Env, r.cmd.Stdout, r.cmd.Stderr = dir, env, into{r, &r.stdout}, into{r, &r.stderr}
	if in != nil {
		r.cmd.Stdin = in
	}
	if err := r.cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	go func() { _ = r.cmd.Wait(); close(r.ended) }()
	b.t.Cleanup(func() { // a test that failed leaves no run behind, and waits for none
		select {
		case <-r.ended:
			return
		default:
			_ = r.cmd.Process.Kill()
		}
		select {
		case <-r.ended:
		case <-time.After(10 * time.Second):
			b.t.Logf("gate %v had not ended 10 s after it was killed", args)
		}
	})
	return r
}

func (r *run) ends() int {
	r.t.Helper()
	select {
	case <-r.ended:
	case <-time.After(hangGuard):
		r.t.Fatalf("gate %v never ended", r.cmd.Args)
	}
	return r.cmd.ProcessState.ExitCode()
}

// passes waits for the end of a run that must be a pass.
func (r *run) passes(what string) {
	r.t.Helper()
	if code := r.ends(); code != 0 {
		r.t.Errorf("%s: exit %d\n%s%s", what, code, r.out(), r.err())
	}
}

func (r *run) says(wants ...string) {
	r.t.Helper()
	for _, want := range wants {
		r.reaches("the run says "+want, func() bool { return strings.Contains(r.err(), want) })
	}
}

// reaches waits for what a run does before it ends. A run that has ended does it no more: the test then fails at once, with what the run said.
func (r *run) reaches(what string, ok func() bool) {
	r.t.Helper()
	until(r.t, what, func() bool {
		select {
		case <-r.ended:
			if !ok() {
				r.t.Fatalf("the run ended, and this never happened: %s\n%s%s", what, r.out(), r.err())
			}
			return true
		default:
			return ok()
		}
	})
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(hangGuard); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

func (b *envBox) awaits(name string) {
	b.t.Helper()
	until(b.t, name+" runs", func() bool { return slices.Contains(strings.Split(b.noted(), ","), name) })
}

func (b *envBox) runningIn(path string) []any {
	b.t.Helper()
	runs, _ := b.ask(0, "status", "--folder", path)["running"].([]any)
	return runs
}

// One project while a build of it runs: what its folder allows, what it refuses, and how the build is stopped.
func TestJourneyWhileABuildRuns(t *testing.T) {
	j := newJourney(t)
	hold := filepath.Join(j.tmp, "hold")
	j.write("src/a.txt", "committed\n")
	j.write(".gitignore", "local.env\n")
	j.write("local.env", "kept out of git\n") // a build sees its folder's ignored files; a copy of the commit had none
	standardStub(j.write)
	j.plan(planOf([]map[string]any{check("reads", stepCmd("pass"), "reads", []string{"src"})}, map[string]any{"id": "ws", "dir": ".", "kind": "node", "reads": []string{"src"},
		"build": []string{stepCmd("needs", "local.env") + " && " + j.note("built") + " && " + stepCmd("hold", hold)}, "tests": []string{stepCmd("needs", "local.env")}}))
	sha := j.commit("committed")
	older := j.git("rev-parse", "HEAD^{tree}")
	j.write("src/a.txt", "the files being built\n")
	beside := filepath.Join(j.tmp, "beside")
	j.git("worktree", "add", "-q", "--detach", beside)
	ask := []string{"build", "--workspace", "ws"}
	path := filepath.Join(j.repo, "src", "a.txt")

	j.step("its folder is held, a worktree is not, and the same build is refused by name", func(t *testing.T) {
		_ = j.held(hold)
		first := j.start(j.repo, ask...)
		j.awaits("built")
		runs := j.runningIn(filepath.Join(j.repo, "src", "not", "there", "yet.txt"))
		if len(runs) != 1 || at(runs, 0, "route") != "build" || at(runs, 0, "commit") == sha {
			t.Fatalf("what holds the folder of a running build of edited files: %v", runs)
		}
		id := fmt.Sprint(at(runs, 0, "run_id"))
		if other := j.runningIn(beside); len(other) != 0 {
			t.Errorf("a build holds another worktree of its repository: %v", other)
		}
		if code, _, said := j.gateIn(beside, ask...); code != 2 || !strings.Contains(said, "worktree: builds run only in the main checkout") {
			t.Errorf("a build in a worktree: %d %s", code, said)
		}
		if code, out, said := j.gateIn(beside, "preflight", "--workspace", "ws"); code != 0 {
			t.Errorf("a preflight in a worktree while a build runs: %d %s%s", code, out, said)
		}
		for _, args := range [][]string{ask, append([]string{"build", "--commit", older}, ask[1:]...)} {
			if named := cancelNamed.FindStringSubmatch(j.say(2, args...)); named == nil || named[1] != id {
				t.Errorf("gate %v beside the running build names %v, not %s", args, named, id)
			}
		}
		if runs := j.runningIn(j.repo); len(runs) != 1 || at(runs, 0, "run_id") != id {
			t.Errorf("a refusal took the hold away: %v", runs)
		}
		letGo(t, hold)
		first.passes("the build that was asked first")
		if j.say(0, "wait", id); runStatusOf(t, j.envBox, id)["state"] != "pass" {
			t.Errorf("a build that ended is asked about by its id: %v", runStatusOf(t, j.envBox, id))
		}
		if left := j.runningIn(j.repo); len(left) != 0 || j.noted() != "built" {
			t.Errorf("an ended build still holds the folder, or another ran: %v %s", left, j.noted())
		}
	})

	j.step("an edit does not stop a build: it ends and names the files and stores no pass", func(t *testing.T) {
		_ = j.held(hold)
		j.write("src/a.txt", "more files to build\n")
		tree := j.ask(0, "preflight", "--workspace", "ws")["tree"].(string)
		building := j.start(j.repo, ask...)
		j.awaits("built")
		j.write("src/a.txt", "somebody's work\n")
		j.write("other.txt", "moved\n")
		j.git("add", "-A")
		j.git("commit", "-q", "-m", "the branch moves while the build works")
		letGo(t, hold)
		code, said := building.ends(), building.out()+building.err()
		if code != 5 || !strings.Contains(said, "built, but files changed while it worked: other.txt, src/a.txt") || !strings.Contains(said, "No pass is stored") {
			t.Errorf("a build whose folder was edited under it: %d\n%s", code, said)
		}
		if got := readText(t, path); got != "somebody's work\n" {
			t.Errorf("the edit was not left alone: %q", got)
		}
		for _, args := range [][]string{{"stored", "--to", "build"}, {"stored", "--commit", tree, "--to", "build"}} {
			if code, out, _ := j.gate(args...); code == 0 {
				t.Errorf("gate %v: a build of mixed files is stored as a pass: %s", args, out)
			}
		}
		if _, err := os.Stat(filepath.Join(j.env["HOME"], ".claude")); err == nil {
			t.Error("Gate made settings for an agent")
		}
		j.say(0, ask...) // asked again, it is a build of the files that are there
		j.say(0, "stored", "--to", "build")
	})

	j.step("a step that fails after an edit names the files that changed", func(t *testing.T) {
		_ = j.held(hold)
		j.write("src/a.txt", "a third set of files\n")
		building := j.start(j.repo, ask...)
		j.awaits("built")
		id := fmt.Sprint(at(j.runningIn(j.repo), 0, "run_id"))
		j.write("src/a.txt", "half an edit\n")
		_ = os.Remove(filepath.Join(j.repo, "local.env")) // the test after this build step needs it
		letGo(t, hold)
		if code := building.ends(); code != 1 || !strings.Contains(building.out(), "files changed while this ran, which may be why: src/a.txt") {
			t.Errorf("a failure after an edit: %d\n%s%s", code, building.out(), building.err())
		}
		j.write("local.env", "kept out of git\n") // before the next question: the steps after this one need it
		j.say(1, "wait", id)                      // whoever waits for a build that failed is told so, also after it ended
	})

	j.step("a build is cancelled from another terminal and says so once", func(t *testing.T) {
		stored := func() string {
			_, doc := gateJSON(t, j.envBox, "stored", "--to", "build")
			return fmt.Sprint(doc["build_status"], " ", doc["tests_status"])
		}
		before := stored()
		_ = j.held(hold)
		building := j.start(j.repo, ask...)
		j.awaits("built")
		id := fmt.Sprint(at(j.runningIn(j.repo), 0, "run_id"))
		j.say(0, "cancel", id)
		if building.ends() == 0 || len(j.runningIn(j.repo)) != 0 {
			t.Error("a cancelled build passed, or still holds the folder")
		}
		if j.say(2, "wait", id); runStatusOf(t, j.envBox, id)["state"] != "cancelled" {
			t.Errorf("the end of a cancelled build: %v", runStatusOf(t, j.envBox, id))
		}
		if after := stored(); after != before {
			t.Errorf("a cancelled build replaced what is stored of these files: %s, before it %s", after, before)
		}
		rows := strings.Split(strings.TrimSpace(readText(t, filepath.Join(j.home, "logs", "builds.jsonl"))), "\n")
		contains(t, "the record of a cancelled build", rows[len(rows)-1], `"status":"cancelled"`, `"machine_fault":""`)
	})

	j.step("a build that was killed does not block the next", func(t *testing.T) {
		_ = j.held(hold)
		id := detached(t, j.envBox, ask...)
		j.awaits("built")
		pid := int(runStatusOf(t, j.envBox, id)["pid"].(float64))
		runner, err := os.FindProcess(pid)
		if err == nil {
			err = runner.Kill()
		}
		if err != nil {
			t.Fatal(err)
		}
		until(t, "the killed build is gone", func() bool { return !pidAlive(pid) })
		letGo(t, hold)
		j.say(0, ask...)
	})

	// Old gate's build-ownership tests: each step leads a session of its own, so a compiler outlived its killed build and wrote the same build folder as the next one.
	j.step("what a killed build had started is ended before the next build compiles", func(t *testing.T) {
		_ = j.held(hold)
		letGo(t, hold+".pid")
		waits := func() (pid int) {
			until(t, "the build step waits", func() bool {
				raw, _ := os.ReadFile(hold + ".pid")
				pid, _ = strconv.Atoi(string(raw))
				return pid > 0
			})
			return pid
		}
		j.write("src/a.txt", "a build that is killed\n")
		killed := j.start(j.repo, ask...)
		left := waits()
		if err := killed.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		killed.ends()
		letGo(t, hold+".pid")
		next := j.start(j.repo, ask...)
		if now := waits(); now == left || pidAlive(left) {
			t.Errorf("the step of the killed build (pid %d) still runs beside that of the next (pid %d)", left, now)
		}
		letGo(t, hold)
		next.passes("the build after a killed one")

		// And when the next build was in line already, of another workspace, as the one in front was killed.
		_ = j.held(hold)
		letGo(t, hold+".pid")
		both := func(id string) map[string]any {
			return map[string]any{"id": id, "dir": ".", "kind": "node", "reads": []string{"src"}, "build": []string{stepCmd("hold", hold)}}
		}
		j.plan(planOf(nil, both("ws"), both("ws2")))
		killed = j.start(j.repo, ask...)
		left = waits()
		next = j.start(j.repo, "build", "--workspace", "ws2")
		until(t, "the second build is in line", func() bool {
			line, _ := j.ask(0, "status", "--folder", j.repo)["waiting"].([]any)
			return len(line) == 1
		})
		letGo(t, hold+".pid")
		if err := killed.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		killed.ends()
		if now := waits(); now == left || pidAlive(left) {
			t.Errorf("the step of the killed build (pid %d) still runs beside that of the build in line (pid %d)", left, now)
		}
		// A live build whose lock file is gone is not taken for a dead one: its process is there.
		locks, _ := filepath.Glob(filepath.Join(j.home, "running", "*.lock"))
		if len(locks) != 1 {
			t.Errorf("the locks of one running build: %v", locks)
		}
		for _, lock := range locks {
			_ = os.Remove(lock)
		}
		_ = j.runningIn(j.repo)
		_ = j.runningIn(j.repo)
		letGo(t, hold)
		next.passes("a live build that was looked at while its lock file was gone")
	})

	j.step("an empty --commit is the files on disk, detached or not", func(t *testing.T) {
		j.say(0, "build", "--workspace", "ws", "--commit", "")
		j.say(0, "wait", detached(t, j.envBox, "build", "--workspace", "ws2", "--commit", ""))
	})

	// It was refused after its wait, where the same build in the foreground goes on (OD-20).
	j.step("a detached build whose files change while it waits builds them as they are then", func(t *testing.T) {
		_ = j.held(hold)
		letGo(t, hold+".pid")
		j.write("src/a.txt", "the build in front\n")
		first := j.start(j.repo, ask...)
		until(t, "the build in front is at work", func() bool { return readOr(hold+".pid") != "" })
		id := detached(t, j.envBox, "build", "--workspace", "ws2")
		until(t, "the detached build is in line", func() bool {
			line, _ := j.ask(0, "status", "--folder", j.repo)["waiting"].([]any)
			return len(line) == 1
		})
		j.write("src/a.txt", "edited while it waited\n")
		letGo(t, hold)
		first.ends()
		j.say(0, "wait", id, "--timeout", "2400")
		j.say(0, "stored", "--workspace", "ws2", "--to", "build")
	})
}

// Several projects build at once: one compiles at a time in the order they came, whole builds at a time, and everything else goes on.
func TestJourneyManyProjectsInOneLine(t *testing.T) {
	// This journey asserts both an uncontended and a contended compile lane.
	// Keep other parallel journeys paused until this serial journey finishes.
	atOnce.Store(t.Name(), true)
	j := newJourney(t)
	noHold := filepath.Join(j.tmp, "no-hold") // never there: `hold` takes that as released
	holdBuild, holdTests, holdChecks := filepath.Join(j.tmp, "hold-build"), filepath.Join(j.tmp, "hold-tests"), filepath.Join(j.tmp, "hold-checks")
	const limit = 15 // seconds for a step: two small programs took 5.7 s on a busy Dell
	cfg := func(label, hold, tests string) map[string]any {
		note := func(name string) string { return stepCmd("step", j.ledger, label+name, "src.txt", "0") }
		one := func(id string, more map[string]any) map[string]any {
			more["kind"], more["b"] = "cargo", []string{stepCmd("pass", "cargo")} // only what may compile Rust takes the line
			return space(id, more)
		}
		return planOf([]map[string]any{check("ok", note("-check")+" && "+stepCmd("hold", holdChecks), "reads", []string{"src.txt"})},
			one("ws", map[string]any{"timeout_s": limit, "build": []string{note("-build") + " && " + stepCmd("hold", hold)}, "tests": []string{note("-test") + " && " + stepCmd("hold", tests)}}),
			one("more", map[string]any{"build": []string{note("-more")}, "tests": []string{stepCmd("pass")}}))
	}
	lay := func(b *envBox, label, hold, tests string) *envBox {
		b.write("src.txt", label+"\n")
		standardStub(b.write)
		b.plan(cfg(label, hold, tests))
		return b
	}
	noLimit := func(plan map[string]any) map[string]any { // for a build that is held: a slow machine takes longer than the limit to come to its end
		delete(plan["workspaces"].([]map[string]any)[0], "timeout_s")
		return plan
	}
	first := noLimit(cfg("A", holdBuild, holdTests))
	j.write("src.txt", "A\n")
	standardStub(j.write)
	j.plan(first)
	j.commit("the first project")
	others := map[string]*envBox{}
	for _, label := range []string{"B", "C", "D", "E"} {
		others[label] = lay(j.project("repo-"+label), label, noHold, noHold)
	}
	both := []string{"build", "--workspace", "ws", "--workspace", "more"}
	queue := j.sharedDir("compile-lane.lock.queue")
	ours := map[string]bool{} // an app may be waiting in the same line
	started := map[string]*run{}
	begin := func(label string, b *envBox) *run {
		r := b.startWith(b.asProfile(label), nil, b.repo, both...) // each from a Claude profile of its own: still one line
		ours[strconv.Itoa(r.cmd.Process.Pid)] = true
		started[label] = r
		return r
	}
	waiting := func(t *testing.T, want int) {
		t.Helper()
		until(t, fmt.Sprintf("%d builds wait in line", want), func() bool {
			tickets, _ := os.ReadDir(queue)
			return len(slices.DeleteFunc(tickets, func(d os.DirEntry) bool { return !ours[d.Name()[strings.LastIndex(d.Name(), "-")+1:]] })) == want
		})
	}
	ran := func(label string) bool { return slices.Contains(strings.Split(j.noted(), ","), label) }

	j.step("a whole line of builds, checks beside them, and tests outside the line", func(t *testing.T) {
		_, _ = j.held(holdBuild), j.held(holdTests)
		if err := os.MkdirAll(queue, 0o755); err != nil || os.WriteFile(filepath.Join(queue, "00000000000000000001-1"), nil, 0o644) != nil {
			t.Fatal("leaving the ticket of a waiter that died")
		}
		a := begin("A", j.envBox)
		a.reaches("A-build runs", func() bool { return ran("A-build") })

		// A preflight compiles nothing, so any number run at once, beside a build of their own repository too.
		const preflights = 6
		_ = j.held(holdChecks)
		var checks []*run
		for i := 0; i < preflights; i++ {
			dir := filepath.Join(j.tmp, fmt.Sprintf("worktree-%d", i)) // an agent's own folder: the first one is held by its build
			j.git("worktree", "add", "-q", "--detach", dir)
			_ = os.WriteFile(filepath.Join(dir, "src.txt"), []byte(fmt.Sprintf("checked while the first project builds %d\n", i)), 0o644)
			checks = append(checks, j.start(dir, "preflight", ".", "--workspace", "ws", "--json"))
		}
		until(t, "all preflights run beside the build and each other", func() bool { return strings.Count(j.noted(), "A-check") == preflights+1 })
		letGo(t, holdChecks)
		for _, c := range checks {
			c.passes("a preflight beside a build")
		}

		b, c, d, e := others["B"], others["C"], others["D"], others["E"]
		second, since := begin("B", b), time.Now()
		waiting(t, 1)
		if held := j.runningIn(b.repo); len(held) != 0 {
			t.Errorf("a build that waits in line holds its folder: %v", held)
		}
		if doc := j.ask(0, "status", "--folder", b.repo); at(doc, "waiting", 0, "route") != "build" { // CodeRight waited 73 minutes and was told nothing
			t.Errorf("a build that waits in line is not named: %v", doc)
		}
		contains(t, "the status of a folder whose build waits", j.say(0, "status", "--folder", b.repo), "waits in line")
		contains(t, "the status of a folder with nothing asked for", j.say(0, "status", "--folder", c.repo), "nothing runs or waits")
		third := begin("C", c)
		waiting(t, 2)
		// The same build again is refused at once, beside one that runs and beside one that waits, and names it.
		for _, same := range []*envBox{j.envBox, b} {
			said := same.say(2, both...)
			named := cancelNamed.FindStringSubmatch(said)
			if !strings.Contains(said, "same-build") || named == nil || !strings.Contains(asked(t, j.home, same.repo), named[1]) {
				t.Errorf("a second build of %s: %s", same.repo, said)
			}
		}
		// A build that waits can be cancelled, and then asked for again.
		cancelled := begin("D", d)
		waiting(t, 3)
		j.say(0, "cancel", asked(t, j.home, d.repo))
		if cancelled.ends() == 0 {
			t.Error("a cancelled build ended as a pass")
		}
		fourth := begin("D", d)
		waiting(t, 3)
		// A build whose files change while it waits keeps its place, and checks and builds them as they are then.
		superseded := begin("E", e)
		waiting(t, 4)
		e.write("src.txt", "newer files\n")
		time.Sleep(time.Until(since.Add((limit + 1) * time.Second))) // longer than all the work B may do: waiting is not work
		if ran("B-build") {
			t.Fatal("the second project compiled while the first held the line")
		}
		if state := j.ask(0, "status", asked(t, j.home, b.repo))["state"]; state != "running" {
			t.Errorf("a build was ended for waiting in line: %v", state)
		}
		letGo(t, holdBuild) // A's compile ends, and the line moves on before its tests
		a.reaches("A-test runs", func() bool { return ran("A-test") })
		fourth.reaches("D-build runs", func() bool { return ran("D-build") })
		if !exists(holdTests) {
			t.Error("A's tests ended before B compiled")
		}
		superseded.passes("the build whose files changed in line")
		contains(t, "it", superseded.err(), "files changed before anything was compiled")
		if strings.Count(j.noted(), "E-check") != 2 || strings.Count(j.noted(), "E-build") != 1 {
			t.Errorf("the newer files were not checked again and built once: %s", j.noted())
		}
		others["E"].say(0, "stored", "--to", "build")
		var turns []string
		for _, label := range strings.Split(j.noted(), ",") {
			if strings.HasSuffix(label, "-build") || strings.HasSuffix(label, "-more") {
				turns = append(turns, label)
			}
		}
		// All parts of a build compile in its one turn, and no other build comes between them, also while its tests run.
		if !slices.Equal(turns, []string{"A-more", "A-build", "B-more", "B-build", "C-more", "C-build", "D-more", "D-build", "E-more", "E-build"}) {
			t.Errorf("the builds did not take the line whole and in the order they came: %v", turns)
		}
		letGo(t, holdTests)
		for name, r := range map[string]*run{"first": a, "second": second, "third": third, "fourth": fourth} {
			r.passes("the " + name + " build")
		}
		for _, r := range []*run{second, third} {
			contains(t, "a build in line", r.err(), "waiting for the machine's compile lane, ", " in front", "waited ")
		}
	})

	j.step("the wait is kept apart from the work, and Adrian's limits are flagged", func(t *testing.T) {
		log, waits := filepath.Join(j.home, "logs", "builds.jsonl"), 0
		for _, line := range strings.Split(strings.TrimSpace(readText(t, log)), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil || row["worked_seconds"] == nil || row["crates_built"] == nil || row["crates_reused"] == nil {
				t.Errorf("a build's record: %v %q", err, line)
			}
			if waited, _ := row["in_line_seconds"].(float64); waited >= 1 {
				waits++
			}
		}
		if waits < 3 {
			t.Errorf("%d builds have their wait on record, want B, C and D", waits)
		}
		if _, out, _ := j.gate("doctor"); strings.Contains(out, "FLAG") {
			t.Errorf("a short build was flagged: %s", out)
		}
		now := time.Now().Unix()
		_ = os.WriteFile(log, []byte(fmt.Sprintf(`{"at":%d,"repo":"/x/slow","commit":"aaaaaaaaaaaa","worked_seconds":660,"in_line_seconds":1700}
{"at":%d,"repo":"/x/late","commit":"bbbbbbbbbbbb","worked_seconds":500,"in_line_seconds":3000}
{"at":%d,"repo":"/x/denied","commit":"cccccccccccc","worked_seconds":5,"in_line_seconds":0,"machine_fault":"ws"}
`, now, now, now)), 0o644)
		_, flagged, _ := j.gate("doctor")
		contains(t, "gate doctor", flagged, "slow at aaaaaaaa", "worked over 10 minutes (11)", "late at bbbbbbbb", "waited in line over 30 minutes (50)", "denied at cccccccc", "a fault of the machine")
		if n := strings.Count(flagged, "FLAG"); n != 3 {
			t.Errorf("%d flags, want 3: %s", n, flagged)
		}
		// Adrian, 16 October 2026: a build's time is estimated from the measured runs before it, and each run refines it.
		e := others["E"]
		last := func() map[string]any {
			var row map[string]any
			lines := strings.Split(strings.TrimSpace(readText(t, log)), "\n")
			_ = json.Unmarshal([]byte(lines[len(lines)-1]), &row)
			return row
		}
		e.write("src.txt", "never built with a record\n")
		if said := e.say(0, both...); strings.Contains(said, "was expected") {
			t.Errorf("a build with no earlier run was given an estimate:\n%s", said)
		}
		first := last()
		for _, worked := range []int{40, 500, 60} {
			row, _ := json.Marshal(map[string]any{"at": now, "repo": first["repo"], "workspaces": first["workspaces"], "status": "pass", "worked_seconds": worked})
			_ = os.WriteFile(log, []byte(readText(t, log)+string(row)+"\n"), 0o644)
		}
		e.write("src.txt", "built with four runs on record\n")
		if said := e.say(0, both...); first["workspaces"] != "more ws" || !strings.Contains(said, "(about 60 s of work was expected)") || last()["forecast_seconds"] != 60.0 {
			t.Errorf("the estimate is the middle of the runs on record (%v, %v):\n%s", first["workspaces"], last()["forecast_seconds"], said)
		}
	})

	j.step("a build that is cancelled or killed gives its place to the next", func(t *testing.T) {
		b, c, d := others["B"], others["C"], others["D"]
		holdB, holdC := j.held(filepath.Join(j.tmp, "hold-b")), j.held(filepath.Join(j.tmp, "hold-c")) // never removed here: only the end of its build frees the line
		b.write("src.txt", "again\n")
		b.plan(noLimit(cfg("B2", holdB, noHold)))
		c.write("src.txt", "again\n")
		c.plan(noLimit(cfg("C2", holdC, noHold)))
		d.write("src.txt", "again\n")
		d.plan(cfg("D2", noHold, noHold))
		cancelled := begin("B", b)
		cancelled.reaches("B2-build runs", func() bool { return ran("B2-build") })
		killed := begin("C", c)
		waiting(t, 1)
		last := begin("D", d)
		waiting(t, 2)
		j.say(0, "cancel", asked(t, j.home, b.repo))
		if cancelled.ends() == 0 {
			t.Error("a cancelled build ended as a pass")
		}
		killed.reaches("C2-build runs", func() bool { return ran("C2-build") })
		// Cargo was ended before it recorded what it compiled: such a unit passed for built in the next build, with test programs of older code.
		half := filepath.Join(j.buildDir(), "release", "build", j.ownCrate("half"))
		t.Cleanup(func() { _ = os.RemoveAll(half) })
		if err := os.MkdirAll(filepath.Join(half, "0", "fingerprint"), 0o755); err != nil || os.WriteFile(filepath.Join(half, "0", "fingerprint", "lib-half"), nil, 0o644) != nil {
			t.Fatal("leaving a unit half made", err)
		}
		if err := killed.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		killed.ends()
		last.passes("the build already in line, after the one in front was killed")
		if exists(filepath.Join(half, "0")) {
			t.Error("the build after a killed one compiled beside the units that one had left half made")
		}
		if left := j.runningIn(c.repo); len(left) != 0 {
			t.Errorf("a killed run still holds its folder: %v", left)
		}
		letGo(t, holdC)
		c.say(0, both...)
	})

	// A build that could no longer pass went on compiling while others waited, 123 minutes in one night (Adrian, 23 December 2026); and
	// ViewRight needed three rounds for four errors, since each build stopped at its first (23 December 2026).
	j.step("after a part fails the build gives the line back to one who waits, and goes on while nobody does", func(t *testing.T) {
		b, c := others["B"], others["C"]
		broken := func(label, hold string) {
			plan := noLimit(cfg(label, noHold, noHold)) // parts are built by name: "more" fails first, "ws" comes after it
			note := func(name string) string { return stepCmd("step", j.ledger, label+name, "src.txt", "0") }
			spaces := plan["workspaces"].([]map[string]any)
			spaces[1]["build"] = []string{note("-build") + " && " + stepCmd("hold", hold) + " && " + stepCmd("fail", "1")}
			spaces[0]["build"] = []string{note("-later")}
			b.write("src.txt", label+"\n")
			b.plan(plan)
		}
		for _, hosted := range []bool{false, true} {
			j.env["GITHUB_ACTIONS"] = strconv.FormatBool(hosted)
			label := either(hosted, "CI3", "B3")
			holdB := j.held(filepath.Join(j.tmp, "hold-"+label))
			broken(label, holdB)
			c.write("src.txt", "behind a build that fails: "+label+"\n")
			c.plan(cfg(label+"-behind", noHold, noHold))
			cut := begin("B", b)
			cut.reaches(label+"-build runs", func() bool { return ran(label+"-build") })
			next := begin("C", c)
			waiting(t, 1)
			letGo(t, holdB)
			if cut.ends() != 1 {
				t.Errorf("hosted=%v: a build with a failed part did not fail as code", hosted)
			}
			next.passes("the build that waited behind the failed one")
			said := cut.out()
			stopped := strings.Contains(said, "stopped after more failed: another build waited")
			if hosted {
				if !ran(label+"-later") || stopped || !strings.Contains(said, "workspace ws: pass") {
					t.Errorf("hosted build did not continue with the independent part after a fault (%s):\n%s", j.noted(), said)
				}
			} else if ran(label+"-later") || !stopped {
				t.Errorf("local build did not give the lane back and name the cut list (%s):\n%s", j.noted(), said)
			}
			if code, doc := gateJSON(t, b, "stored", "--to", "build"); code == 0 || doc["status"] != "not-stored" {
				t.Errorf("hosted=%v: gate stored after the failure: exit %d, %v", hosted, code, doc)
			}
		}
		j.env["GITHUB_ACTIONS"] = "false"
		broken("B4", noHold)
		said := b.say(1, both...)
		if strings.Contains(said, "stopped after more failed") { // an app of this machine stood in the same line just then
			return
		}
		if !ran("B4-later") || !strings.Contains(said, "went on after more failed") || !strings.Contains(said, "workspace ws: pass") {
			t.Errorf("with nobody waiting, the other part was not built (%s):\n%s", j.noted(), said)
		}
	})

	j.step("the tests of a build are compiled after its crates, and an app's build waits for one such compile at most", func(t *testing.T) {
		delete(j.env, "GATE_ARRIVED")
		j.clear()
		clear(ours)
		holdFirst := j.held(filepath.Join(j.tmp, "hold-first-tests"))
		parts := func(label, hold string) map[string]any {
			var all []map[string]any
			for _, id := range []string{"one", "two"} {
				step := func(what string) string { return stepCmd("step", j.ledger, label+"-"+id+what, "src.txt", "0") }
				all = append(all, space(id, map[string]any{"kind": "cargo", "tests": []string{stepCmd("pass")}, "build": []string{step("-crate") + " && " + stepCmd("pass", "cargo")},
					"b": []string{step("-tests") + " && " + stepCmd("hold", hold) + " && " + stepCmd("pass", "cargo test --release")}}))
			}
			return planOf(nil, all...)
		}
		begin := func(label, hold string) *run {
			b := lay(j.project("last-"+label), label, noHold, noHold)
			b.plan(parts(label, hold))
			r := b.start(b.repo, "build", "--workspace", "one", "--workspace", "two")
			ours[strconv.Itoa(r.cmd.Process.Pid)] = true
			return r
		}
		busy := begin("busy", holdFirst)
		busy.reaches("its tests are compiled", func() bool { return strings.Contains(j.noted(), "busy-one-tests") })
		app := begin("app", noHold)
		waiting(t, 1)
		letGo(t, holdFirst)
		busy.passes("the build whose tests were being compiled")
		app.passes("the app's build")
		order := strings.Split(j.noted(), ",")
		at := func(label string) int { return slices.Index(order, label) }
		if at("busy-two-crate") < 0 || at("busy-two-crate") > at("busy-one-tests") {
			t.Errorf("tests were compiled before every crate was: %v", order)
		}
		if at("app-two-crate") < 0 || at("app-two-crate") > at("busy-two-tests") {
			t.Errorf("an app's build stood behind more than one compile of another build's tests: %v", order)
		}
	})

	// Floof, 25 December 2026: the longest tests go first, so a compile of tests that fails can now be the first of them, with a build in line.
	j.step("a compile of tests that was moved first and fails gives the line back and stores no pass", func(t *testing.T) {
		delete(j.env, "GATE_ARRIVED")
		for _, hosted := range []bool{false, true} {
			j.clear()
			if err := os.WriteFile(j.ledger, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			j.env["GITHUB_ACTIONS"] = strconv.FormatBool(hosted)
			mode := either(hosted, "hosted", "local")
			clear(ours)
			hold := j.held(filepath.Join(j.tmp, "hold-moved-tests-"+mode))
			b, c := lay(j.project("moved-"+mode), "moved", noHold, noHold), lay(j.project("moved-behind-"+mode), "behind", noHold, noHold)
			both := []string{"build", "--workspace", "one", "--workspace", "two"}
			plan := func(label string, slowCompile ...string) { // the tests of two take a second, those of one take none
				var all []map[string]any
				for _, id := range []string{"one", "two"} {
					step := func(what string) string { return stepCmd("step", j.ledger, label+"-"+id+what, "src.txt", "0") }
					compile := []string{step("-tests")}
					if id == "two" {
						compile = append(compile, slowCompile...)
					}
					all = append(all, space(id, map[string]any{"kind": "cargo", "tests": []string{either(id == "two", stepCmd("sleep", "1"), stepCmd("pass"))},
						"build": []string{step("-crate") + " && " + stepCmd("pass", "cargo")}, "b": []string{strings.Join(append(compile, stepCmd("pass", "cargo test --release")), " && ")}}))
				}
				b.write("src.txt", label+"\n")
				b.plan(planOf(nil, all...))
				b.write(".gate.toml", "parallel_tests = true\n"+readText(t, filepath.Join(b.repo, ".gate.toml")))
			}
			at := func(label string) int { return slices.Index(strings.Split(j.noted(), ","), label) }
			plan("known")
			b.say(0, both...)
			if at("known-one-tests") < 0 || at("known-one-tests") > at("known-two-tests") {
				t.Errorf("with no time on record the order is not the one asked for: %s", j.noted())
			}
			plan("moved", stepCmd("hold", hold), stepCmd("fail", "1"))
			cut := b.start(b.repo, both...)
			ours[strconv.Itoa(cut.cmd.Process.Pid)] = true
			cut.reaches("the longest tests are compiled", func() bool { return at("moved-two-tests") >= 0 })
			next := c.start(c.repo, "build", "--workspace", "ws")
			ours[strconv.Itoa(next.cmd.Process.Pid)] = true
			waiting(t, 1)
			letGo(t, hold)
			if code := cut.ends(); code != 1 {
				t.Errorf("a build whose tests do not compile: exit %d", code)
			}
			next.passes("the build that waited behind the failed compile of tests")
			stopped := strings.Contains(cut.out(), "stopped after two failed: another build waited")
			one, first := at("moved-one-tests"), at("moved-two-tests")
			if at("moved-two-crate") < 0 || first < 0 {
				t.Errorf("the expected first test compile did not run (%s):\n%s", j.noted(), cut.out())
			}
			if hosted {
				if one <= first || stopped || !strings.Contains(cut.out(), "workspace one: pass") {
					t.Errorf("hosted build did not continue after the failed test compile (%s):\n%s", j.noted(), cut.out())
				}
			} else if one >= 0 || !stopped {
				t.Errorf("local build did not give the lane back after the failed test compile (%s):\n%s", j.noted(), cut.out())
			}
			if code, doc := gateJSON(t, b, "stored", "--to", "build"); code == 0 || doc["status"] != "not-stored" {
				t.Errorf("gate stored after the failure: exit %d, %v", code, doc)
			}
			if left := b.runningIn(b.repo); len(left) != 0 {
				t.Errorf("the failed build still holds its folder: %v", left)
			}
			before := strings.Count(j.noted(), "moved-two-tests")
			b.say(1, both...)
			if strings.Count(j.noted(), "moved-two-tests") != before+1 {
				t.Errorf("the failed compile of tests was not asked again: %s", j.noted())
			}
		}
	})

	j.step("an app-compile failure remains first when a later test compile gains waiters", func(t *testing.T) {
		j.clear()
		j.env["GITHUB_ACTIONS"] = "false"
		delete(j.env, "GATE_ARRIVED")
		clear(ours)
		b := lay(j.project("phase-latch"), "phase-latch", noHold, noHold)
		ask := []string{"build", "--workspace", "a-one", "--workspace", "b-two", "--workspace", "z-broken"}
		plan := func(label, release string) {
			var all []map[string]any
			for _, id := range []string{"a-one", "b-two", "z-broken"} {
				step := func(suffix string) string { return stepCmd("step", j.ledger, label+"-"+id+suffix, "src.txt", "0") }
				build, test := step("-build"), step("-tests")+" && "+stepCmd("pass", "cargo test --release")
				if id == "z-broken" {
					build += " && " + stepCmd("fail", "1")
				}
				if id == "a-one" {
					test += " && " + stepCmd("hold", release)
				}
				all = append(all, space(id, map[string]any{"kind": "cargo", "b": []string{test},
					"build": []string{build}, "tests": []string{stepCmd("pass")}}))
			}
			b.write("src.txt", label+"\n")
			b.plan(planOf(nil, all...))
		}
		plan("latch-uncontended", noHold)
		if said := b.say(1, ask...); !ran("latch-uncontended-b-two-tests") || !strings.Contains(said, "went on after z-broken failed") {
			t.Fatalf("independent compiles must continue without a competing waiter (%s): %s", j.noted(), said)
		}

		holdPhase := j.held(filepath.Join(j.tmp, "hold-latch-first-compile"))
		holdC := j.held(filepath.Join(j.tmp, "hold-latch-competitor-c"))
		holdD := j.held(filepath.Join(j.tmp, "hold-latch-competitor-d"))
		// Release holds before the child cleanups, including after a Fatal.
		defer letGo(t, holdPhase)
		defer letGo(t, holdC)
		defer letGo(t, holdD)
		plan("latch-contended", holdPhase)
		c := lay(others["C"], "latch-c", holdC, noHold)
		d := lay(others["D"], "latch-d", holdD, noHold)
		c.plan(noLimit(cfg("latch-c", holdC, noHold)))
		d.plan(noLimit(cfg("latch-d", holdD, noHold)))
		cut := b.start(b.repo, ask...)
		cut.reaches("a successful workspace reaches test compilation after its peer's app failure", func() bool {
			return ran("latch-contended-z-broken-build") && ran("latch-contended-a-one-tests")
		})
		// One contender could acquire the just-released lane before the check
		// and cease waiting. Its hold keeps the other real contender queued.
		first := begin("C", c)
		second := begin("D", d)
		waiting(t, 2)
		letGo(t, holdPhase)
		cut.reaches("the failing gate either yields or tries to queue another test compile", func() bool {
			select {
			case <-cut.ended:
				return true
			default:
			}
			tickets, _ := os.ReadDir(queue)
			return slices.ContainsFunc(tickets, func(ticket os.DirEntry) bool {
				return strings.HasSuffix(ticket.Name(), "-"+strconv.Itoa(cut.cmd.Process.Pid))
			})
		})
		letGo(t, holdC)
		letGo(t, holdD)
		first.passes("the first actual competing gate")
		second.passes("the second actual competing gate")
		if code := cut.ends(); code != 1 || ran("latch-contended-b-two-tests") ||
			!strings.Contains(cut.out(), "stopped after z-broken failed: another build waited") {
			t.Fatalf("expected the first failure to survive the phase boundary and cut later work: exit=%d (%s): %s", code, j.noted(), cut.out())
		}
	})

	j.step("tests run at a lower priority than compiles, and on Windows, which would starve them, at the same", func(t *testing.T) {
		j.clear()
		standardStub(j.write)
		j.plan(planOf(nil, space("ws", map[string]any{"build": []string{stepCmd("priority", j.ledger, "build")}, "tests": []string{stepCmd("priority", j.ledger, "test")}})))
		j.say(0, "build", "--workspace", "ws")
		got := map[string]float64{}
		for _, row := range j.ledgerEvents("priority") {
			where, whereOK := row["where"].(string)
			value, valueOK := row["value"].(float64)
			if _, dup := got[where]; !whereOK || !valueOK || dup {
				t.Fatalf("invalid priority receipt: %v", row)
			}
			got[where] = value
		}
		b, bok := got["build"]
		s, sok := got["test"]
		low := (b != 0 && s == b) // Windows GetPriorityClass returns zero on error.
		switch runtime.GOOS {
		case "linux":
			low = b > 0 && s > 0 && s < b // Linux's raw getpriority is 20 minus nice.
		case "windows":
		default:
			low = s > b
		}
		if !bok || !sok || !low {
			t.Errorf("the build and test must both witness their priority: %v", got)
		}
	})

	// Gate's own tests stood behind every app for each crate they compiled. A test step is told when its run came, and a build it starts takes that place.
	j.step("a build a test starts keeps the place of the run that tests", func(t *testing.T) {
		delete(j.env, "GATE_ARRIVED") // of a run that tests this suite
		j.clear()
		standardStub(j.write)
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{stepCmd("pass")}, "tests": []string{stepCmd("envdump", j.ledger, "tests", "GATE_ARRIVED")}})))
		j.say(0, "build", "--workspace", "ws")
		seen := j.ledgerEvents("env")
		if len(seen) != 1 {
			t.Fatalf("the test step ran %d times", len(seen))
		}
		parent, _ := at(seen[0], "env", "GATE_ARRIVED").(string)
		if parent == "" {
			t.Fatal("a test step is not told when its run came")
		}
		holdLine := j.held(filepath.Join(j.tmp, "hold-line"))
		holder := lay(j.project("holder"), "holder", noHold, noHold)
		holder.plan(noLimit(cfg("holder", holdLine, noHold)))
		later, inner := lay(j.project("later"), "later", noHold, noHold), lay(j.project("inner"), "inner", noHold, noHold)
		clear(ours)
		join := func(b *envBox, waiters int, more ...string) *run {
			r := b.startWith(append(b.envList(), more...), nil, b.repo, both...)
			ours[strconv.Itoa(r.cmd.Process.Pid)] = true
			waiting(t, waiters)
			return r
		}
		first := holder.start(holder.repo, both...)
		first.reaches("holder-build runs", func() bool { return ran("holder-build") })
		second := join(later, 1)
		child := join(inner, 2, "GATE_ARRIVED="+parent) // asked last, as the build a test starts is
		letGo(t, holdLine)
		first.passes("the build that held the line")
		child.passes("the build a test starts")
		second.passes("the build that came after the run that tests")
		order := strings.Split(j.noted(), ",")
		if a, b := slices.Index(order, "inner-build"), slices.Index(order, "later-build"); a < 0 || b < 0 || a > b {
			t.Errorf("a build a test started stood behind one that came after its run: %v", order)
		}
	})
}

// asked is the run id of the build on record as asked for in a folder.
func asked(t *testing.T, home, dir string) string {
	t.Helper()
	dir, _ = filepath.EvalSymlinks(dir)
	records, _ := filepath.Glob(filepath.Join(home, "asked", "*.json"))
	for _, file := range records {
		var rec map[string]any
		raw, _ := os.ReadFile(file)
		if _ = json.Unmarshal(raw, &rec); strings.EqualFold(fmt.Sprint(rec["folder"]), dir) {
			return fmt.Sprint(rec["run_id"])
		}
	}
	t.Fatalf("no build is recorded for %s in %v", dir, records)
	return ""
}

// A repository is built in one folder: the one of its own name in the workspace (Adrian, 24 December 2026).
func TestJourneyOneFolderToBuildIn(t *testing.T) {
	j := newJourney(t)
	version, root := goToolchain(t), filepath.Join(j.tmp, "workspace")
	bin := filepath.Join(j.tmp, "gate-rooted"+exeExt)
	c := fixtureCommand("go", "build", "-trimpath", "-ldflags", "-X main.reposRoot="+root, "-o", bin, ".")
	c.Dir, c.Env = "..", append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("a gate with a workspace of its own: %v\n%s", err, raw)
	}
	j.bin = bin
	copyOf := func(dir, origin string) *envBox { // each is a repository of its own, as a clone is
		b := j.project(dir)
		b.write("main.go", "package main\n\nfunc main() {}\n")
		b.write("go.mod", "module tool\n\ngo 1.21\n")
		standardStub(b.write)
		b.plan(planOf(nil, map[string]any{"id": "tool", "dir": ".", "kind": "go", "toolchain": version, "reads": []string{"main.go", "go.mod"}, "build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}}))
		b.commit("a tool")
		if origin != "" {
			b.git("remote", "add", "origin", origin)
		}
		return b
	}
	const origin = "https://github.com/someone/Tool.git"
	ask := []string{"build", "--workspace", "tool"}

	j.step("the folder of its own name is built, and so is the workspace itself", func(t *testing.T) {
		copyOf("workspace", "git@github.com:someone/everything.git").say(0, ask...)
		copyOf("workspace/tool", origin).say(0, ask...)
	})
	j.step("a clone elsewhere, a second one beside the first and one with no origin are refused by name, and may still be checked", func(t *testing.T) {
		for dir, from := range map[string]string{"scratch/tool": origin, "workspace/tool-release-standard": origin, "workspace/deeper/tool": origin, "workspace/unnamed": ""} {
			b := copyOf(dir, from)
			for _, verb := range []string{"build", "ci"} {
				contains(t, verb+" in "+dir, b.say(2, verb, "--workspace", "tool"), "not-the-main-folder", filepath.Base(dir))
			}
			b.say(0, "preflight", "--workspace", "tool")
		}
	})
	j.step("no link and no variable leads round it", func(t *testing.T) {
		clone := copyOf("scratch/linked", "https://github.com/someone/linked.git")
		link := filepath.Join(root, "linked")
		if runtime.GOOS == "windows" {
			if raw, err := fixtureCommand("cmd", "/c", "mklink", "/J", link, clone.repo).CombinedOutput(); err != nil {
				t.Fatalf("mklink: %v %s", err, raw)
			}
		} else if err := os.Symlink(clone.repo, link); err != nil {
			t.Fatal(err)
		}
		clone.env["GATE_REPOS_ROOT"] = filepath.Dir(clone.repo)
		if code, _, said := clone.gateIn(link, ask...); code != 2 || !strings.Contains(said, "not-the-main-folder") {
			t.Errorf("a build through a link into the workspace: %d %s", code, said)
		}
	})
}
