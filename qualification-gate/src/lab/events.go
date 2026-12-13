package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The events. Each changes something and then has the referee and the gate do the same commit.

func (l *lab) event(name string) {
	switch name {
	case "edit":
		l.evEdit()
	case "docs":
		l.evDocs()
	case "empty":
		l.what = "an empty commit"
		l.both(l.commit(l.what, true), true)
	case "tag":
		l.tags++
		l.what = "a tag on the commit already built"
		must(l.env(), l.repo, "git", "tag", fmt.Sprintf("lab-%d", l.tags), l.last())
		l.both(l.last(), true)
	case "back":
		l.evBack()
	case "stray":
		l.evStray()
	case "lost":
		l.evLost()
	case "damaged":
		l.evDamaged()
	case "flavour":
		l.flavour += "b"
		l.what = "a declared variable changes (LAB_FLAVOUR=" + l.flavour + ")"
		l.both(l.last(), false)
	case "noise":
		l.evNoise()
	case "class_a":
		l.evClassA()
	case "swap":
		l.evSwap()
	case "feature":
		l.evFeature()
	case "queue":
		l.evQueue()
	case "cancel", "kill":
		if !l.resident {
			l.evEdit()
		} else {
			l.stopped(map[string]string{"cancel": "cancelled", "kill": "its runner killed"}[name])
		}
	case "cargo_damage":
		l.evCargoDamage()
	case "trim":
		l.evTrim()
	case "cold":
		l.evCold()
	case "late":
		l.evLate()
	default:
		panic(labBroke{"no such event: " + name})
	}
}

func (l *lab) appendTo(rel, text string) {
	path := filepath.Join(l.repo, filepath.FromSlash(rel))
	old, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(old, text...), 0o644); err != nil {
		panic(labBroke{err.Error()})
	}
}

func (l *lab) evEdit() {
	name := pick(l.rng, l.world.names())
	l.what = "edit " + name
	l.world.bump(name)
	l.both(l.commit(l.what, false), false)
}

func (l *lab) evDocs() {
	l.what = "a commit that changes only documents"
	l.appendTo("docs/notes.md", fmt.Sprintf("line %d\n", l.rng.Intn(1000000)))
	l.both(l.commit(l.what, false), true)
}

func (l *lab) evBack() {
	var earlier []string
	for _, s := range l.shas {
		if s != l.last() && !l.bad[s] {
			earlier = append(earlier, s)
		}
	}
	if len(earlier) == 0 {
		l.evEdit()
		return
	}
	if len(earlier) > 3 {
		earlier = earlier[len(earlier)-3:]
	}
	sha, latest := pick(l.rng, earlier), l.last()
	l.what = "back to an earlier commit, then forward again"
	l.both(sha, false)
	l.both(latest, false)
}

// bases is each workspace's two build folders: the gate's and the referee's.
func (l *lab) bases() (out [][]string) {
	var spaces []string
	for ws := range l.targets {
		spaces = append(spaces, ws)
	}
	sort.Strings(spaces)
	for _, ws := range spaces {
		out = append(out, []string{ws, l.targets[ws], filepath.Join(l.refTarget, ws)})
	}
	return out
}

func (l *lab) evStray() {
	l.what = "stray files in the build folder"
	for _, b := range l.bases() {
		for _, base := range b[1:] {
			for _, f := range [][2]string{{"stray.txt", "x"}, {"release/stray.bin", "y"}, {"cargo-timings/cargo-timing.html", "<html>"},
				{"release/deps/leftover.tmp", "z"}, {"release/build/note.txt", "n"}} {
				path := filepath.Join(base, filepath.FromSlash(f[0]))
				_ = os.MkdirAll(filepath.Dir(path), 0o755)
				_ = os.WriteFile(path, []byte(f[1]+fmt.Sprint(l.rng.Float64())), 0o644)
			}
			for _, rel := range []string{".rustc_info.json", "CACHEDIR.TAG"} {
				if info, err := os.Stat(filepath.Join(base, rel)); err == nil && info.Mode().IsRegular() {
					_ = os.Chtimes(filepath.Join(base, rel), time.Now(), time.Now())
				}
			}
			// What a tool left earlier is rewritten or taken away, as tools do with their own files.
			old, _ := filepath.Glob(filepath.Join(base, "release", "scratch-*"))
			sort.Strings(old)
			for _, path := range old {
				if l.rng.Float64() < 0.5 {
					_ = os.Remove(path)
				} else {
					_ = os.WriteFile(path, []byte("again"+fmt.Sprint(l.rng.Float64())), 0o644)
				}
			}
			_ = os.WriteFile(filepath.Join(base, "release", fmt.Sprintf("scratch-%d.txt", l.rng.Intn(1000000))), []byte("s"), 0o644)
		}
	}
	l.both(l.last(), true)
}

