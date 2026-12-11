// Command bench is a fair race: the same commit, the same commands, under plain Cargo and through the gate, on the
// qualification app (qualapp.go).
//
//	go run ./bench --gate /path/to/gate [--work DIR] [--sides plain,budget,ci,resident]
//
// Run from the gate's src folder.
//
// Sides
//
//	plain     an ordinary checkout moved to the commit with git, then the checks and every step, one workspace
//	          after the other, Cargo with all the machine's cores. What a person or a CI script does.
//	budget    the same with Cargo held to the gate's budget of compiles (CARGO_BUILD_JOBS), to tell the cost of
//	          the 80% rule (D41) from the cost of the gate.
//	ci        `gate ci`: one process, no services.
//	alone     `gate ci`, with the first build asked one workspace at a time. Only the cold request differs from
//	          ci: it shows what a repository's first build would cost if it went alone (not built into the gate:
//	          DECISIONS.md, "The branch qualification/claude").
//	resident  `gate run`, then `gate wait`, with the two services running.
//
// Each side keeps its own build folders from one request to the next, as it would in use. Nothing is timed but the
// commands themselves.
//
// The sides take each request in turn, and the side that goes first moves on by one with each request. (Until 11
// December 2026 one side did all nine requests, then the next: on a shared machine a slow stretch then fell on
// one side. --blocks runs it that way still.)
//
// Requests, in order
//
//	cold      the first build
//	again     the same commit again
//	docs      a commit that changes only a file no workspace reads
//	leaf      an edit to the program's own source (little to rebuild)
//	root      an edit to the library everything uses (both workspaces rebuild)
//	tools     an edit in the second workspace only
//	front     an edit to the frontend's source in the third (its setup step runs)
//	both      an edit in each of the first two workspaces
//	second    a second app with the same dependencies, built for the first time on this machine (its own
//	          repository, its own build folders)
//
// It fails only if the gate does not pass a request plain Cargo passes; the times are printed. Ported from
// bench/bench.py on 11 December 2026.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math"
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

var (
	requests = []string{"cold", "again", "docs", "leaf", "root", "tools", "front", "both", "second"}
	// What a caller's shell may hold that must not change a build.
	clean = map[string]bool{"RUSTFLAGS": true, "RUSTDOCFLAGS": true, "RUSTC_WRAPPER": true, "RUSTC": true, "CARGO_TARGET_DIR": true,
		"CARGO_BUILD_JOBS": true, "CARGO_INCREMENTAL": true, "CARGO_ENCODED_RUSTFLAGS": true, "MAKEFLAGS": true, "CARGO_MAKEFLAGS": true,
		"GATE_HOME": true, "RUSTC_WORKSPACE_WRAPPER": true, "CLIPPY_ARGS": true}
	own      = regexp.MustCompile(`(const OWN: u64 = )(\d+);`)
	exe      = map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"]
	isFresh  = regexp.MustCompile(`(?m)^\s+Fresh \S+ v`)
	compiled = regexp.MustCompile(`(?m)^\s+(?:Compiling|Checking) (\S+) v\S+\r?$`) // no path: from a registry
	isDirty  = regexp.MustCompile(`(?m)^\s+Dirty (.+?)\r?$`)
)

type done struct {
	code     int
	out, err string
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func stop(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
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
		stop("failed: %v (in %s)\n%s%s", cmd, cwd, tail(d.out, 4000), tail(d.err, 4000))
	}
	return d.out
}

