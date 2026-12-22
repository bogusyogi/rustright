package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	r := &run{t: b.t, cmd: exec.Command(b.bin, args...), ended: make(chan struct{})}
	r.cmd.Dir, r.cmd.Env, r.cmd.Stdout, r.cmd.Stderr = dir, env, into{r, &r.stdout}, into{r, &r.stderr}
	if in != nil {
		r.cmd.Stdin = in
	}
	if err := r.cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	go func() { _ = r.cmd.Wait(); close(r.ended) }()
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
		until(r.t, "the run says "+want, func() bool { return strings.Contains(r.err(), want) })
	}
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
		"build": []string{stepCmd("needs", "local.env") + " && " + j.note("built") + " && " + stepCmd("hold", hold)}}))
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
		_ = os.Remove(hold)
		first.passes("the build that was asked first")
		if left := j.runningIn(j.repo); len(left) != 0 || j.noted() != "built" {
			t.Errorf("an ended build still holds the folder, or another ran: %v %s", left, j.noted())
		}
	})

	j.step("an edit under a build costs its pass and nobody their file", func(t *testing.T) {
		_ = j.held(hold)
		j.write("src/a.txt", "more files to build\n")
		tree := j.ask(0, "preflight", "--workspace", "ws")["tree"].(string)
		building := j.start(j.repo, ask...)
		j.awaits("built")
		j.write("src/a.txt", "somebody's work\n")
		j.write("other.txt", "moved\n")
		j.git("add", "-A")
		j.git("commit", "-q", "-m", "the branch moves while the build works")
		_ = os.Remove(hold)
		if code := building.ends(); code != 1 || !strings.Contains(building.out()+building.err(), "files changed while this step ran: other.txt, src/a.txt") {
			t.Errorf("a build whose folder was edited under it: %d\n%s%s", code, building.out(), building.err())
		}
		if got := readText(t, path); got != "somebody's work\n" {
			t.Errorf("the edit was not left alone: %q", got)
		}
		for _, args := range [][]string{{"stored", "--to", "build"}, {"stored", "--commit", tree, "--to", "build"}} {
			if code, out, _ := j.gate(args...); code == 0 {
				t.Errorf("gate %v: a build of mixed files is stored as a pass: %s", args, out)
			}
		}
	})

	j.step("an agent's write to the held folder is refused by Gate alone, and allowed when the run ends", func(t *testing.T) {
		user := filepath.Join(j.tmp, "agents")
		for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
			was, had := j.env[name]
			defer func() {
				if delete(j.env, name); had {
					j.env[name] = was
				}
			}()
			j.env[name] = user
		}
		settings := map[string]string{filepath.Join(user, ".claude", "settings.json"): "{\n  \"model\": \"mine\",\n  \"hooks\": {\n    \"PreToolUse\": [\n      {\"matcher\": \"Bash\", \"hooks\": [{\"type\": \"command\", \"command\": \"theirs\"}]}\n    ]\n  }\n}\n",
			filepath.Join(user, ".codex", "hooks.json"): "{}\n"}
		for file, text := range settings {
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		contains(t, "doctor before the install", func() string { _, out, _ := j.gate("doctor"); return out }(), "FAIL  writes to a folder a run works in")
		j.say(0, "version", "--install-bin")
		j.say(0, "version", "--install-bin") // again adds nothing
		var command string
		for file, text := range settings {
			var now struct {
				Hooks struct {
					PreToolUse []struct {
						Matcher string
						Hooks   []struct{ Command string }
					}
				}
			}
			raw := readText(t, file)
			if err := json.Unmarshal([]byte(raw), &now); err != nil {
				t.Fatalf("%s is broken: %v\n%s", file, err, raw)
			}
			all := now.Hooks.PreToolUse
			if theirs := strings.Count(text, "matcher"); len(all) != theirs+1 || theirs == 1 && (all[0].Hooks[0].Command != "theirs" || !strings.Contains(raw, "\"model\": \"mine\"")) {
				t.Fatalf("the hooks in %s: %s", file, raw)
			}
			command = all[len(all)-1].Hooks[0].Command
		}
		program, rest, _ := strings.Cut(strings.TrimPrefix(command, "\""), "\"")
		asks := func(cwd, tool string, input map[string]any) (int, string) {
			t.Helper()
			c := exec.Command(filepath.FromSlash(program), strings.Fields(rest)...)
			var said bytes.Buffer
			c.Env, c.Dir, c.Stderr = j.envList(), j.tmp, &said
			c.Stdin = bytes.NewReader(must(json.Marshal(map[string]any{"cwd": cwd, "tool_name": tool, "tool_input": input})))
			_ = c.Run()
			return c.ProcessState.ExitCode(), said.String()
		}
		shell := func(text string) map[string]any { return map[string]any{"command": text} }
		slash := filepath.ToSlash
		_ = j.held(hold)
		building := j.start(j.repo, ask...)
		j.awaits("built")
		id := fmt.Sprint(at(j.runningIn(j.repo), 0, "run_id"))
		type write struct {
			cwd, tool string
			input     map[string]any
		}
		refused := []write{
			{j.tmp, "Edit", map[string]any{"file_path": path}},
			{j.tmp, "Write", map[string]any{"file_path": filepath.Join(j.repo, "not", "there", "yet.txt")}},
			{j.repo, "apply_patch", shell("*** Begin Patch\n*** Update File: src/a.txt\n@@\n-a\n+b\n*** End Patch")},
			{j.repo, "shell", map[string]any{"command": []string{"bash", "-lc", "echo x > src/a.txt"}}},
			{j.tmp, "Bash", shell("cd '" + slash(j.repo) + "' && python3 - <<'EOF'\nopen('src/a.txt','w').write('x')\nEOF")},
			{j.tmp, "Bash", shell("cat <<EOF >> \"" + slash(path) + "\"\nx\nEOF")},
			{j.tmp, "Bash", shell("git -C '" + slash(j.repo) + "' checkout -- .")},
			{j.tmp, "PowerShell", shell("Set-Content -Path '" + slash(path) + "' -Value x")},
		}
		for _, text := range []string{"sed -i '' s/a/b/ src/a.txt", "rm -rf src", "mv src/a.txt /tmp/x", "cp /tmp/x src/", "true; tee src/a.txt < /tmp/x", "git stash", "pnpm install", "cat <<< x\ntouch new.txt"} {
			refused = append(refused, write{j.repo, "Bash", shell(text)})
		}
		for _, w := range refused {
			if code, said := asks(w.cwd, w.tool, w.input); code != 2 || !strings.Contains(said, "gate cancel "+id) {
				t.Errorf("a write to the held folder is let through: %v: %d %s", w, code, said)
			}
		}
		away := slash(filepath.Join(j.tmp, "away.txt"))
		allowed := []write{
			{j.tmp, "Edit", map[string]any{"file_path": filepath.Join(beside, "src", "a.txt")}},
			{j.repo, "Write", map[string]any{"file_path": filepath.Join(j.tmp, "away.txt")}},
		}
		for _, text := range []string{"cat src/a.txt 2>&1 | grep a > /dev/null", "git status && git add -A && git diff > '" + away + "'", "chmod 755 '" + away + "'", "echo 'rm src/a.txt > src/a.txt'",
			"gate cancel " + id, "sed -n 1,2p src/a.txt", "python3 -c \"print(open('src/a.txt').read())\"", "cd '" + slash(beside) + "' && touch src/a.txt"} {
			allowed = append(allowed, write{j.repo, "Bash", shell(text)})
		}
		for _, w := range allowed {
			if code, said := asks(w.cwd, w.tool, w.input); code != 0 {
				t.Errorf("what writes nothing in the held folder is refused: %v: %d %s", w, code, said)
			}
		}
		if said := j.say(2, "lock"); !strings.Contains(said, "gate cancel "+id) {
			t.Errorf("gate lock in a held folder: %s", said)
		}
		_ = os.Remove(hold)
		building.passes("the build nobody could write under")
		for _, w := range refused {
			if code, said := asks(w.cwd, w.tool, w.input); code != 0 {
				t.Errorf("a write is refused after the run ended: %v: %d %s", w, code, said)
			}
		}
		for file, text := range settings {
			j.say(0, "standin", "unblock", filepath.Dir(file))
			if raw := readText(t, file); strings.Contains(raw, "_hook") || strings.Contains(raw, "theirs") != strings.Contains(text, "theirs") {
				t.Errorf("unblock left %s", raw)
			}
		}
		j.write("src/a.txt", "written when the run had ended\n") // the next step's build is one Gate has no result of
	})

	j.step("a build is cancelled from another terminal and says so once", func(t *testing.T) {
		_ = j.held(hold)
		building := j.start(j.repo, ask...)
		j.awaits("built")
		id := fmt.Sprint(at(j.runningIn(j.repo), 0, "run_id"))
		j.say(0, "cancel", id)
		if building.ends() == 0 || len(j.runningIn(j.repo)) != 0 {
			t.Error("a cancelled build passed, or still holds the folder")
		}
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
		_ = os.Remove(hold)
		j.say(0, ask...)
	})
}