func (l *lab) evLost() {
	l.what = "the built program is deleted from the build folder"
	for _, b := range l.bases() {
		for _, base := range b[1:] {
			_ = os.Remove(filepath.Join(base, "release", program(b[0])+exe))
		}
	}
	l.both(l.last(), false)
}

func (l *lab) trimmed() done {
	if l.resident {
		l.services(false)
	}
	d := run(l.genv(), "", l.gate, "trim")
	if l.resident {
		l.services(true)
	}
	return d
}

func (l *lab) aged(patterns ...string) {
	old := time.Now().Add(-21 * 24 * time.Hour)
	for _, pattern := range patterns {
		paths, _ := filepath.Glob(filepath.Join(l.home, filepath.FromSlash(pattern)))
		for _, path := range paths {
			_ = os.Chtimes(path, old, old)
		}
	}
}

// Trim one workspace's outputs. Both sides retain their shared intermediates.
func (l *lab) evCold() {
	var spaces []string
	for ws := range l.targets {
		spaces = append(spaces, ws)
	}
	sort.Strings(spaces)
	if len(spaces) == 0 { // nothing has built (a seed whose requests failed): nothing to trim
		l.what = "gate trim: nothing has built"
		return
	}
	ws, name := pick(l.rng, spaces), pick(l.rng, l.world.names())
	l.what = fmt.Sprintf("gate trim removes %s after three weeks unused, then edit %s", ws, name)
	l.aged("builds/*/out/" + ws + "/.gate-last-built.json")
	d := l.trimmed()
	if _, err := os.Stat(l.targets[ws]); d.code != 0 || err == nil {
		l.found("gate-failed", "gate trim left %s: %s", ws, tail(d.both(), 300))
	}
	src := filepath.Join(filepath.Dir(filepath.Dir(l.targets[ws])), "src")
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		l.found("gate-failed", "gate trim discarded the active checkout %s: %v", src, err)
	}
	_ = os.RemoveAll(filepath.Join(l.refTarget, ws))
	l.world.bump(name)
	l.both(l.commit("edit "+name, false), false)
}

func (l *lab) evDamaged() {
	l.what = "a stored package is damaged, same size"
	hit := false
	sums, _ := filepath.Glob(filepath.Join(l.home, "artifacts", "*.sums.json"))
	for _, path := range sums {
		program := filepath.Join(strings.TrimSuffix(path, ".sums.json"), "package", "app"+exe)
		if info, err := os.Stat(program); err == nil && info.Mode().IsRegular() {
			_ = os.WriteFile(program, make([]byte, info.Size()), info.Mode().Perm())
			_ = os.Chtimes(program, info.ModTime(), info.ModTime())
			hit = true
		}
	}
	if !hit {
		l.evDocs()
		return
	}
	want := l.referee(l.last())
	l.judge(l.last(), want, l.ask(l.last()), true, false)
}

// evCargoDamage: files go missing from Cargo's own working folder. Cargo owns that folder: the gate may go on
// answering from what it has stored, and when Cargo next runs there the rebuild is the folder's doing.
func (l *lab) evCargoDamage() {
	l.what = "files go missing from Cargo's working folder, then an edit"
	name := pick(l.rng, append(append([]string{}, l.world.layers[0]...), l.world.layers[1]...))
	for _, base := range []string{l.gateBuild(), l.refBuild()} {
		for _, pattern := range []string{"lib" + name + "-*", name + "-*"} {
			gone, _ := filepath.Glob(filepath.Join(base, "release", "deps", pattern))
			since, _ := filepath.Glob(filepath.Join(base, "release", "build", "*", "*", "out", pattern))
			for _, path := range append(gone, since...) {
				if err := os.Remove(path); err != nil {
					panic(labBroke{err.Error()})
				}
			}
		}
	}
	sha := l.last()
	l.referee(sha)
	got := l.ask(sha)
	if !got.ok {
		l.found("gate-failed", "the same commit, nothing a step reads changed: %s", why(got))
	}
	l.programs(got)
	l.world.bump("app")
	sha = l.commit("edit app", false)
	l.referee(sha)
	if got = l.ask(sha); !got.ok { // the rebuild is noted, not stopped (the owner, 10 December): a failure is the gate's
		l.found("gate-failed", "%s", why(got))
		if got = l.ask(sha); !got.ok {
			l.found("gate-failed-twice", "after the damaged folder: %s", why(got))
			return
		}
	}
	l.common(got)
	l.programs(got)
	l.again(sha)
}