// shell runs a command as a shell reads it, as a step list's commands are run.
func shell(env []string, cwd, cmd string) {
	if runtime.GOOS == "windows" {
		must(env, cwd, "cmd", "/c", cmd)
	} else {
		must(env, cwd, "sh", "-c", cmd)
	}
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

type job struct {
	Name      string      `json:"job"`
	Workspace string      `json:"workspace"`
	Status    string      `json:"status"`
	QueuedAt  float64     `json:"queued_at"`
	StartedAt float64     `json:"started_at"`
	EndedAt   float64     `json:"ended_at"`
	Steps     [][3]any    `json:"steps"`
	Failed    [][2]string `json:"failed,omitempty"`
	seconds   float64
}

// answer is one request on one side: the seconds it took, the seconds inside the steps, and where the time went.
type answer struct {
	Seconds float64   `json:"seconds"`
	Steps   float64   `json:"steps"`
	Jobs    []job     `json:"jobs,omitempty"`
	Phases  []float64 `json:"phases,omitempty"`
}

type bench struct {
	gate, work, repo, second, standard, breach, toolchain string
	weight, budget                                        int
	onePass, blocks                                       bool
	steps                                                 stepList
	shas                                                  map[string]string
	procs                                                 []*exec.Cmd
}

func (b *bench) env(more ...string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if name == "" || clean[upper] || strings.HasPrefix(upper, "CARGO_PROFILE_") {
			continue
		}
		if runtime.GOOS == "windows" {
			name = upper
		}
		env[name] = value
	}
	// An empty RUSTC_WRAPPER is Cargo's own way to say "no wrapper", over its config: on a machine where
	// `gate standin block` wrote one into ~/.cargo/config.toml, plain Cargo here is still plain (the Dell, 11
	// December).
	for k, v := range map[string]string{"RUSTC_WRAPPER": "", "CARGO_NET_OFFLINE": "true", "GIT_AUTHOR_NAME": "bench",
		"GIT_AUTHOR_EMAIL": "bench@example.invalid", "GIT_COMMITTER_NAME": "bench", "GIT_COMMITTER_EMAIL": "bench@example.invalid", "GIT_CONFIG_NOSYSTEM": "1"} {
		env[k] = v
	}
	for i := 0; i+1 < len(more); i += 2 {
		if more[i+1] == "\x00" {
			delete(env, more[i])
		} else {
			env[more[i]] = more[i+1]
		}
	}
	var out []string
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// -- the app and its commits -----------------------------------------------------------------------------------

func (b *bench) edit(rel string, change func(string) string) {
	path := filepath.Join(b.repo, filepath.FromSlash(rel))
	raw, err := os.ReadFile(path)
	if err != nil {
		stop("%v", err)
	}
	text := change(string(raw))
	if text == string(raw) {
		stop("nothing to change in %s", rel)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		stop("%v", err)
	}
}

// bump changes a source file: its own number goes up by one.
func (b *bench) bump(rel string) {
	b.edit(rel, func(text string) string {
		at := own.FindStringSubmatchIndex(text)
		if at == nil {
			return text
		}
		n, _ := strconv.Atoi(text[at[4]:at[5]])
		return text[:at[4]] + strconv.Itoa(n+1) + text[at[5]:]
	})
}

func (b *bench) commit(name string) {
	must(b.env(), b.repo, "git", "add", "-A")
	must(b.env(), b.repo, "git", "commit", "-q", "--allow-empty", "-m", name)
	b.shas[name] = strings.TrimSpace(must(nil, b.repo, "git", "rev-parse", "HEAD"))
}

// floor says whether the standard's check (src/standard, built as gate-standard) is the machine's floor (Rev 5,
// F3): the gate runs it as floor.json pins it, and the step list only names it. A breach takes the check out,
// which a floor would refuse, so a breach runs with none.
func (b *bench) floor() bool { return b.breach == "" }

// broken has the app break the one rule asked for, and writes its step list.
func (b *bench) broken() {
	if b.breach != "" { // the standard's own check would refuse the commit: what breaking a rule costs is what is measured
		b.steps.Checks = b.steps.Checks[1:]
	}
	switch b.breach {
	case "reads-all": // every workspace and check reads the whole repository
		for i := range b.steps.Checks {
			b.steps.Checks[i].Reads = []string{"."}
		}
		for i := range b.steps.Workspaces {
			b.steps.Workspaces[i].Reads = []string{"."}
		}
	case "setup-unread": // the frontend's build declares nothing it reads
		for i := range b.steps.Workspaces {
			for j := range b.steps.Workspaces[i].Setup {
				b.steps.Workspaces[i].Setup[j].Reads = nil
			}
		}
	case "own-profile": // the second workspace keeps a release profile of its own
		b.edit("tools/Cargo.toml", func(text string) string { return text + "\n[profile.release]\ncodegen-units = 4\n" })
	}
	if err := writeSteps(b.repo, b.steps); err != nil {
		stop("%v", err)
	}
}

func (b *bench) make() {
	if b.toolchain == "" {
		said := strings.Fields(must(nil, "", "rustc", "-V"))
		if len(said) < 2 {
			stop("rustc -V: %v", said)
		}
		b.toolchain = said[1]
	}
	if err := writeApp(b.repo, b.weight, b.toolchain); err != nil {
		stop("%v", err)
	}
	b.broken()
	// Resolve, fetch and format. Needs the network.
	for _, ws := range []string{"app", "tools", "desk/src-tauri"} {
		for _, cmd := range [][]string{{"cargo", "generate-lockfile"}, {"cargo", "fetch", "--locked"}, {"cargo", "fmt", "--all"}} {
			must(b.env("CARGO_NET_OFFLINE", "\x00"), filepath.Join(b.repo, filepath.FromSlash(ws)), cmd...)
		}
	}
	must(nil, "", "git", "init", "-q", "-b", "main", b.repo)
	must(nil, b.repo, "git", "config", "core.autocrlf", "false")
	b.commit("cold")
	b.shas["again"] = b.shas["cold"]
	b.edit("docs/README.md", func(text string) string { return text + "More words.\n" })
	b.commit("docs")
	b.bump("app/crates/cli/src/main.rs")
	b.commit("leaf")
	b.bump("app/crates/core/src/lib.rs")
	b.commit("root")
	b.bump("tools/tool/src/main.rs")
	b.commit("tools")
	b.edit("desk/web/index.src", func(text string) string { return text + "and a panel\n" })
	b.commit("front")
	b.bump("app/crates/cli/src/main.rs")
	b.bump("tools/tool/src/main.rs")
	b.commit("both")
	b.shas["second"] = b.shas["both"]
	b.second = filepath.Join(b.work, "second", "qual-two") // another repository: the same commit, somewhere else
	must(b.env(), "", "git", "clone", "-q", b.repo, b.second)
}

// -- plain Cargo -----------------------------------------------------------------------------------------------

func (b *bench) plain(side, sha string, jobs int, second bool) answer {
	two := map[bool]string{true: "-two", false: ""}[second]
	ref := filepath.Join(b.work, side, "checkout"+two)
	if _, err := os.Stat(ref); err != nil { // getting the repository is not part of any request
		must(b.env(), "", "git", "clone", "-q", map[bool]string{true: b.second, false: b.repo}[second], ref)
	}
	var more []string
	if jobs > 0 {
		more = []string{"CARGO_BUILD_JOBS", strconv.Itoa(jobs)}
	}
	started, work := now(), 0.0
	must(b.env(), ref, "git", "fetch", "-q", "origin")
	must(b.env(), ref, "git", "checkout", "-q", "--detach", sha)
	for _, c := range b.steps.Checks {
		if c.Standard {
			must(b.env(more...), ref, b.standard)
		} else {
			shell(b.env(more...), filepath.Join(ref, c.Dir), c.Cmd)
		}
	}
	for _, s := range b.steps.Workspaces {
		with := append([]string{"CARGO_TARGET_DIR", filepath.Join(b.work, side, "target"+two, s.ID)}, more...)
		if b.onePass { // plain Cargo lints in the same pass too: the same work on both sides
			with = append(with, "RUSTC_WORKSPACE_WRAPPER", "clippy-driver", "CLIPPY_ARGS", "-Dwarnings__CLIPPY_HACKERY__")
		}
		env := b.env(with...)
		var cmds []string
		for _, st := range s.Setup {
			if st.here() {
				cmds = append(cmds, st.Cmd)
			}
		}
		cmds = append(append(cmds, s.B...), s.Build...)
		for _, st := range s.Package {
			if st.here() {
				cmds = append(cmds, st.Cmd)
			}
		}
		for _, cmd := range append(cmds, s.Tests...) {
			at := now()
			shell(env, filepath.Join(ref, s.Dir), cmd)
			work += now() - at
		}
	}
	return answer{Seconds: now() - started, Steps: work}
}

// -- the gate --------------------------------------------------------------------------------------------------

func (b *bench) home(side string) string {
	home := filepath.Join(b.work, side, "home")
	if _, err := os.Stat(home); err != nil {
		if err := os.MkdirAll(home, 0o755); err != nil { // the steps are each repository's own gate.json
			stop("%v", err)
		}
		if b.floor() {
			raw, err := os.ReadFile(b.standard)
			if err != nil {
				stop("the standard's check: %v", err)
			}
			sum := sha256.Sum256(raw)
			pin, _ := json.Marshal(map[string]any{"cmd": []string{b.standard}, "sha256": []string{hex.EncodeToString(sum[:])}})
			if err := os.WriteFile(filepath.Join(home, "floor.json"), pin, 0o644); err != nil {
				stop("%v", err)
			}
		}
		must(b.env("GATE_HOME", home), "", b.gate, "standin", "install")
	}
	return home
}

func (b *bench) jobNames(home string) map[string]bool {
	out := map[string]bool{}
	found, _ := filepath.Glob(filepath.Join(home, "jobs", "*", "result.json"))
	for _, path := range found {
		out[filepath.Base(filepath.Dir(path))] = true
	}
	return out
}

func (b *bench) jobsOf(home string, names []string) (out []job) {
	sort.Strings(names)
	for _, name := range names {
		var res struct {
			Workspace, Status, Reason string
			Started, Ended            float64
			Budget                    struct{ Budget int }
			Steps                     []struct {
				Name, Status, Tail, Reason string
				Seconds                    float64
			}
		}
		res.Status = "no result"
		if raw, err := os.ReadFile(filepath.Join(home, "jobs", name, "result.json")); err == nil {
			_ = json.Unmarshal(raw, &res)
		}
		b.budget = max(b.budget, res.Budget.Budget)
		stamp, _ := strconv.ParseFloat(strings.SplitN(name, "-", 2)[0], 64)
		j := job{Name: name, Workspace: res.Workspace, Status: res.Status, QueuedAt: stamp / 1e9, StartedAt: res.Started, EndedAt: res.Ended}
		for _, s := range res.Steps {
			j.Steps = append(j.Steps, [3]any{s.Name, s.Status, s.Seconds})
			j.seconds += s.Seconds
			if s.Status == "fail" {
				j.Failed = append(j.Failed, [2]string{s.Name, s.Tail + s.Reason})
			}
		}
		if res.Reason != "" {
			j.Failed = append(j.Failed, [2]string{"job", res.Reason})
		}
		out = append(out, j)
	}
	return out
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

func (b *bench) summed(d done, started float64, jobs []job) answer {
	ok := d.code == 0
	for _, j := range jobs {
		ok = ok && j.Status == "pass"
	}
	if !ok {
		var why []string
		for _, j := range jobs {
			for _, f := range j.Failed {
				why = append(why, fmt.Sprintf("  %s %s: %s", j.Workspace, f[0], f[1]))
			}
		}
		stop("the gate did not pass a request plain Cargo passes:\n%s\n%s%s", strings.Join(why, "\n"), tail(d.out, 1500), tail(d.err, 1500))
	}
	ended := now()
	got := answer{Seconds: ended - started, Jobs: jobs}
	if len(jobs) > 0 { // where the time went: before the first job was queued, until it started, in the jobs, after the last
		queued, first, last := jobs[0].QueuedAt, jobs[0].StartedAt, jobs[0].EndedAt
		for _, j := range jobs {
			got.Steps += j.seconds
			queued, first, last = min(queued, j.QueuedAt), min(first, j.StartedAt), max(last, j.EndedAt)
		}
		got.Phases = []float64{round2(queued - started), round2(first - queued), round2(last - first), round2(ended - last)}
	}
	return got
}

func (b *bench) ci(side, sha, repo string, alone bool) answer {
	home := b.home(side)
	env, known, started := b.env("GATE_HOME", home), b.jobNames(home), now()
	if alone {
		for _, s := range b.steps.Workspaces[:len(b.steps.Workspaces)-1] {
			must(env, "", b.gate, "ci", repo, "--to", "package", "--commit", sha, "--workspace", s.ID, "--json")
		}
	}
	d := run(env, "", b.gate, "ci", repo, "--to", "package", "--commit", sha, "--json")
	var fresh []string
	for name := range b.jobNames(home) {
		if !known[name] {
			fresh = append(fresh, name)
		}
	}
	return b.summed(d, started, b.jobsOf(home, fresh))
}

func (b *bench) resident(side, sha, repo string) answer {
	home := b.home(side)
	env := b.env("GATE_HOME", home)
	if b.procs == nil {
		for _, name := range []string{"serve", "broker"} {
			c := exec.Command(b.gate, name)
			c.Env, c.Dir = env, b.work
			if err := c.Start(); err != nil {
				stop("could not start gate %s: %v", name, err)
			}
			b.procs = append(b.procs, c)
		}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			_, one := os.Stat(filepath.Join(home, "state", "gate.alive"))
			_, two := os.Stat(filepath.Join(home, "state", "broker.alive"))
			if one == nil && two == nil {
				break
			}
		}
	}
	started := now()
	d := run(env, "", b.gate, "run", repo, "--to", "package", "--commit", sha, "--json")
	var reply struct {
		Jobs []struct{ Job string }
	}
	if i := strings.Index(d.out, "{"); i >= 0 {
		_ = json.Unmarshal([]byte(d.out[i:]), &reply)
	}
	var names []string
	for _, j := range reply.Jobs {
		names = append(names, j.Job)
	}
	if len(names) > 0 {
		d = run(env, "", append([]string{b.gate, "wait"}, names...)...)
	}
	return b.summed(d, started, b.jobsOf(home, names))
}

// whyCompiled prints what Cargo said of the crates in each job's first step: reused, or compiled, and why. The
// log is the job's own (the Python race took the first log of that workspace written about then, which after a
// short request was the request before's).
func (b *bench) whyCompiled(side string, got answer) {
	for _, j := range got.Jobs {
		raw, err := os.ReadFile(filepath.Join(b.home(side), "jobs", j.Name, "01-b-1.log"))
		if err != nil {
			continue
		}
		text, said := string(raw), ""
		if dirty := isDirty.FindAllStringSubmatch(text, 3); len(dirty) > 0 {
			var lines []string
			for _, d := range dirty {
				lines = append(lines, d[1])
			}
			said = "; " + strings.Join(lines, " | ")
		}
		fmt.Printf("      %s %s: %d fresh, %d registry crates compiled%s\n", side, j.Workspace, len(isFresh.FindAllString(text, -1)),
			len(compiled.FindAllString(text, -1)), said)
	}
}

func (b *bench) stopServices() {
	for _, proc := range b.procs {
		if proc.Process.Signal(syscall.SIGTERM) != nil { // Windows has no such signal
			_ = proc.Process.Kill()
		}
	}
	for _, proc := range b.procs {
		ended := make(chan struct{})
		go func() { _ = proc.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			_ = proc.Process.Kill()
		}
	}
	b.procs = nil
}

// -- the race --------------------------------------------------------------------------------------------------

// turns is each request with the side that takes it, in the order they are run.
func (b *bench) turns(sides []string) (out [][2]string) {
	if b.blocks {
		for _, side := range sides {
			for _, name := range requests {
				out = append(out, [2]string{side, name})
			}
		}
		return out
	}
	for i, name := range requests {
		for j := range sides {
			out = append(out, [2]string{sides[(i+j)%len(sides)], name})
		}
	}
	return out
}

// plainBudget is the gate's budget of compiles for the side that holds plain Cargo to it: the one a gate job
// reported, or, before any has run, the gate's own rule (every core on a cloud machine, 80% elsewhere).
func (b *bench) plainBudget() int {
	if b.budget > 0 {
		return b.budget
	}
	if everyCore() {
		return runtime.NumCPU()
	}
	return max(1, int(float64(runtime.NumCPU())*0.8))
}

func (b *bench) race(sides []string) map[string]map[string]answer {
	table := map[string]map[string]answer{}
	defer b.stopServices()
	for _, turn := range b.turns(sides) {
		{
			side, name := turn[0], turn[1]
			sha, second, repo := b.shas[name], name == "second", b.repo
			if second {
				repo = b.second
			}
			var got answer
			switch side {
			case "plain":
				got = b.plain(side, sha, 0, second)
			case "budget":
				got = b.plain(side, sha, b.plainBudget(), second)
			case "ci", "alone":
				got = b.ci(side, sha, repo, side == "alone" && name == "cold")
			case "resident":
				got = b.resident(side, sha, repo)
			default:
				stop("no such side: %s", side)
			}
			if table[name] == nil {
				table[name] = map[string]answer{}
			}
			table[name][side] = got
			if (side == "ci" || side == "resident") && (name == "cold" || name == "second") {
				b.whyCompiled(side, got)
			}
			phases := ""
			if got.Phases != nil {
				phases = fmt.Sprintf("   checks %.2f, to start %.2f, jobs %.2f, after %.2f", got.Phases[0], got.Phases[1], got.Phases[2], got.Phases[3])
			}
			fmt.Printf("  %-9s %-6s %7.2f s   in the steps %7.2f s%s\n", side, name, got.Seconds, got.Steps, phases)
		}
	}
	return table
}

func main() {
	gate := flag.String("gate", "", "the gate binary (required)")
	standard := flag.String("standard", "", "the standard's check, built from ./standard (built here if not given)")
	work := flag.String("work", "", "the folder to work in: empty, or not there yet")
	weight := flag.Int("weight", 24, "record types in each library: the app's compile weight")
	sideList := flag.String("sides", "ci,resident,plain,budget", "the sides, in order")
	breach := flag.String("breach", "", "the app breaks one rule of STANDARD.md, to measure what that rule is worth: reads-all, own-profile or setup-unread")
	onePass := flag.Bool("one-pass", false, "the app says one_pass: no clippy step, lint while compiling (plain Cargo does the same)")
	toolchain := flag.String("toolchain", "", "the Rust release the app pins (the one installed, by its number, if not given)")
	blocks := flag.Bool("blocks", false, "one side does every request, then the next side (the sides take each request in turn if not given)")
	keep := flag.Bool("keep", false, "keep the work folder")
	report := flag.String("report", "", "write the times to this file")
	flag.Parse()
	if *gate == "" || (*breach != "" && *breach != "reads-all" && *breach != "own-profile" && *breach != "setup-unread") {
		fmt.Fprintln(os.Stderr, "usage: go run ./bench --gate <gate binary> [--standard <gate-standard>] [--work DIR] [--weight N] [--sides ci,resident,plain,budget] [--breach reads-all|own-profile|setup-unread] [--one-pass] [--keep] [--report FILE]")
		os.Exit(2)
	}
	given := *work != ""
	if !given {
		*work, _ = os.MkdirTemp("", "gate-bench-")
	}
	*work, _ = filepath.Abs(*work)
	if held, _ := os.ReadDir(*work); len(held) > 0 {
		stop("%s is not empty", *work)
	}
	if err := os.MkdirAll(*work, 0o755); err != nil {
		stop("%v", err)
	}
	if *standard == "" { // beside the work folder, not in it: the work folder is the race's own
		dir, _ := os.MkdirTemp("", "gate-standard-")
		*standard = filepath.Join(dir, "gate-standard"+exe)
		must(append(os.Environ(), "GOFLAGS=-buildvcs=false"), "", "go", "build", "-trimpath", "-o", *standard, "./standard")
	}
	*gate, _ = filepath.Abs(*gate)
	*standard, _ = filepath.Abs(*standard)
	b := &bench{gate: *gate, work: *work, repo: filepath.Join(*work, "qual"), standard: *standard, breach: *breach, weight: *weight,
		onePass: *onePass, blocks: *blocks, toolchain: *toolchain, steps: appSteps(*onePass), shas: map[string]string{}}
	var sides []string
	for _, s := range strings.Split(*sideList, ",") {
		if s != "" {
			sides = append(sides, s)
		}
	}
	b.make()
	fmt.Printf("the qualification app, weight %d, %d cores, %s\n", *weight, runtime.NumCPU(), strings.TrimSpace(must(b.env(), filepath.Join(b.repo, "app"), "cargo", "-V")))
	table := b.race(sides)
	fmt.Printf("\nbudget %d of %d cores. Seconds for each request:\n\n", b.budget, runtime.NumCPU())
	line := fmt.Sprintf("  %-7s", "")
	for _, s := range sides {
		line += fmt.Sprintf("%10s", s)
	}
	fmt.Println(line)
	all := map[string]float64{}
	for _, name := range requests {
		line = fmt.Sprintf("  %-7s", name)
		for _, s := range sides {
			line += fmt.Sprintf("%10.2f", table[name][s].Seconds)
			all[s] += table[name][s].Seconds
		}
		fmt.Println(line)
	}
	line = fmt.Sprintf("  %-7s", "all")
	for _, s := range sides {
		line += fmt.Sprintf("%10.2f", all[s])
	}
	fmt.Println(line)
	if *report != "" {
		raw, _ := json.MarshalIndent(map[string]any{"cores": runtime.NumCPU(), "budget": b.budget, "weight": *weight, "sides": sides, "requests": table}, "", " ")
		if err := os.WriteFile(*report, raw, 0o644); err != nil {
			stop("%v", err)
		}
	}
	if !*keep && !given {
		_ = os.RemoveAll(*work)
	}
}

// everyCore is the gate's rule for a machine it may use every core of (cloud in util.go).
func everyCore() bool {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return os.Getenv("RUNNER_ENVIRONMENT") == "github-hosted"
	}
	raw, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return runtime.GOOS == "linux" && !strings.Contains(strings.ToLower(string(raw)), "microsoft")
}