// Several projects build at once: one compiles at a time in the order they came, whole builds at a time, and everything else goes on.
func TestJourneyManyProjectsInOneLine(t *testing.T) {
	j := newJourney(t)
	noHold := filepath.Join(j.tmp, "no-hold") // never there: `hold` takes that as released
	holdBuild, holdTests, holdChecks := filepath.Join(j.tmp, "hold-build"), filepath.Join(j.tmp, "hold-tests"), filepath.Join(j.tmp, "hold-checks")
	cfg := func(label, hold, tests string) map[string]any {
		note := func(name string) string { return stepCmd("step", j.ledger, label+name, "src.txt", "0") }
		one := func(id string, more map[string]any) map[string]any {
			more["kind"], more["b"] = "cargo", []string{stepCmd("pass", "cargo")} // only what may compile Rust takes the line
			return space(id, more)
		}
		return planOf([]map[string]any{check("ok", note("-check")+" && "+stepCmd("hold", holdChecks), "reads", []string{"src.txt"})},
			one("ws", map[string]any{"timeout_s": 5, "build": []string{note("-build") + " && " + stepCmd("hold", hold)}, "tests": []string{note("-test") + " && " + stepCmd("hold", tests)}}),
			one("more", map[string]any{"build": []string{note("-more")}, "tests": []string{stepCmd("pass")}}))
	}
	lay := func(b *envBox, label, hold, tests string) *envBox {
		b.write("src.txt", label+"\n")
		standardStub(b.write)
		b.plan(cfg(label, hold, tests))
		return b
	}
	first := cfg("A", holdBuild, holdTests)
	delete(first["workspaces"].([]map[string]any)[0], "timeout_s") // the one that is held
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
		j.awaits("A-build")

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
		_ = os.Remove(holdChecks)
		for _, c := range checks {
			c.passes("a preflight beside a build")
		}

		b, c, d, e := others["B"], others["C"], others["D"], others["E"]
		second := begin("B", b)
		waiting(t, 1)
		if held := j.runningIn(b.repo); len(held) != 0 {
			t.Errorf("a build that waits in line holds its folder: %v", held)
		}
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
		// A build whose files change while it waits compiles nothing and says why.
		superseded := begin("E", e)
		waiting(t, 4)
		e.write("src.txt", "newer files\n")
		time.Sleep(6 * time.Second) // longer than all the work B may do: waiting is not work
		if ran("B-build") {
			t.Fatal("the second project compiled while the first held the line")
		}
		if state := j.ask(0, "status", asked(t, j.home, b.repo))["state"]; state != "running" {
			t.Errorf("a build was ended for waiting in line: %v", state)
		}
		_ = os.Remove(holdBuild) // A's compile ends, and the line moves on before its tests
		j.awaits("A-test")
		j.awaits("D-build")
		if !exists(holdTests) {
			t.Error("A's tests ended before B compiled")
		}
		if code := superseded.ends(); code == 0 || ran("E-build") || !strings.Contains(superseded.out()+superseded.err(), "folder-changed") {
			t.Errorf("a build whose files changed in line: exit %d\n%s%s", code, superseded.out(), superseded.err())
		}
		var turns []string
		for _, label := range strings.Split(j.noted(), ",") {
			if strings.HasSuffix(label, "-build") || strings.HasSuffix(label, "-more") {
				turns = append(turns, label)
			}
		}
		// All parts of a build compile in its one turn, and no other build comes between them, also while its tests run.
		if !slices.Equal(turns, []string{"A-more", "A-build", "B-more", "B-build", "C-more", "C-build", "D-more", "D-build"}) {
			t.Errorf("the builds did not take the line whole and in the order they came: %v", turns)
		}
		_ = os.Remove(holdTests)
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
			if err := json.Unmarshal([]byte(line), &row); err != nil || row["worked_seconds"] == nil {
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
	})

	j.step("a build that is cancelled or killed gives its place to the next", func(t *testing.T) {
		b, c, d := others["B"], others["C"], others["D"]
		holdB, holdC := j.held(filepath.Join(j.tmp, "hold-b")), j.held(filepath.Join(j.tmp, "hold-c")) // never removed here: only the end of its build frees the line
		b.write("src.txt", "again\n")
		b.plan(cfg("B2", holdB, noHold))
		c.write("src.txt", "again\n")
		c.plan(cfg("C2", holdC, noHold))
		d.write("src.txt", "again\n")
		d.plan(cfg("D2", noHold, noHold))
		cancelled := begin("B", b)
		j.awaits("B2-build")
		killed := begin("C", c)
		waiting(t, 1)
		last := begin("D", d)
		waiting(t, 2)
		j.say(0, "cancel", asked(t, j.home, b.repo))
		if cancelled.ends() == 0 {
			t.Error("a cancelled build ended as a pass")
		}
		j.awaits("C2-build")
		if err := killed.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		killed.ends()
		last.passes("the build already in line, after the one in front was killed")
		if left := j.runningIn(c.repo); len(left) != 0 {
			t.Errorf("a killed run still holds its folder: %v", left)
		}
		_ = os.Remove(holdC)
		c.say(0, both...)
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