// evTrim: everything the gate holds was last written three weeks ago, but it is asked for today. gate trim
// removes what is old: not what is in use.
func (l *lab) evTrim() {
	l.what = "three weeks pass with the same commit asked for, then gate trim"
	l.aged("cache/*/*", "artifacts/*", "jobs/*", "logs/*", "builds/*", "builds/*/src", "builds/*/out/*/.gate-last-built.json")
	sha := l.last()
	want := l.referee(sha)
	l.judge(sha, want, l.ask(sha), true, true)
	if d := l.trimmed(); d.code != 0 {
		l.found("gate-failed", "gate trim: %s", tail(d.both(), 300))
	}
	l.both(sha, true)
	name := pick(l.rng, l.world.names())
	l.world.bump(name)
	l.both(l.commit("edit "+name, false), false)
}

func (l *lab) evNoise() {
	name := pick(l.rng, l.world.names())
	l.what = "edit " + name + " while the caller's shell holds variables no step declares"
	l.noise = map[string]string{"CARGO_PROFILE_RELEASE_OPT_LEVEL": "1", "LAB_NOISE": fmt.Sprint(l.rng.Float64()), "CARGO_INCREMENTAL": "1"}
	l.world.bump(name)
	l.both(l.commit("edit "+name, false), false)
	l.noise = nil
	l.what = "the same commit after those variables are gone"
	l.both(l.last(), false)
}

func (l *lab) evClassA() {
	l.what = "a commit that fails Class A"
	var libs []string
	for _, name := range l.world.names() {
		if l.world.crates[name].Kind == "lib" {
			libs = append(libs, name)
		}
	}
	name := pick(l.rng, libs)
	rel := l.world.folder(name) + "/src/lib.rs"
	const odd = "pub   fn   odd( )   {}\n"
	l.appendTo(rel, odd)
	l.world.bump(name) // a real change too, so there is something to compile if the gate let it through
	sha := l.commit(l.what, false)
	l.bad[sha] = true
	got := l.ask(sha)
	if got.ok {
		l.found("class-a-let-through", "a commit that fails the format check was answered pass")
	}
	if len(got.starts) > 0 {
		l.found("compile-before-class-a", "Class A failed and the compiler was started for: %v", crates(got.starts, ""))
	}
	if len(got.jobs) > 0 {
		l.found("compile-before-class-a", "Class A failed and %d job(s) ran", len(got.jobs))
	}
	l.what = "the commit that repairs it"
	path := filepath.Join(l.repo, filepath.FromSlash(rel))
	raw, _ := os.ReadFile(path)
	_ = os.WriteFile(path, []byte(strings.Replace(string(raw), odd, "", 1)), 0o644)
	l.both(l.commit(l.what, false), false)
}

func (l *lab) evSwap() {
	if _, err := os.Stat(filepath.Join(l.src, "main.go")); err != nil {
		l.evDocs()
		return
	}
	l.swaps++
	l.what = "the gate is replaced by a new build of itself"
	fresh := filepath.Join(l.dir, fmt.Sprintf("gate-%d%s", l.swaps, exe))
	must(append(os.Environ(), "GOFLAGS=-buildvcs=false"), l.src, "go", "build", "-ldflags", fmt.Sprintf("-X main.version=0.5.0-lab%d", l.swaps), "-o", fresh, ".")
	if l.resident {
		l.services(false)
	}
	l.gate = fresh
	must(l.env("GATE_HOME", l.home), "", l.gate, "standin", "install")
	if l.resident {
		l.services(true)
	}
	l.both(l.last(), true)
}

