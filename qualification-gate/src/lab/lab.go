// Command lab is the referee: the gate against plain Cargo, on random repositories.
//
// For one seed the lab makes a random repository (world.go) and a random list of events: edits, a documents-only
// commit, an empty commit, a tag, a return to an earlier commit, stray files in the build folder, a lost or
// damaged program, a changed variable, a commit that fails Class A, a new build of the gate. Each event is done
// twice:
//
//	the referee   plain Cargo, in an ordinary checkout that is moved from commit to commit and keeps its build
//	              folder;
//	the gate      the same commit asked of the gate.
//
// Nothing is expected by hand. After each event the gate must have
//
//  1. had the compiler write exactly what plain Cargo wrote: no more (work repeated), no less (something stale
//     kept);
//  2. handed on programs that print what the referee's print;
//  3. started no compiler for a commit whose Class A fails, and none in the test lane;
//  4. never had more compiles running at once than its budget;
//  5. answered the same request again with nothing run and nothing written.
//
// Compiles are counted by a program named rustc that the lab puts in front of the real compiler (shim.rs), and by
// reading the build folders from the disk. Neither is the gate's own report.
//
// A seed that fails prints itself. `go run ./lab --gate <gate> --seed N` replays it. Run from the gate's src
// folder. Exit 0: every seed held. Exit 1: findings, listed. Exit 2: the lab itself broke.
//
// Ported from lab/lab.py on 11 December 2026. The seeds do not make the worlds the Python lab made: the two
// draw their numbers differently.
package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed shim.rs
var shimSource []byte

var (
	exe      = map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"]
	unitHash = regexp.MustCompile(`^[0-9a-f]{16}$`)
	hashed   = regexp.MustCompile(`^(?:lib)?([A-Za-z0-9_]+)-[0-9a-f]{16}(\..+)?$`)
	ran      = map[string]bool{"out": true, "output": true, "stderr": true, "invoked.timestamp": true, "root-output": true}
	final    = map[string]bool{"": true, ".rlib": true, ".rmeta": true, ".d": true, ".so": true, ".dylib": true, ".dll": true, ".exe": true,
		".pdb": true, ".lib": true, ".a": true, ".dll.lib": true, ".dll.exp": true}
	// What a caller's shell may hold that must not change a build (the referee never has them).
	clean = map[string]bool{"RUSTFLAGS": true, "RUSTDOCFLAGS": true, "RUSTC": true, "RUSTC_WRAPPER": true, "RUSTC_WORKSPACE_WRAPPER": true,
		"CARGO_BUILD_BUILD_DIR": true, "CARGO_TARGET_DIR": true, "CARGO_BUILD_JOBS": true, "CARGO_ENCODED_RUSTFLAGS": true, "MAKEFLAGS": true, "CARGO_MAKEFLAGS": true,
		"GATE_HOME": true, "GATE_CORE_SHARE": true, "CLIPPY_ARGS": true}
)

// labBroke is the lab not able to do its own part: not a finding about the gate.
type labBroke struct{ why string }

type done struct {
	code     int
	out, err string
}

func (d done) both() string { return d.out + d.err }

func either[T any](when bool, a, b T) T {
	if when {
		return a
	}
	return b
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// shell runs a command as a shell reads it, as a step list's commands are run.
func shell(env []string, cwd, cmd string) done {
	if runtime.GOOS == "windows" {
		return run(env, cwd, "cmd", "/c", cmd)
	}
	return run(env, cwd, "sh", "-c", cmd)
}

// run runs a program with its words.
func run(env []string, cwd string, cmd ...string) done {
	c := exec.Command(cmd[0], cmd[1:]...)
	var out, errOut strings.Builder
	c.Dir, c.Env, c.Stdout, c.Stderr = cwd, env, &out, &errOut
	err := c.Run()
	code := 0
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	} else if err != nil {
		code = 127
		errOut.WriteString(err.Error())
	}
	return done{code, out.String(), errOut.String()}
}

func must(env []string, cwd string, cmd ...string) string {
	d := run(env, cwd, cmd...)
	if d.code != 0 {
		panic(labBroke{fmt.Sprintf("%v (in %s): %s%s", cmd, cwd, tail(d.out, 2000), tail(d.err, 2000))})
	}
	return d.out
}