func (l *lab) evFeature() {
	l.what = "a default feature is switched"
	path := filepath.Join(l.repo, "app", "crates", "app", "Cargo.toml")
	raw, _ := os.ReadFile(path)
	text := string(raw)
	if strings.Contains(text, "default = []") {
		text = strings.Replace(text, "default = []", "default = [\"loud\"]", 1)
	} else {
		text = strings.Replace(text, "default = [\"loud\"]", "default = []", 1)
	}
	_ = os.WriteFile(path, []byte(text), 0o644)
	l.both(l.commit(l.what, false), false)
}

// busyEdit is an edit near the bottom of the graph, so there is plenty to compile.
func (l *lab) busyEdit() (string, string) {
	name := pick(l.rng, append([]string{"mac", "codegen"}, l.world.layers[0]...))
	l.world.bump(name)
	return name, l.commit("edit "+name, false)
}

func (l *lab) results(replies ...map[string]any) (jobs []map[string]any) {
	for _, reply := range replies {
		for _, id := range jobsIn(reply) {
			jobs = append(jobs, l.result(id, 900))
		}
	}
	return jobs
}

func (l *lab) refereeBoth(first, second string) map[string]units {
	want := l.referee(first)
	for ws, more := range l.referee(second) {
		want[ws] = union(want[ws], more)
	}
	return want
}

// evQueue: a second commit while the first is building, and a third request that only checks.
func (l *lab) evQueue() {
	if !l.resident {
		l.evEdit()
		return
	}
	name1, first := l.busyEdit()
	name2, second := l.busyEdit()
	l.what = fmt.Sprintf("edit %s, then edit %s asked while the first is building, then a check of a third commit", name1, name2)
	l.appendTo("docs/notes.md", "third\n")
	third := l.commit("documents", false)
	want := l.refereeBoth(first, second)
	since, started, before := l.mark(), time.Now(), l.snapTargets()
	done1, reply1 := l.submit(first, "package", "")
	_, reply2 := l.submit(second, "package", "")
	_, reply3 := l.submit(third, "check", "")
	for label, reply := range map[string]map[string]any{"the second commit": reply2, "the check of a third commit": reply3} {
		if status := str(reply, "status"); status != "pass" && status != "queued" {
			said, _ := json.Marshal(reply["busy"])
			l.found("refused-not-queued", "%s was answered %q: %s %s", label, status, tail(string(said), 300), str(reply, "error"))
		}
	}
	got := l.seen(done1, map[string]any{"status": reply1["status"], "cached": []any{}}, l.results(reply1, reply2), before, since, started)
	// the latest commit is the last in the list
	if l.judge(second, want, got, false, false) {
		l.both(third, false)
	}
}

// RR-03: a second request must be admitted while the wide job runs,
// then use the same compile lane. Test phases may overlap.
func lateLaneProblem(lines []string) string {
	active := map[string]string{}
	seen := map[string]bool{}
	for _, line := range lines {
		parts := strings.Fields(line)
		if len(parts) >= 2 && parts[0] == "E" {
			delete(active, parts[1])
			continue
		}
		if len(parts) < 8 || parts[0] != "S" || parts[5] != "build" {
			continue
		}
		ws := parts[7]
		for _, other := range active {
			if ws != other {
				return "compilers from " + ws + " and " + other + " overlapped"
			}
		}
		active[parts[1]] = ws
		seen[ws] = true
	}
	if !seen["tools"] || !seen["app"] {
		return "the witness did not see both workspaces compile"
	}
	return ""
}

func (l *lab) evLate() {
	var bottom []string
	for _, c := range append([]string{"mac", "codegen"}, l.world.layers[0]...) {
		if !l.world.users(c)["t_lib"] {
			bottom = append(bottom, c)
		}
	}
	if !(l.resident && l.world.two && len(bottom) > 0 && l.budget >= 2) {
		l.evEdit()
		return
	}
	wide := pick(l.rng, bottom)
	l.world.bump(wide)
	first := l.commit("edit "+wide, false)
	l.world.bump("t_lib")
	second := l.commit("edit t_lib", false)
	l.what = fmt.Sprintf("edit %s (app) builds wide, and edit t_lib (tools) arrives while it holds every place", wide)
	want := l.refereeBoth(first, second)
	since, started, before := l.mark(), time.Now(), l.snapTargets()
	done1, reply1 := l.submit(first, "package", "app")
	// Until the wide build holds every place. A small world's build may never be that wide on a machine with
	// many cores: then until it has had two compiles at once for a moment, or is over. (The lab waited two
	// minutes for a width that never came, and then asked after the wide build had ended, which holds nothing.)
	var two time.Time
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, most := l.peek(since)
		if most >= 2 && two.IsZero() {
			two = time.Now()
		}
		if most >= l.budget || (!two.IsZero() && time.Since(two) > 300*time.Millisecond) || l.over(jobsIn(reply1)) {
			break
		}
	}
	_, reply2 := l.submit(second, "package", "tools")
	jobs := l.results(reply1, reply2)
	if len(jobsIn(reply1)) == 0 || len(jobsIn(reply2)) == 0 {
		l.found("refused-not-queued", "missing wide or late job: %v / %v", reply1, reply2)
	} else if why := lateLaneProblem(l.logLines(since)); why != "" {
		l.found("late-lane", "%s", why)
	}
	got := l.seen(done1, map[string]any{"status": reply1["status"], "cached": []any{}}, jobs, before, since, started)
	if l.judge(second, want, got, false, false) {
		l.both(second, false)
	}
}

// over says whether every one of those jobs has its result.
func (l *lab) over(ids []string) bool {
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(l.home, "jobs", id, "result.json")); err != nil {
			return false
		}
	}
	return true
}

// stopped stops a job in the middle of its compiles, then asks for the same commit again.
func (l *lab) stopped(how string) {
	name, sha := l.busyEdit()
	l.what = fmt.Sprintf("edit %s, %s in the middle of the build, then asked again", name, how)
	want := l.referee(sha)
	since, started, before := l.mark(), time.Now(), l.snapTargets()
	d, reply := l.submit(sha, "package", "")
	ids := jobsIn(reply)
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if starts, _ := l.peek(since); starts > 0 || l.over(ids) {
			break
		}
	}
	cancelled := 0.0
	for _, job := range ids {
		if how == "cancelled" {
			run(l.genv(), "", l.gate, "cancel", job)
			cancelled = float64(time.Now().UnixNano()) / 1e9
			continue
		}
		var state map[string]any
		raw, _ := os.ReadFile(filepath.Join(l.home, "state", "running", job+".json"))
		if json.Unmarshal(raw, &state) == nil {
			if pid, _ := state["runner_pid"].(float64); pid > 0 {
				if proc, err := os.FindProcess(int(pid)); err == nil {
					_ = proc.Kill()
				}
			}
		}
	}
	var ended []map[string]any
	var statuses []string
	for _, job := range ids {
		res := l.result(job, 120)
		if l.timing {
			l.interrupted = append(l.interrupted, res)
		}
		statuses = append(statuses, str(res, "status"))
		if res["steps"] != nil { // a job that ended before the stop reached it has passed: what it handed on counts
			ended = append(ended, res)
		}
	}
	waitStart := time.Now()
	time.Sleep(1500 * time.Millisecond)
	l.wait = time.Since(waitStart)
	if left := l.alive(since); len(left) > 0 {
		l.found("process-left", "after the job was %s these compiles were still running: %v", how, left)
	}
	// A cancelled job stops: the compiler is not started for it again once the cancel has been taken. (The gate
	// looks for a cancel three times a second; two seconds is for a slow machine to end the step's processes.)
	if late := l.startedAfter(since, cancelled+2); cancelled > 0 && len(late) > 0 {
		l.found("cancel-ignored", "compiles started more than two seconds after the job was cancelled (%v): %v", statuses, late)
	}
	first := l.seen(d, map[string]any{"status": "queued", "cached": []any{}}, ended, before, since, started)
	again := l.ask(sha)
	merged := again
	merged.wrote = merge(first.wrote, again.wrote, again.wrote)
	merged.starts = append(append([]compile{}, first.starts...), again.starts...)
	if first.most >= again.most {
		merged.most, merged.peak = first.most, first.peak
	}
	if !again.ok {
		l.found("gate-failed", "asked again after the job was %s (%v): %s", how, statuses, why(again))
		again2 := l.ask(sha)
		if !again2.ok {
			l.found("gate-failed-twice", "%s", why(again2))
			return
		}
		wrote, starts := merge(merged.wrote, again2.wrote, again2.wrote), append(merged.starts, again2.starts...)
		merged = again2
		merged.wrote, merged.starts = wrote, starts
	}
	l.compare(want, merged.wrote)
	l.common(merged)
	l.programs(merged)
	l.again(sha)
}