type finding struct {
	Seed   int64  `json:"seed"`
	Step   int    `json:"step"`
	Event  string `json:"event"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

type stamp struct{ size, mtime int64 }

type unit struct{ place, crate, kind string }

type units map[unit]bool

func (u units) list() []string {
	var out []string
	for x := range u {
		out = append(out, fmt.Sprintf("(%s %s %s)", x.place, x.crate, x.kind))
	}
	sort.Strings(out)
	return out
}

func union(a, b units) units {
	out := units{}
	for x := range a {
		out[x] = true
	}
	for x := range b {
		out[x] = true
	}
	return out
}

type compile struct{ crate, kind, lane, unit string }

// answer is one request of the gate, and what was seen of it.
type answer struct {
	ok      bool
	code    int
	reply   map[string]any
	jobs    []map[string]any
	wrote   map[string]units
	starts  []compile
	most    int
	peak    []string
	seconds float64
	out     string
}

type lab struct {
	seed                      int64
	gate, only, standard      string
	sharedBuild               string
	count                     int
	rng                       *rand.Rand
	dir, repo, ref, home      string
	refTarget, log, bin, src  string
	world                     *world
	spaces                    []labSpace
	findings                  []finding
	targets, packages         map[string]string
	flavour, held, what       string
	noise                     map[string]string
	swaps, tags, peak, budget int
	gateS, refS               float64
	stepS, jobS, classS       float64 // of the gate's time: inside its jobs' steps, inside its jobs, in Class A
	repeatS                   float64 // the same request asked again, to see that nothing runs: not part of gateS
	atPeak, shas              []string
	step                      int
	procs                     []*exec.Cmd
	bad                       map[string]bool
	timing, repeating         bool
	pending                   []submission
	timings                   []*window
	interrupted               []map[string]any
	wait                      time.Duration
	resident                  bool
}

func newLab(seed int64, gate, work, src string, events int, only string) *lab {
	gate, _ = filepath.Abs(gate)
	l := &lab{seed: seed, gate: gate, count: events, only: only, src: src, rng: rand.New(rand.NewSource(seed)),
		targets: map[string]string{}, packages: map[string]string{}, flavour: "a", what: "start", bad: map[string]bool{}}
	l.dir = filepath.Join(work, fmt.Sprintf("seed-%d", seed))
	_ = os.RemoveAll(l.dir)
	l.repo, l.ref = filepath.Join(l.dir, fmt.Sprintf("w%d", seed)), filepath.Join(l.dir, "ref")
	l.home, l.refTarget, l.log = filepath.Join(l.dir, "home"), filepath.Join(l.dir, "ref-target"), filepath.Join(l.dir, "compiles.log")
	l.resident = l.rng.Float64() < 0.4 // the resident services, or one process per request
	return l
}

// -- setting up ------------------------------------------------------------------------------------------------

func (l *lab) env(more ...string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if name == "" || l.timing && upper == "GIT_TRACE2_PARENT_SID" || clean[upper] || strings.HasPrefix(upper, "CARGO_PROFILE_") {
			continue
		}
		if runtime.GOOS == "windows" {
			name = upper
		}
		env[name] = value
	}
	// A gate installed on this machine puts its native stand-ins (cmake, cc, ...) first on the PATH: plain Cargo would
	// start them, and they refuse to run outside a gate step (the Mac, 11 December). The lab's PATH leaves them out;
	// its own gate puts its own in its steps.
	var kept []string
	for _, dir := range filepath.SplitList(env["PATH"]) {
		if !(filepath.Base(dir) == "native" && filepath.Base(filepath.Dir(dir)) == "bin") {
			kept = append(kept, dir)
		}
	}
	env["PATH"] = strings.Join(append([]string{filepath.Join(l.dir, "shim"), l.bin}, kept...), string(os.PathListSeparator))
	// Each randomized world models one isolated user account. Multiple homes inside
	// that world still see the engine's one shared intermediate directory.
	env["LOCALAPPDATA"], env["XDG_CACHE_HOME"] = filepath.Join(l.dir, "user-cache"), filepath.Join(l.dir, "user-cache")
	if runtime.GOOS == "darwin" {
		realHome, err := os.UserHomeDir()
		if err != nil {
			panic(labBroke{err.Error()})
		}
		if env["RUSTUP_HOME"] == "" {
			env["RUSTUP_HOME"] = filepath.Join(realHome, ".rustup")
		}
		if env["CARGO_HOME"] == "" {
			env["CARGO_HOME"] = filepath.Join(realHome, ".cargo")
		}
		env["HOME"] = filepath.Join(l.dir, "user-home")
		if err := os.MkdirAll(env["HOME"], 0o755); err != nil {
			panic(labBroke{err.Error()})
		}
	}
	// An empty RUSTC_WRAPPER is Cargo's own way to say "no wrapper", over its config: on a machine where
	// `gate standin block` wrote one into ~/.cargo/config.toml, plain Cargo here is still plain.
	for k, v := range map[string]string{"RUSTC_WRAPPER": "", "LAB_FLAVOUR": l.flavour, "CARGO_NET_OFFLINE": "true", "GIT_AUTHOR_NAME": "lab",
		"GIT_AUTHOR_EMAIL": "lab@example.invalid", "GIT_COMMITTER_NAME": "lab", "GIT_COMMITTER_EMAIL": "lab@example.invalid", "GIT_CONFIG_NOSYSTEM": "1"} {
		env[k] = v
	}
	for i := 0; i+1 < len(more); i += 2 {
		env[more[i]] = more[i+1]
	}
	var out []string
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// genv is the environment the gate is asked in: the lab's, the gate's home, and whatever the caller's shell holds.
func (l *lab) genv(more ...string) []string {
	more = append([]string{"GATE_HOME", l.home}, more...)
	for k, v := range l.noise {
		more = append(more, k, v)
	}
	return l.env(append(more, l.traceEnv("gate")...)...)
}

// Each seed owns a fresh home. Pin the same real checker the workflow built
// from the candidate commit, before starting either resident service.
func pinStandard(home, standard string) error {
	path, err := filepath.Abs(standard)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pin, err := json.Marshal(map[string][]string{"cmd": {path}, "sha256": {fmt.Sprintf("%x", sha256.Sum256(raw))}})
	if err != nil {
		return err
	}
	if err = os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, "floor.json"), pin, 0o644)
}

func (l *lab) setup() {
	if err := pinStandard(l.home, l.standard); err != nil {
		panic(labBroke{"pin standard: " + err.Error()})
	}

	if err := os.MkdirAll(filepath.Join(l.dir, "shim"), 0o755); err != nil {
		panic(labBroke{err.Error()})
	}
	l.bin = filepath.Join(strings.TrimSpace(must(nil, "", "rustc", "--print", "sysroot")), "bin")
	real, shim := filepath.Join(l.bin, "rustc"+exe), filepath.Join(l.dir, "shim")
	_ = os.WriteFile(filepath.Join(shim, "shim.rs"), shimSource, 0o644)
	must(nil, "", real, "-O", filepath.Join(shim, "shim.rs"), "-o", filepath.Join(shim, "rustc"+exe))
	_ = os.WriteFile(filepath.Join(shim, "lab.conf"), []byte(real+"\n"+l.log+"\n"), 0o644)
	l.world = newWorld(l.rng, l.repo)
	l.world.write()
	_ = os.WriteFile(filepath.Join(l.dir, "world.json"), []byte(l.world.dump()), 0o644)
	list, spaces := l.world.steps()
	l.spaces = spaces
	for _, space := range l.spaces {
		must(l.env(), filepath.Join(l.repo, space.Dir), "cargo", "generate-lockfile", "--offline")
		must(l.env(), filepath.Join(l.repo, space.Dir), "cargo", "fmt", "--all")
	}
	raw, _ := json.MarshalIndent(list, "", " ")
	_ = os.WriteFile(filepath.Join(l.repo, "gate.json"), append(raw, '\n'), 0o644)
	must(nil, "", "git", "init", "-q", "-b", "main", l.repo)
	must(nil, l.repo, "git", "config", "core.autocrlf", "false")
	l.commit("the world", false)
	must(l.env("GATE_HOME", l.home), "", l.gate, "standin", "install")
	var layout map[string]string
	layoutJSON := must(l.genv(), "", l.gate, "paths", "--json")
	if json.Unmarshal([]byte(layoutJSON), &layout) != nil || !filepath.IsAbs(layout["build_dir"]) {
		panic(labBroke{"gate paths gave no shared intermediate directory"})
	}
	l.sharedBuild = layout["build_dir"]
	if l.resident {
		l.services(true)
	}
}

func (l *lab) commit(message string, empty bool) string {
	must(l.env(), l.repo, "git", "add", "-A")
	args := []string{"git", "commit", "-q", "-m", message}
	if empty {
		args = append(args, "--allow-empty")
	}
	must(l.env(), l.repo, args...)
	sha := strings.TrimSpace(must(nil, l.repo, "git", "rev-parse", "HEAD"))
	l.shas = append(l.shas, sha)
	return sha
}

func (l *lab) last() string { return l.shas[len(l.shas)-1] }

// -- observing -------------------------------------------------------------------------------------------------

func (l *lab) found(kind, format string, args ...any) {
	f := finding{l.seed, l.step, l.what, kind, fmt.Sprintf(format, args...)}
	l.findings = append(l.findings, f)
	fmt.Printf("    FINDING %s: %s\n", kind, f.Detail)
}

// snap is every file under a build folder's deps, build and examples: its size and time, read from the disk.
func snap(target string) map[string]stamp {
	seen, release := map[string]stamp{}, filepath.Join(target, "release")
	for _, area := range []string{"deps", "build", "examples"} {
		_ = filepath.Walk(filepath.Join(release, area), func(path string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() {
				rel, _ := filepath.Rel(release, path)
				seen[filepath.ToSlash(rel)] = stamp{info.Size(), info.ModTime().UnixNano()}
			}
			return nil
		})
	}
	return seen
}

// wrote is what the compiler and the build scripts wrote, as (place, crate, kind).
func wrote(before, after map[string]stamp) units {
	out := units{}
	for rel, s := range after {
		if old, was := before[rel]; was && old == s {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) < 2 {
			continue
		}
		// Cargo 1.100 and later: build/<package>/<hash>/out holds what the compiler wrote for the package's
		// crates and its build script, and run what the script wrote when it ran.
		if parts[0] == "build" && len(parts) >= 5 && unitHash.MatchString(parts[2]) {
			file := parts[len(parts)-1]
			named := hashed.FindStringSubmatch(file)
			switch {
			case parts[3] == "run" && ran[parts[4]]:
				out[unit{"build", strings.ReplaceAll(parts[1], "-", "_"), "ran"}] = true
			case parts[3] == "out" && len(parts) == 5 && strings.HasPrefix(file, "build_script_build"):
				out[unit{"build", strings.ReplaceAll(parts[1], "-", "_"), "script"}] = true
			case parts[3] == "out" && len(parts) == 5 && named != nil && final[named[2]]:
				out[unit{"deps", named[1], either(named[2] == "", "program", strings.TrimPrefix(named[2], "."))}] = true
			}
			continue
		}
		named := hashed.FindStringSubmatch(parts[1])
		if named != nil && parts[0] == "build" {
			kind := "script"
			if len(parts) > 2 && ran[parts[2]] {
				kind = "ran"
			}
			out[unit{"build", named[1], kind}] = true
		} else if named != nil && len(parts) == 2 && final[named[2]] {
			kind := "program"
			if named[2] != "" {
				kind = named[2][1:]
			}
			out[unit{parts[0], named[1], kind}] = true
		}
	}
	return out
}

func (l *lab) logLines(since int64) []string {
	raw, err := os.ReadFile(l.log)
	if err != nil || since > int64(len(raw)) {
		return nil
	}
	return strings.Split(string(raw[since:]), "\n")
}

// compiles is the compiles the shim saw from byte `since` of its log, and the most at once.
func (l *lab) compiles(since int64) ([]compile, int) {
	type mark struct {
		at     float64
		change int
		pid    string
		name   string
	}
	var starts []compile
	var marks []mark
	ended := map[string]bool{}
	for _, line := range l.logLines(since) {
		part := strings.Fields(line)
		if len(part) >= 6 && part[0] == "S" {
			c := compile{part[3], part[4], part[5], "-"}
			if len(part) > 6 {
				c.unit = part[6]
			}
			starts = append(starts, c)
			at, _ := strconv.ParseFloat(part[2], 64)
			marks = append(marks, mark{at, 1, part[1], part[3] + "(" + part[5] + ")"})
		} else if len(part) >= 3 && part[0] == "E" {
			at, _ := strconv.ParseFloat(part[2], 64)
			marks = append(marks, mark{at, -1, part[1], ""})
			ended[part[1]] = true
		}
	}
	sort.SliceStable(marks, func(i, j int) bool {
		if marks[i].at != marks[j].at {
			return marks[i].at < marks[j].at
		}
		return marks[i].change < marks[j].change
	})
	running, most := map[string]string{}, 0
	l.atPeak = nil
	for _, m := range marks {
		// A compile that was killed has no end in the log: it is not counted as running on.
		if m.change > 0 && !ended[m.pid] && !there(m.pid) {
			continue
		}
		if m.change > 0 {
			running[m.pid] = m.name
		} else {
			delete(running, m.pid)
		}
		if len(running) > most {
			most, l.atPeak = len(running), nil
			for _, name := range running {
				l.atPeak = append(l.atPeak, name)
			}
			sort.Strings(l.atPeak)
		}
	}
	return starts, most
}

// peek is how many compiles have started from byte `since` of the shim's log, and the most at once, while a build
// is under way and nothing has been killed: a compile with no end is taken as running, without asking the system.
func (l *lab) peek(since int64) (starts, most int) {
	running := 0
	for _, line := range l.logLines(since) {
		if strings.HasPrefix(line, "S ") {
			starts, running = starts+1, running+1
		} else if strings.HasPrefix(line, "E ") {
			running--
		}
		most = max(most, running)
	}
	return starts, most
}

// startedAfter is the crates whose compile the shim saw start, from byte `since` of its log, later than that time.
func (l *lab) startedAfter(since int64, at float64) (late []string) {
	for _, line := range l.logLines(since) {
		part := strings.Fields(line)
		if len(part) >= 4 && part[0] == "S" {
			if when, _ := strconv.ParseFloat(part[2], 64); when > at {
				late = append(late, part[3])
			}
		}
	}
	return late
}

// there says whether that process is still running. One that has ended and waits to be collected is not.
func there(pid string) bool {
	if runtime.GOOS == "windows" {
		return strings.Contains(run(nil, "", "tasklist", "/FI", "PID eq "+pid, "/NH").out, pid)
	}
	if stat, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil {
		i := strings.LastIndex(string(stat), ")")
		return i >= 0 && !strings.HasPrefix(strings.TrimSpace(string(stat)[i+1:]), "Z")
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		return false
	}
	return run(nil, "", "kill", "-0", pid).code == 0
}

func (l *lab) mark() int64 {
	if info, err := os.Stat(l.log); err == nil {
		return info.Size()
	}
	return 0
}

func printed(program string) string {
	program += exe
	if info, err := os.Stat(program); err != nil || !info.Mode().IsRegular() {
		return "(no program)"
	}
	d := run(nil, "", program)
	if d.code != 0 {
		return fmt.Sprintf("(exit %d)", d.code)
	}
	return strings.TrimSpace(d.out)
}

// -- the two sides ---------------------------------------------------------------------------------------------

// referee is plain Cargo on the commit. It returns what was written, by workspace.
//
// Match RR-02 on the reference side: one checkout and one intermediate
// directory for the repository. Only final outputs are per workspace.
func (l *lab) referee(sha string) map[string]units {
	started, out := time.Now(), map[string]units{}
	ref := l.ref
	trace := l.traceEnv("cargo")
	var commandSeconds float64
	if _, err := os.Stat(ref); err != nil {
		must(l.env(trace...), "", "git", "clone", "-q", l.repo, ref)
	}
	must(l.env(trace...), ref, "git", "fetch", "-q", "--tags", "origin")
	must(l.env(trace...), ref, "git", "checkout", "-q", "--detach", sha)
	gitSeconds := time.Since(started).Seconds()
	shared := l.refBuild()
	prior := snap(shared)
	for _, space := range l.spaces {
		target := filepath.Join(l.refTarget, space.ID)
		before := snap(target)
		env := l.env(append(trace, "CARGO_TARGET_DIR", target, "CARGO_BUILD_BUILD_DIR", shared)...)
		for _, stage := range space.all {
			for _, cmd := range stage {
				begin := time.Now()
				d := shell(env, filepath.Join(ref, space.Dir), cmd)
				commandSeconds += time.Since(begin).Seconds()
				if d.code != 0 {
					panic(labBroke{fmt.Sprintf("the referee's own step failed: %s\n%s%s", cmd, tail(d.out, 3000), tail(d.err, 3000))})
				}
			}
		}
		out[space.ID] = wrote(before, snap(target))
	}
	out[sharedUnits] = wrote(prior, snap(shared))
	elapsed := time.Since(started).Seconds()
	l.refS += elapsed
	if l.timing {
		w := l.record("cargo", started, elapsed)
		w.ReferenceGitWallMillis = milliseconds(gitSeconds)
		w.ReferenceCommandMillis = milliseconds(commandSeconds)
	}
	return out
}

func (l *lab) jobNames() map[string]bool {
	out := map[string]bool{}
	found, _ := filepath.Glob(filepath.Join(l.home, "jobs", "*", "result.json"))
	for _, path := range found {
		out[filepath.Base(filepath.Dir(path))] = true
	}
	return out
}

func (l *lab) lane(name, pattern string) []string {
	found, _ := filepath.Glob(filepath.Join(l.home, "state", name, pattern))
	return found
}

// services starts or stops the gate service and the broker (resident seeds only).
func (l *lab) services(up bool) {
	alive := func(name string) string { return filepath.Join(l.home, "state", name+".alive") }
	if up {
		l.held = l.flavour + fmt.Sprint(l.noise)
		for _, name := range []string{"serve", "broker"} {
			c := exec.Command(l.gate, name)
			c.Env, c.Dir = l.genv(), l.dir
			if err := c.Start(); err != nil {
				panic(labBroke{"could not start gate " + name + ": " + err.Error()})
			}
			l.procs = append(l.procs, c)
		}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			_, err1 := os.Stat(alive("gate"))
			_, err2 := os.Stat(alive("broker"))
			if err1 == nil && err2 == nil {
				return
			}
		}
		return
	}
	for _, proc := range l.procs {
		if proc.Process.Signal(syscall.SIGTERM) != nil { // Windows has no such signal
			_ = proc.Process.Kill()
		}
	}
	for _, proc := range l.procs {
		ended := make(chan struct{})
		go func() { _ = proc.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			_ = proc.Process.Kill()
		}
	}
	l.procs = nil
	// jobs in hand finish in their own runners
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && len(l.lane("running", "*.json"))+len(l.lane("testing", "*.json")) > 0; {
		time.Sleep(200 * time.Millisecond)
	}
	_ = os.Remove(alive("gate"))
	_ = os.Remove(alive("broker"))
}

func replyOf(d done) map[string]any {
	reply := map[string]any{}
	if i := strings.Index(d.out, "{"); i >= 0 {
		_ = json.Unmarshal([]byte(d.out[i:]), &reply)
	}
	return reply
}

func jobsIn(reply map[string]any) (ids []string) {
	jobs, _ := reply["jobs"].([]any)
	for _, j := range jobs {
		if m, ok := j.(map[string]any); ok {
			if id, _ := m["job"].(string); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// submit is a request to the resident gate: the reply, without waiting for its jobs.
func (l *lab) submit(sha, to, workspace string) (done, map[string]any) {
	args := []string{l.gate, "run", l.repo, "--to", to, "--commit", sha, "--json"}
	if workspace != "" {
		args = append(args, "--workspace", workspace)
	}
	start := time.Now()
	d := run(l.genv(), "", args...)
	reply := replyOf(d)
	l.submitted(start, reply)
	return d, reply
}

func (l *lab) result(job string, seconds int) map[string]any {
	path := filepath.Join(l.home, "jobs", job, "result.json")
	for deadline := time.Now().Add(time.Duration(seconds) * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if raw, err := os.ReadFile(path); err == nil && len(l.lane("running", job+".json"))+len(l.lane("testing", job+".json")) == 0 {
			var res map[string]any
			if json.Unmarshal(raw, &res) == nil {
				return res
			}
		}
	}
	return map[string]any{"status": fmt.Sprintf("no result after %d s", seconds), "workspace": "?", "job": job}
}

const sharedUnits = "cargo-build"

func (l *lab) refBuild() string { return filepath.Join(l.dir, "ref-build") }
func (l *lab) gateBuild() string {
	if l.sharedBuild == "" {
		panic(labBroke{"shared intermediate directory was not queried"})
	}
	return l.sharedBuild
}
func (l *lab) snapTargets() map[string]map[string]stamp {
	out := map[string]map[string]stamp{sharedUnits: snap(l.gateBuild())}
	for ws, target := range l.targets {
		out[ws] = snap(target)
	}
	return out
}

// ask is one request of the gate for the commit, and everything it started, to the end.
func (l *lab) ask(sha string) answer {
	since, started, before := l.mark(), time.Now(), l.snapTargets()
	var d done
	var reply map[string]any
	var jobs []map[string]any
	if l.resident {
		if l.held != l.flavour+fmt.Sprint(l.noise) { // the services hold the environment they were started in
			l.services(false)
			l.services(true)
		}
		d, reply = l.submit(sha, "package", "")
		for _, id := range jobsIn(reply) {
			jobs = append(jobs, l.result(id, 900))
		}
	} else {
		known := l.jobNames()
		start := time.Now()
		d = run(l.genv(), "", l.gate, "ci", l.repo, "--to", "package", "--commit", sha, "--json")
		reply = replyOf(d)
		l.submitted(start, reply)
		var fresh []string
		for name := range l.jobNames() {
			if !known[name] {
				fresh = append(fresh, name)
			}
		}
		sort.Strings(fresh)
		for _, name := range fresh {
			var res map[string]any
			raw, _ := os.ReadFile(filepath.Join(l.home, "jobs", name, "result.json"))
			if json.Unmarshal(raw, &res) == nil {
				jobs = append(jobs, res)
			}
		}
	}
	return l.seen(d, reply, jobs, before, since, started)
}

func str(m map[string]any, key string) string { s, _ := m[key].(string); return s }

func stepsOf(job map[string]any) (out []map[string]any) {
	steps, _ := job["steps"].([]any)
	for _, s := range steps {
		if m, ok := s.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (l *lab) seen(d done, reply map[string]any, jobs []map[string]any, before map[string]map[string]stamp, since int64, started time.Time) answer {
	seconds := time.Since(started).Seconds()
	l.gateS += seconds
	if l.timing {
		side := "gate"
		if l.repeating {
			side = "repeat"
		}
		w := l.record(side, started, seconds)
		w.Requests, l.pending = l.pending, nil
		w.HarnessWaitMillis, l.wait = milliseconds(l.wait.Seconds()), 0
		if l.interrupted != nil {
			jobsForTiming := l.interrupted
			l.interrupted = nil
			w.jobs(l.home, jobsForTiming)
		} else {
			w.jobs(l.home, jobs)
		}
	}
	if classA, ok := reply["class_a"].(map[string]any); ok {
		s, _ := classA["seconds"].(float64)
		l.classS += s
	}
	for _, job := range jobs {
		began, _ := job["started"].(float64)
		ended, _ := job["ended"].(float64)
		if began > 0 && ended > began {
			l.jobS += ended - began
		}
		for _, step := range stepsOf(job) {
			s, _ := step["seconds"].(float64)
			l.stepS += s
		}
		if target := str(job, "target"); target != "" {
			l.targets[str(job, "workspace")] = target
		}
		if budget, ok := job["budget"].(map[string]any); ok {
			if b, _ := budget["budget"].(float64); int(b) > l.budget {
				l.budget = int(b)
			}
		}
	}
	after := l.snapTargets()
	got := answer{code: d.code, reply: reply, jobs: jobs, wrote: map[string]units{}, seconds: seconds,
		out: tail(d.out, 3000) + tail(d.err, 3000)}
	for ws, files := range after {
		got.wrote[ws] = wrote(before[ws], files)
	}
	got.starts, got.most = l.compiles(since)
	twice := map[compile]bool{}
	for _, start := range got.starts {
		if !strings.HasPrefix(start.crate, "vend_") {
			continue
		}
		key := compile{start.crate, start.kind, "", start.unit}
		if twice[key] {
			l.found("compiled-twice", "a registry crate was compiled twice in one request: %v", key)
		} else if start.unit != "-" {
			// A registry unit still in Cargo's shared directory should be
			// reused even when trim removed an entire workspace's outputs.
			for rel := range before[sharedUnits] {
				if strings.HasPrefix(filepath.Base(rel), "lib"+start.crate+start.unit+".") {
					l.found("compiled-what-was-there", "%v was compiled despite being in the shared build directory", key)
					break
				}
			}
		}
		twice[key] = true
	}
	if got.most > l.peak {
		l.peak = got.most
	}
	got.ok = d.code == 0 && (str(reply, "status") == "pass" || str(reply, "status") == "queued")
	for _, job := range jobs { // what each workspace last handed on
		for _, step := range stepsOf(job) {
			if folder := str(step, "artifacts"); folder != "" && (str(step, "status") == "pass" || str(step, "status") == "cached") {
				l.packages[str(job, "workspace")] = filepath.Join(folder, "package")
			}
		}
		got.ok = got.ok && str(job, "status") == "pass"
	}
	got.peak = append([]string{}, l.atPeak...)
	return got
}

// alive is the compiles the shim saw start and not end, whose process is still there.
func (l *lab) alive(since int64) (left []string) {
	open, order := map[string]string{}, []string{}
	for _, line := range l.logLines(since) {
		part := strings.Fields(line)
		if len(part) >= 4 && part[0] == "S" {
			open[part[1]] = part[3]
			order = append(order, part[1])
		} else if len(part) >= 2 && part[0] == "E" {
			delete(open, part[1])
		}
	}
	for _, pid := range order {
		if crate, still := open[pid]; still && there(pid) {
			left = append(left, fmt.Sprintf("%s (pid %s)", crate, pid))
			delete(open, pid)
		}
	}
	return left
}

// why is the gate's own words for a request that did not pass.
func why(got answer) string {
	var said []string
	for _, job := range got.jobs {
		for _, step := range stepsOf(job) {
			if str(step, "status") == "fail" {
				said = append(said, fmt.Sprintf("%s %s: %s %s", str(job, "workspace"), str(step, "name"), str(step, "reason"), tail(str(step, "tail"), 600)))
			}
		}
		if reason := str(job, "reason"); reason != "" {
			said = append(said, str(job, "workspace")+": "+reason)
		}
	}
	if klass, ok := got.reply["class_a"].(map[string]any); ok && str(klass, "status") != "pass" {
		checks, _ := klass["checks"].([]any)
		for _, c := range checks {
			if check, ok := c.(map[string]any); ok && str(check, "status") != "pass" && str(check, "status") != "cached" {
				said = append(said, fmt.Sprintf("check %s: %s", str(check, "id"), tail(str(check, "tail"), 300)))
			}
		}
	}
	if len(said) == 0 {
		return fmt.Sprintf("status %q, exit %d: %s", str(got.reply, "status"), got.code, tail(got.out, 600))
	}
	return strings.Join(said, "; ")
}

func ranIn(got answer) (out []string) {
	for _, job := range got.jobs {
		for _, step := range stepsOf(job) {
			if str(step, "status") == "pass" {
				out = append(out, str(job, "workspace")+" "+str(step, "name"))
			}
		}
	}
	return out
}

func crates(starts []compile, lane string) []string {
	seen := map[string]bool{}
	for _, s := range starts {
		if lane == "" || s.lane == lane {
			seen[s.crate] = true
		}
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// -- judging ---------------------------------------------------------------------------------------------------

func merge(a, b map[string]units, keys map[string]units) map[string]units {
	out := map[string]units{}
	for ws := range keys {
		out[ws] = union(a[ws], b[ws])
	}
	return out
}

func (l *lab) judge(sha string, want map[string]units, got answer, programs, quiet bool) bool {
	if quiet && got.ok {
		if ran := ranIn(got); len(ran) > 0 {
			l.found("reran-unchanged", "nothing any step reads changed, and these ran again: %v", ran)
		}
	}
	if !got.ok {
		l.found("gate-failed", "%s", why(got))
		again := l.ask(sha)
		if !again.ok {
			l.found("gate-failed-twice", "%s", why(again))
			return false
		}
		again.wrote = merge(got.wrote, again.wrote, again.wrote)
		again.starts = append(append([]compile{}, got.starts...), again.starts...)
		got = again
	}
	l.compare(want, got.wrote)
	l.common(got)
	if programs {
		l.programs(got)
	}
	return true
}

// Compare shared intermediates once and each workspace's private outputs separately.
func (l *lab) compare(want, ours map[string]units) {
	var spaces []string
	for ws := range want {
		spaces = append(spaces, ws)
	}
	sort.Strings(spaces)
	for _, ws := range spaces {
		extra, missing := units{}, units{}
		for u := range ours[ws] {
			if !want[ws][u] {
				extra[u] = true
			}
		}
		for u := range want[ws] {
			if !ours[ws][u] {
				missing[u] = true
			}
		}
		if len(extra) > 0 {
			l.found("extra-compile", "%s: the gate had these written and plain Cargo did not: %v", ws, extra.list())
		}
		if len(missing) > 0 {
			l.found("stale-kept", "%s: plain Cargo wrote these and the gate did not: %v", ws, missing.list())
		}
	}
}

func (l *lab) common(got answer) {
	if inTests := crates(got.starts, "test"); len(inTests) > 0 {
		l.found("compile-in-test-lane", "compiled while the tests ran: %v", inTests)
	}
	if l.budget > 0 && got.most > l.budget {
		l.found("over-allowance", "%d compiles at once on a budget of %d: %v", got.most, l.budget, got.peak)
	}
}

func program(ws string) string {
	if ws == "app" {
		return "app"
	}
	return "t_bin"
}

// programs holds that every program the gate holds or hands on prints what the referee's prints.
func (l *lab) programs(got answer) {
	for _, space := range l.spaces {
		ws, name := space.ID, program(space.ID)
		if l.targets[ws] == "" {
			continue
		}
		right := printed(filepath.Join(l.refTarget, ws, "release", name))
		if held := printed(filepath.Join(l.targets[ws], "release", name)); held != right {
			l.found("wrong-program", "%s: the gate answered pass and its build folder's %s prints %s; the commit's prints %s", ws, name, held, right)
		}
		// Answered from what is stored, or built just now: either way this is what the gate hands on.
		handedOn := false
		cached, _ := got.reply["cached"].([]any)
		for _, c := range cached {
			handedOn = handedOn || c == ws
		}
		for _, job := range got.jobs {
			handedOn = handedOn || str(job, "workspace") == ws
		}
		if folder := l.packages[ws]; folder != "" && handedOn {
			said := "(no weight.txt)"
			if raw, err := os.ReadFile(filepath.Join(folder, "weight.txt")); err == nil {
				said = strings.TrimSpace(string(raw))
			}
			if handed := printed(filepath.Join(folder, name)); handed != right || said != right {
				l.found("wrong-program", "%s: the package handed on prints %s and says %s; the commit's prints %s", ws, handed, said, right)
			}
		}
	}
}

// again is the same request again: nothing runs, nothing is written.
func (l *lab) again(sha string) answer {
	// Plain Cargo is not asked twice, so the repeat's seconds are kept apart from the gate's: the side by side
	// compares one request with one build.
	gateS, stepS, jobS, classS := l.gateS, l.stepS, l.jobS, l.classS
	l.repeating = true
	got := l.ask(sha)
	l.repeating = false
	l.repeatS += l.gateS - gateS
	l.gateS, l.stepS, l.jobS, l.classS = gateS, stepS, jobS, classS
	if !got.ok {
		l.found("repeat-failed", "%s", why(got))
	} else if len(got.jobs) > 0 || len(jobsIn(got.reply)) > 0 {
		ran := fmt.Sprint(ranIn(got))
		if len(ranIn(got)) == 0 {
			ran = fmt.Sprint(jobsIn(got.reply))
		}
		l.found("reran-unchanged", "the same request again ran: %s", ran)
	}
	if len(got.starts) > 0 {
		l.found("extra-compile", "the same request again compiled: %v", crates(got.starts, ""))
		return got
	}
	for ws, w := range got.wrote {
		if len(w) > 0 {
			l.found("wrote-on-repeat", "the same request again wrote in %s: %v", ws, w.list())
		}
	}
	return got
}

// both is the referee, then the gate, then the gate again. quiet: nothing a step reads has changed, so no step may
// run at all.
func (l *lab) both(sha string, quiet bool) answer {
	want := l.referee(sha)
	got := l.ask(sha)
	if l.judge(sha, want, got, true, quiet) {
		l.again(sha)
	}
	return got
}

// -- one seed, and all of them ------------------------------------------------------------------------------------

var events = []struct {
	name   string
	weight int
}{{"edit", 6}, {"docs", 2}, {"empty", 1}, {"tag", 1}, {"back", 2}, {"stray", 2}, {"lost", 1}, {"damaged", 1}, {"flavour", 1}, {"noise", 1},
	{"class_a", 1}, {"swap", 1}, {"feature", 1}, {"queue", 2}, {"cancel", 2}, {"kill", 1}, {"cargo_damage", 1}, {"trim", 1}, {"cold", 2}, {"late", 2}}

func (l *lab) run() (broke string) {
	defer func() {
		if l.procs != nil {
			l.services(false)
		}
		if r := recover(); r != nil {
			b, isBroke := r.(labBroke)
			if !isBroke {
				panic(r)
			}
			broke = fmt.Sprintf("seed %d at step %d (%s): %s", l.seed, l.step, l.what, b.why)
		}
	}()
	l.setup()
	shape := map[bool]string{true: "two workspaces", false: "one workspace"}[l.world.two]
	watches := map[bool]string{true: "a build script watches a local stamp", false: "no stamp crate"}[l.world.watchesStamp]
	fmt.Printf("seed %d: %d crates, %s, %s, %s\n", l.seed, len(l.world.crates), shape, watches,
		map[bool]string{true: "resident services", false: "one process per request"}[l.resident])
	l.step, l.what = 0, "the first build"
	l.both(l.last(), false)
	if l.budget >= 2 && l.peak < 2 {
		l.found("needless-serial", "a first build of %d crates never had two compiles at once on a budget of %d", len(l.world.crates), l.budget)
	}
	var names []string
	for _, e := range events {
		for i := 0; i < e.weight; i++ {
			if l.only == "" || l.only == e.name {
				names = append(names, e.name)
			}
		}
	}
	for l.step = 1; l.step <= l.count; l.step++ {
		before, gateS, refS := len(l.findings), l.gateS, l.refS
		l.event(pick(l.rng, names))
		note := ""
		if n := len(l.findings) - before; n > 0 {
			note = fmt.Sprintf("   <-- %d finding(s)", n)
		}
		what := l.what
		if len(what) > 70 {
			what = what[:70]
		}
		fmt.Printf("  %2d %-70s gate %5.1f s  plain %5.1f s%s\n", l.step, what, l.gateS-gateS, l.refS-refS, note)
		for _, f := range l.findings[before:] {
			if f.Kind == "gate-failed-twice" {
				fmt.Println("  the gate failed twice on one request: this seed stops here")
				return ""
			}
		}
	}
	return ""
}

func main() {
	gate := flag.String("gate", "", "the gate binary (required)")
	standard := flag.String("standard", "", "path to gate-standard (default: beside the gate)")
	seed := flag.Int64("seed", -1, "one seed")
	seeds := flag.String("seeds", "1-3", "a range of seeds, A-B")
	count := flag.Int("events", 10, "events for each seed")
	only := flag.String("event", "", "only this event, every step")
	work := flag.String("work", "", "the folder to work in")
	keep := flag.Bool("keep", false, "keep each seed's folder")
	report := flag.String("report", "", "write the findings to this file")
	flag.Parse()
	src, _ := os.Getwd()
	if *gate == "" {
		fmt.Fprintln(os.Stderr, "usage: go run ./lab --gate <gate binary> [--seed N | --seeds A-B] [--events K] [--event NAME] [--work DIR] [--keep] [--report FILE]")
		os.Exit(2)
	}
	if *standard == "" {
		*standard = filepath.Join(filepath.Dir(*gate), "gate-standard"+exe)
	}
	first, last, _ := strings.Cut(*seeds, "-")
	from, _ := strconv.ParseInt(first, 10, 64)
	to, err := strconv.ParseInt(last, 10, 64)
	if err != nil {
		to = from
	}
	if *seed >= 0 {
		from, to = *seed, *seed
	}
	if *work == "" {
		*work, _ = os.MkdirTemp("", "gate-lab-")
	}
	*work, _ = filepath.Abs(*work)
	var findings []finding
	var broke []string
	var table []map[string]any
	var timings []*window
	for s := from; s <= to; s++ {
		l := newLab(s, *gate, *work, src, *count, *only)
		l.standard = *standard
		l.timing = *report != ""
		if b := l.run(); b != "" {
			broke = append(broke, b)
			fmt.Println("  THE LAB BROKE: " + b)
		}
		if l.timing {
			if err := l.finishTiming(); err != nil {
				fmt.Println("timing:", err)
				broke = append(broke, err.Error())
			}
			timings = append(timings, l.timings...)
		}
		findings = append(findings, l.findings...)
		table = append(table, map[string]any{"seed": s, "findings": len(l.findings), "most_at_once": l.peak, "budget": l.budget,
			"gate_seconds": l.gateS, "plain_seconds": l.refS, "step_seconds": l.stepS, "job_seconds": l.jobS,
			"class_a_seconds": l.classS, "repeat_seconds": l.repeatS})
		if !*keep && len(l.findings) == 0 {
			_ = os.RemoveAll(l.dir)
		}
	}
	kinds := map[string]int{}
	for _, f := range findings {
		kinds[f.Kind]++
	}
	fmt.Printf("\nseeds %d, findings %d\n", to-from+1, len(findings))
	var names []string
	for k := range kinds {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Printf("  %-24s %d\n", k, kinds[k])
	}
	for _, row := range table {
		// Where the gate's time went: Class A (plain Cargo runs none), in its jobs' steps (the commands plain Cargo
		// also runs), in its jobs around the steps (the copy of the commit, keys, records); the rest is the request
		// and the queue. Jobs that run at once each count their own seconds, so the parts can add to more than the
		// whole. The repeat (the same request again, which must run nothing) is not in the gate's seconds.
		fmt.Printf("  seed %-5d findings %-3d most compiles at once %d of %d   gate %.0f s   plain Cargo %.0f s   (gate: Class A %.0f s, in steps %.0f s, in jobs %.0f s; repeats %.0f s)\n",
			row["seed"], row["findings"], row["most_at_once"], row["budget"], row["gate_seconds"], row["plain_seconds"],
			row["class_a_seconds"], row["step_seconds"], row["job_seconds"], row["repeat_seconds"])
	}
	for _, f := range findings {
		fmt.Printf("seed %d step %d [%s] %s: %s\n", f.Seed, f.Step, f.Event, f.Kind, f.Detail)
	}
	if *report != "" {
		raw, err := json.MarshalIndent(map[string]any{"seeds": table, "findings": findings, "broke": broke, "windows": timings, "os": runtime.GOOS, "commit": os.Getenv("GITHUB_SHA")}, "", " ")
		if err == nil {
			err = os.WriteFile(*report, raw, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "lab report:", err)
			os.Exit(2)
		}
	}
	if len(broke) > 0 {
		os.Exit(2)
	}
	if len(findings) > 0 {
		os.Exit(1)
	}
}
