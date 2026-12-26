// The gate's command line. Every verb runs in this process: there is no resident service.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

// version is the gate's version. It is in no cache key.
var version = "0.6.39"

// commit is the gate's own commit, set by `go build -ldflags "-X main.commit=<sha>"`; otherwise it is read from
// what Go records of the build. Every build between version bumps shares one version string, so this distinguishes builds.
var commit = ""

func gateCommit() string {
	if commit != "" {
		return commit
	}
	rev, dirty := "", false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			rev = either(s.Key == "vcs.revision", s.Value, rev)
			dirty = dirty || (s.Key == "vcs.modified" && s.Value == "true")
		}
	}
	return either(rev == "", "unknown (built without its commit: go build in the repository, or -ldflags -X main.commit=<sha>)",
		rev+either(dirty, " with changes not committed", ""))
}

const (
	exitOK      = 0
	exitFailed  = 1
	exitUsage   = 2
	exitDown    = 3
	exitTimeout = 4
	exitChanged = 5
)

const usage = `gate: a small gate. Preflight first, then the compiles one workspace at a time, then the tests.

  gate preflight [repo] [--commit SHA] --workspace ID... [--dry-run] [--detach] [--json]
                          Stage 1: every check, in this folder, which must be the commit; --dry-run prints the step list only
  gate build [repo] [--commit SHA] --workspace ID... [--to package] [--detach] [--json]
                          Stages 1 to 3 for the named workspaces only (none named is refused; to build all, name all),
                          in the repository's main folder: no clone, no worktree. An edit does not stop it: it ends, names
                          the files that changed, and stores no pass
  gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]
                          Stages 1 to 4: the named workspaces' compile and tests, then CI watched to its conclusion
  gate remote [repo] [--commit SHA] [--detach] [--json]
                          Stage 1 here, then the commit's CI workflow on GitHub, watched to its conclusion
  gate wait <run_id>... [--timeout S]   wait for detached runs to end, with the exit code of a run
  gate status <run_id> [--json]         show a detached run
  gate status --folder PATH [--json]    the runs working in the checkout this path is in
  gate cancel <run_id>                  stop a run and everything it started: running or waiting in line, detached or not
  gate stored [repo] --commit SHA [--to preflight|compile|build|package] [--workspace ID]
                          what the gate keeps of a commit's outputs, with their SHA-256 (reads only)
  gate fetch [repo] [--commit SHA] [--workspace ID]... [--json]
                          download locked Cargo crates and Go modules for the commit's workspaces (no compile)
  gate lock [repo] [--workspace ID]... [--offline] [--json]
                          refresh stale Cargo.lock files in the working tree (no compile)
  gate standard [repo]    run the app standard's rules on a repository
  gate doctor [repo | --set-home PATH]  the toolchain, the disk and the home this gate needs
  gate standin block FOLDER...|unblock|status
                          refuse in a .cargo folder every compile Gate did not start
  gate version [--json] [--install-bin [--to PATH]]

Exit codes: 0 pass, 1 the code failed, 2 refused or bad request, 4 a wait timed out, 5 built, but files changed meanwhile.`

type parsed struct {
	pos  []string
	val  map[string][]string
	flag map[string]bool
}

func (a *parsed) one(name, def string) string {
	if a == nil {
		return def
	}
	if v := a.val[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return def
}

// show prints a reply as JSON when that was asked for, as text otherwise.
func (a *parsed) show(reply M, text func(M)) {
	if a.flag["json"] {
		printJSON(reply)
	} else {
		text(reply)
	}
}

// pathArg is the folder a command was given, or the one it was run in.
func pathArg(pos []string) string {
	if len(pos) > 0 {
		return pos[0]
	}
	return "."
}

func printLines(lines []string) {
	for _, line := range lines {
		fmt.Println("  " + line)
	}
}

func parseArgs(args []string, valueFlags, boolFlags []string) (*parsed, error) {
	takes, plain := setOf(valueFlags), setOf(boolFlags)
	out := &parsed{val: map[string][]string{}, flag: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") || a == "--" {
			out.pos = append(out.pos, a)
			continue
		}
		name, value, inline := strings.Cut(a[2:], "=")
		switch {
		case plain[name] && !inline:
			out.flag[name] = true
		case takes[name]:
			if !inline {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--%s needs a value", name)
				}
				i++
				value = args[i]
			}
			if len(out.val[name]) > 0 && name != "workspace" { // P233: an empty first value counts too; the last one won: --commit A --commit B built B
				return nil, fmt.Errorf("--%s is given twice", name)
			}
			out.val[name] = append(out.val[name], value)
		default:
			return nil, fmt.Errorf("unknown option %s", a)
		}
	}
	return out, nil
}

func objs(v any) []M {
	var out []M
	switch list := v.(type) {
	case []M:
		return list
	case []any:
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func short(v any) string {
	s, _ := v.(string)
	return s[:min(len(s), 10)]
}

func lastN[T any](items []T, n int) []T { return items[max(0, len(items)-n):] }

var crateLine = regexp.MustCompile(`(?m)^ *(Compiling|Checking|Fresh) `)

// crateCount is what a step's Cargo output says of the shared build folder: the crates it built and the ones it reused.
func crateCount(log string) string {
	lines, reused := crateLine.FindAllStringSubmatch(readText(log), -1), 0
	for _, line := range lines {
		reused += either(line[1] == "Fresh", 1, 0)
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("  crates: %d built, %d reused (%d%%)", len(lines)-reused, reused, 100*reused/len(lines))
}

// unitLineA is a unit a Cargo log names when it compiles, checks or finds it fresh: its name and its version.
var unitLineA = regexp.MustCompile(`(?m)^ *(Compiling|Checking|Fresh) ([A-Za-z0-9_-]+) v(\S+)`)

// unitTallyA counts the units the logs name, each once (P029, 26 December 2026): a unit that any of them compiled or checked is built, and a unit
// that only Fresh lines name is reused. A unit a build and a test both name is counted once, not once per log.
// A profile is not in the line, so two profiles' units of one name and version count as one.
func unitTallyA(logs []string) (built, reused int) {
	isBuilt := map[string]bool{}
	for _, text := range logs {
		for _, m := range unitLineA.FindAllStringSubmatch(text, -1) {
			key := m[2] + " " + m[3]
			isBuilt[key] = isBuilt[key] || m[1] != "Fresh"
		}
	}
	for _, b := range isBuilt {
		if b {
			built++
		} else {
			reused++
		}
	}
	return built, reused
}

func printSteps(steps []M, indent string) {
	for _, step := range steps {
		status := str(step, "status")
		extra := ""
		if s, ok := num(step, "seconds"); ok {
			extra = fmt.Sprintf("  %.1f s%s", s, str(step, "crates"))
		}
		fmt.Printf("%s%-8s %s%s\n", indent, status, str(step, "name"), extra)
		if stopped(step) {
			if cmd := str(step, "cmd"); cmd != "" { // P180: the command and the exit code of a failed step
				fmt.Printf("%s         %s\n", indent, cmd)
			}
			if code, ok := num(step, "exit"); ok {
				fmt.Printf("%s         exit %d\n", indent, int(code))
			}
			if log := str(step, "log"); log != "" {
				fmt.Printf("%s         log: %s\n", indent, log)
			}
			if reason := str(step, "reason"); reason != "" {
				fmt.Printf("%s         %s\n", indent, reason)
			}
			for _, text := range lastN(splitLines(str(step, "tail")), either(strings.Contains(str(step, "tail"), "gate: FAILED "), 30, 12)) {
				fmt.Printf("%s         %s\n", indent, text)
			}
		}
	}
}

// printRun says what Stage 1 found: the commit, where its step list came from, and each check.
func printRun(reply M) {
	if c := str(reply, "commit"); c != "" {
		fmt.Printf("commit %s  %s\n", short(c), str(reply, "repo"))
	}
	if s := str(reply, "steps_from"); s != "" {
		fmt.Printf("steps from %s\n", s)
	}
	if str(reply, "status") == "fail" {
		fmt.Println("stopped at preflight: nothing was compiled.")
	}
	if classA, ok := reply["class_a"].(M); ok && classA != nil {
		c, _ := classA["counts"].(map[string]any)
		n := func(key string) int { v, _ := num(c, key); return int(v) }
		seconds, _ := num(classA, "seconds")
		fmt.Printf("%s: %d checks, %d cached, %d ran, %d failed  (%.2f s)\n", "Preflight",
			n("total"), n("cached"), n("ran"), n("failed"), seconds)
		var setup []M
		for _, s := range objs(classA["setup"]) {
			if str(s, "status") != "cached" {
				setup = append(setup, s)
			}
		}
		printSteps(setup, "  ")
		for _, check := range objs(classA["checks"]) {
			switch str(check, "status") {
			case "fail":
				why := fmt.Sprintf("exit %v", check["exit"])
				if truthy(check["timed_out"]) {
					why = "over the time cap"
				} else if check["edited"] != nil {
					why = "changed tracked files"
				}
				fmt.Printf("  FAIL %s (%s)  log: %s\n", str(check, "id"), why, str(check, "log"))
				if cmd := str(check, "cmd"); cmd != "" { // P180
					fmt.Println("       " + cmd)
				}
				for _, line := range lastN(splitLines(str(check, "tail")), 12) {
					fmt.Println("       " + line)
				}
			case "not-run":
				fmt.Printf("  not-run %s (setup failed)\n", str(check, "id"))
			case "pass":
				fmt.Printf("  ran  %s\n", str(check, "id"))
			}
		}
	}
}

func printJSON(v any) { fmt.Print(string(encodeJSON(v))) }

// normalizeTo names a stage as the step list does: "preflight" is the checks, "compile" is the build.
func normalizeTo(to string) (string, bool) {
	switch to {
	case "preflight":
		return "check", true
	case "compile":
		return "build", true
	}
	return to, stageIndex(to) >= 0
}

// cmdStatus is `gate status <run_id> [--json]`: a detached run as it stands now; with --folder PATH, what works in the
// checkout that path is in, and what waits in line to.
func cmdStatus(args []string) int {
	a, err := parseArgs(args, []string{"folder"}, []string{"json"})
	if err == nil && len(a.pos) == 0 && a.one("folder", "") != "" {
		runs, waiting := runsIn(a.one("folder", ""))
		a.show(M{"running": runs, "waiting": waiting}, func(M) {
			for n, run := range append(runs, waiting...) {
				fmt.Printf("%s of %s %s in %s; stop it with: gate cancel %s\n", str(run, "route"), short(run["commit"]), either(n < len(runs), "is running", "waits in line"), str(run, "folder"), str(run, "run_id"))
			}
			if len(runs)+len(waiting) == 0 {
				fmt.Println("nothing runs or waits in " + a.one("folder", ""))
			}
		})
		return exitOK
	}
	if err != nil || len(a.pos) != 1 {
		eprint("usage: gate status <run_id> | --folder PATH [--json]")
		return exitUsage
	}
	ensureHome()
	rec, ok := runStatus(a.pos[0])
	if !ok {
		eprint("gate status: no such run: " + a.pos[0])
		return exitUsage
	}
	a.show(rec, printRunStatus)
	return exitOK
}

// cmdWait is `gate wait <run_id>... [--timeout S]`: it ends with the worst exit code of the runs it waited for.
func cmdWait(args []string) int {
	a, err := parseArgs(args, []string{"timeout"}, nil)
	if err != nil || len(a.pos) == 0 {
		eprint("usage: gate wait <run_id>... [--timeout S]")
		return exitUsage
	}
	timeout, err := strconv.Atoi(a.one("timeout", strconv.Itoa(4*60*60)))
	if err != nil {
		eprint("gate wait: --timeout must be a number of seconds")
		return exitUsage
	}
	ensureHome()
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	pending := append([]string{}, a.pos...)
	worst, changed := exitOK, false
	for len(pending) > 0 && time.Now().Before(deadline) {
		var still []string
		for _, id := range pending {
			rec, ok := runStatus(id)
			switch {
			case !ok:
				eprint("gate wait: no such run: " + id)
				worst = max(worst, exitUsage)
			case rec["state"] == "running" || isFile(detachFile(id)) && lockHeld(detachLock(id)): // an end on record is no answer while the run still lives (L113)
				still = append(still, id)
			default:
				printRunStatus(rec)
				code, _ := num(rec, "exit_code")
				changed = changed || int(code) == exitChanged
				worst = max(worst, either(int(code) == exitChanged, exitOK, int(code)))
			}
		}
		if pending = still; len(pending) > 0 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if len(pending) > 0 {
		eprint("still waiting on: " + strings.Join(pending, " "))
		return exitTimeout
	}
	return either(worst == exitOK && changed, exitChanged, worst)
}

// cmdCancel is `gate cancel <run_id>`: the only way a running step ends before its cap, and only when asked for by name.
func cmdCancel(args []string) int {
	if len(args) != 1 {
		eprint("usage: gate cancel <run_id>")
		return exitUsage
	}
	ensureHome()
	if id := runOf(args[0]); !isFile(detachFile(id)) { // in the foreground
		if found, ended, byItself := cancelHeldB(id); found {
			if byItself { // it had ended by itself: a stop did not cancel it (attack 21, 3)
				fmt.Printf("run %s had ended by itself: nothing was cancelled\n", args[0])
				return exitFailed
			}
			if !ended {
				eprint("gate cancel: run " + args[0] + " still holds its folder after it was killed: it is not cancelled")
				return exitFailed
			}
			fmt.Printf("cancelled run %s\n", args[0])
			return exitOK
		}
	}
	if _, ok := runStatus(args[0]); !ok {
		eprint("gate cancel: no such run: " + args[0])
		return exitUsage
	}
	return cancelRun(args[0])
}

// cmdDoctor is `gate doctor [repo]`: what this gate needs of the machine, and with a repository whether its step
// list can run here. Exit 0 when nothing is missing.
func cmdDoctor(args []string) int {
	if len(args) == 2 && args[0] == "--set-home" { // record it for every process of this machine
		ok := filepath.IsAbs(args[1]) && writeBytes(homeFile(), encodeJSON(M{"home": args[1]})) == nil
		return either(ok, exitOK, exitUsage)
	}
	if len(args) > 1 {
		eprint("usage: gate doctor [repo | --set-home PATH]")
		return exitUsage
	}
	code := exitOK
	say := func(ok bool, what string) {
		fmt.Printf("%s  %s\n", either(ok, "ok  ", "FAIL"), what)
		code = either(ok, code, exitFailed)
	}
	say(true, fmt.Sprintf("simple-gate %s %s", version, gateCommit()))
	probe := p("state", ".doctor")
	say(os.MkdirAll(filepath.Dir(probe), 0o755) == nil && writeBytes(probe, nil) == nil && remove(probe), "home "+home()+" is writable ("+either(os.Getenv("GATE_HOME") != "", "GATE_HOME", either(recordedHome() != "", homeFile(), "default"))+")")
	shared, sharedWhy := sharedRoot()
	say(sharedWhy == nil, either(sharedWhy == nil, "one build folder for this machine: "+shared, fmt.Sprint(sharedWhy)))
	say(strings.Contains(readText(cargoConfig()), blockBegin), "compiles outside Gate are refused (gate standin block ~/.cargo)")
	why := diskShort()
	say(why == "", either(why == "", "disk space is over the floor", why))
	for _, tool := range [][]string{{"git", "--version"}, {"go", "version"}, {"cargo", "--version"}, {"rustc", "--version"}} {
		c := exec.Command(tool[0], tool[1:]...)
		quiet(c)
		out, err := c.Output()
		say(err == nil, tool[0]+": "+either(err == nil, strings.TrimSpace(string(out)), "not on PATH"))
	}
	if shim := cargoShim(); shim != "" { // P104: a script first on PATH takes the builds of the gate's steps
		say(false, shim)
	}
	say(true, fmt.Sprintf("%d cores, %d for Cargo", runtime.NumCPU(), budgetNow()))
	raw, _ := os.ReadFile(p("logs", "builds.jsonl"))
	for _, line := range splitLines(string(raw)) {
		row := M{}
		_ = json.Unmarshal([]byte(line), &row)
		if at, _ := num(row, "at"); now()-at < 24*3600 {
			for _, flag := range flagsOf(row) {
				fmt.Println("FLAG  " + flag)
			}
		}
	}
	if len(args) == 1 {
		repo, err := toplevel(args[0])
		if err != nil {
			eprint("gate doctor: " + err.Error())
			return exitUsage
		}
		sha, _ := diskID(repo)
		cfg, source, err := resolveConfig(repo, sha)
		say(err == nil, fmt.Sprintf("%s at %s: step list from %s%s", repo, short(sha), source, either(err == nil, "", ": "+fmt.Sprint(err))))
		if err == nil {
			err = cfg.checkContext(true, "package", nil)
			say(err == nil, "the machine's context for its steps"+either(err == nil, "", ": "+fmt.Sprint(err)))
		}
	}
	return code
}

// cmdStored reports verified output digests without building. An explicit selector must match one workspace.
func cmdStored(args []string) int {
	a, err := parseArgs(args, []string{"to", "commit", "workspace"}, nil)
	if err != nil || len(a.pos) > 1 || len(a.val["workspace"]) > 1 || strings.TrimSpace(a.one("workspace", "-")) == "" {
		eprint("usage: gate stored [path] [--commit SHA] [--to preflight|compile|package] [--workspace ID]")
		return exitUsage
	}
	ensureHome()
	repo, err := toplevel(pathArg(a.pos))
	if err != nil {
		eprint("gate stored: " + err.Error())
		return exitUsage
	}
	sha, err := filesAsked(repo, a.one("commit", ""))
	if err != nil {
		eprint("gate stored: " + err.Error())
		return exitUsage
	}
	to, ok := normalizeTo(a.one("to", "package"))
	if !ok {
		eprint("gate stored: --to must be preflight, compile or package, not " + a.one("to", "package")) // P211
		return exitUsage
	}
	cfg, _, err := resolveConfig(repo, sha)
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		eprint(fmt.Sprintf("gate stored: the step list or the repository cannot be read: %v %v", err, kerr))
		return exitFailed
	}
	tree, _ := treeOf(repo, sha)
	named := a.val["workspace"] // what is asked about, else what this commit's preflight was asked for
	doc := readJSON(resultFile(rkey, tree, "preflight"))
	if len(named) == 0 && str(doc, "tree") == tree && doc["named"] != nil {
		named = strs(doc["named"])
	}
	if str(doc, "tree") == tree && doc["trunk"] != nil && cfg.readsHistory() { // judged against the trunk it was checked with: a push of the commit itself moves it
		cfg.history, _ = historyOf(repo, sha, str(doc, "trunk"))
	}
	passed := classAPassed(repo, sha, cfg, named, false)
	if !passed && str(doc, "tree") == tree && str(doc, "status") == "pass" && !slices.ContainsFunc(named, func(id string) bool { return !slices.Contains(strs(doc["named"]), id) }) {
		// A named check is stored under all the workspaces it was asked for: a crate built in a group of 7 had "no preflight", and could not be published (RightKit, 23 December 2026).
		passed = classAPassed(repo, sha, cfg, strs(doc["named"]), false)
	}
	classA := either(passed, "pass", "none")
	out, code := M{"commit": sha, "tree": tree, "to": to, "class_a": classA, "preflight_digest": resultDigest(rkey, tree, "preflight"),
		"build_digest": resultDigest(rkey, tree, "build"), "test_digest": resultDigest(rkey, tree, "test"), "tests_status": "not-required"},
		either(classA == "pass", exitOK, exitFailed)
	build := readJSON(resultFile(rkey, tree, "build"))
	out["build_status"] = storedBuildStatus(build, tree, "")
	out["covers"] = coversA(build) // the workspaces build_status is over: only those this commit's build record holds (26 December 2026)
	if to != "check" && (&stageRun{cfg: cfg}).lintsAlone() && !classAPassed(repo, sha, cfg, named, true) {
		code = exitFailed // its build is its lints, and leaves no build.json
	}
	spaces, required, legacy := M{}, map[string]bool{}, "pass"
	for _, ws := range cfg.Workspaces {
		if ids := a.val["workspace"]; len(ids) != 0 && ids[0] != ws.ID {
			continue
		}
		kept, missing := []M{}, []string{}
		if to == "check" {
			spaces[ws.ID] = M{"stored": kept, "not_stored": missing}
			continue
		}
		steps, err := workspacePlan(repo, sha, cfg, &ws, to, false)
		if err != nil {
			eprint("gate stored: " + err.Error())
			return exitFailed
		}
		for _, step := range steps {
			if step.Class == "test" {
				required[ws.ID+"\x00"+step.Name] = true
				if !step.Hit && legacy == "pass" {
					legacy = "missing" // no stage record to read: a test the cache does not hold as passed has no outcome
				}
			}
			if len(step.Outputs) == 0 && !step.Run {
				continue
			}
			if s := stored(step); s != nil && !step.Run && outputsStored(step.Key, step.Outputs) { // each file still as stored
				kept = append(kept, s)
			} else {
				missing, code = append(missing, step.Name), exitFailed
			}
		}
		spaces[ws.ID] = M{"stored": kept, "not_stored": missing, "build_status": storedBuildStatus(build, tree, ws.ID)}
		record, _ := build["workspaces"].(M)
		space, _ := record[ws.ID].(M)
		if str(build, "tree") == tree && slices.ContainsFunc(objs(space["steps"]), func(s M) bool { return s["status"] == "fail" && !strings.HasPrefix(str(s, "name"), "package:") }) {
			code = exitFailed // a lint is no step of the workspace: one that failed was a pass where every step was stored and there was no test (25 December 2026)
		}
	}
	if to != "check" {
		if out["test_digest"] != "" { // the stage record is read: a test with no passing outcome is refused (OD-10)
			out["tests_status"] = testsStatus(rkey, tree, required)
			code = either(out["tests_status"] != "pass", exitUsage, code)
		} else { // no record: the cache's word on each test, and the exit codes this verb always had
			out["tests_status"] = legacy
		}
	}
	if len(a.val["workspace"]) != 0 && len(spaces) == 0 {
		eprint(fmt.Sprintf("gate stored: unknown workspace %q at %s", a.val["workspace"][0], sha))
		return exitUsage
	}
	out["workspaces"] = spaces
	out["status"] = either(code == exitOK, "pass", "not-stored") // the whole answer: class_a is the checks alone, and a crate that failed can have it
	printJSON(out)
	return code
}

// storedBuildStatus is build.json's word on this commit's build, or one workspace's: pass, fail, or missing (no record for this tree).
// coversA is the workspaces a build record holds, sorted: build_status of the whole commit is over these and no others.
func coversA(build M) []string {
	spaces, _ := build["workspaces"].(M)
	covers := []string{}
	for id := range spaces {
		covers = append(covers, id)
	}
	slices.Sort(covers)
	return covers
}

func storedBuildStatus(doc M, tree, workspace string) string {
	if workspace != "" {
		spaces, _ := doc["workspaces"].(M)
		space, _ := spaces[workspace].(M)
		doc = M{"tree": doc["tree"], "status": space["status"]}
	}
	status := str(doc, "status")
	return either(str(doc, "tree") == tree && (status == "pass" || status == "fail"), status, "missing")
}

// testsStatus is what test.json says of every test the selected workspaces require (OD-10): pass only when each has an outcome that passed, for this tree and the
// build.json beside it. A test that failed, is pending or cancelled, or has no outcome (a test that printed nothing included) is named by that status, and is not a pass.
func testsStatus(rkey, tree string, required map[string]bool) string {
	doc := readJSON(resultFile(rkey, tree, "test"))
	if str(doc, "tree") != tree || str(doc, "build_digest") != resultDigest(rkey, tree, "build") {
		return "missing"
	}
	// The last row of a required test says its status. Rows that disagree are a contradiction, and a contradiction is no pass (P164).
	last, contra, order := map[string]string{}, map[string]bool{}, []string{}
	for _, row := range objs(doc["outcomes"]) {
		key := str(row, "workspace") + "\x00" + str(row, "name")
		if !required[key] {
			continue
		}
		got := str(row, "status")
		if prev, seen := last[key]; !seen {
			order = append(order, key)
		} else if prev != got {
			contra[key] = true
		}
		last[key] = got
	}
	status := "pass"
	for _, key := range order {
		got := last[key]
		switch {
		case got != "pass" && status == "pass":
			status = either(got == "fail" || got == "failed" || got == "pending" || got == "cancelled", got, "missing")
		case got == "pass" && contra[key] && status == "pass":
			status = "missing"
		}
	}
	return either(len(order) < len(required), "missing", status)
}

func repoFromArgs(pos []string) (string, error) {
	abs, _ := filepath.Abs(pathArg(pos))
	return toplevel(abs)
}

// inspectSteps prints the checks and workspace steps a commit resolves to, as canonical JSON: the same bytes for the same commit. It reads the commit only: no service
// and no gate home. The standard check, which the gate runs in-process, is listed with an empty cmd.
func inspectSteps(a *parsed) int {
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		eprint(fmt.Sprintf("not a git repository: %v", err))
		return exitUsage
	}
	sha, err := filesAsked(repo, a.one("commit", ""))
	if err != nil {
		eprint(fmt.Sprintf("no such commit: %v", err))
		return exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha)
	if err != nil {
		printJSON(M{"commit": sha, "error": err.Error()})
		return exitUsage
	}
	list := func(in []string) []string { return append([]string{}, in...) }
	checks, workspaces := []M{}, []M{}
	for _, c := range cfg.Checks {
		checks = append(checks, M{"id": c.ID, "kind": c.Kind, "dir": c.Dir, "cmd": c.Cmd, "reads": list(c.Reads), "standard": c.Standard,
			"workspace": c.Workspace, "reads_commit": c.ReadsCommit, "timeout_s": c.TimeoutS})
	}
	for _, w := range cfg.Workspaces {
		ws := M{"id": w.ID, "kind": w.Kind, "dir": w.Dir, "reads": list(w.Reads)}
		outputs := []string{}
		for _, class := range []string{"setup", "b", "build", "test", "package"} {
			steps := []M{}
			for _, s := range w.steps(class) {
				steps = append(steps, M{"cmd": s.Cmd, "reads": list(s.Reads), "outputs": list(s.Outputs)})
				outputs = append(outputs, s.Outputs...)
			}
			ws[either(class == "test", "tests", class)] = steps
		}
		ws["outputs"] = outputs
		workspaces = append(workspaces, ws)
	}
	printJSON(M{"commit": sha, "steps_from": source, "checks": checks, "workspaces": workspaces})
	return exitOK
}

func defaultHostBin() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "RustRight", "bin", "gate")
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, "RustRight", "bin", "gate.exe")
	default:
		return filepath.Join(home, ".local", "bin", "gate")
	}
}

func cmdVersion(rest []string) int {
	a, err := parseArgs(rest, []string{"to"}, []string{"json", "install-bin"})
	if err != nil || len(a.pos) > 0 {
		eprint(either(err != nil, fmt.Sprint(err), "usage: gate version [--json] [--install-bin [--to PATH]]"))
		return exitUsage
	}
	if a.flag["install-bin"] {
		refused, err := installSelf(a.one("to", defaultHostBin()))
		if err != nil {
			eprint(fmt.Sprintf("gate: install-bin: %v", err))
			return exitFailed
		}
		if refused != "" {
			eprint("gate: install-bin refused: " + refused + "; install Gate from its published release")
			return exitUsage
		}
	}
	if a.flag["json"] {
		printJSON(M{"kind": "gate-version", "status": "complete", "version": version, "commit": gateCommit()})
		return exitOK
	}
	fmt.Println("simple-gate", version, gateCommit())
	return exitOK
}

// executableOf is os.Executable, a variable so a test can make it fail as it does where /proc is missing (install-bin on Linux).
var executableOf = os.Executable

// installSelf copies the running gate to dst. The copy is checked where it lands, before it replaces anything: a copy that is not a
// signed release is removed, and what was refused is returned (P099, 26 December 2026). Refused is "" when the copy is installed.
func installSelf(dst string) (refused string, err error) {
	exe, err := executableOf()
	if err != nil {
		return "", err
	}
	tmp, err := stageBinary(exe, dst)
	if err != nil {
		return "", err
	}
	if why := releasedBuild(tmp); why != "" {
		_ = os.Remove(tmp)
		return exe + " is not a signed Gate release (" + why + ")", nil
	}
	if err := replaceBinary(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return "", nil
}

// stageBinary copies the bytes of src to a new temporary file in dst's folder, and returns its name.
func stageBinary(src, dst string) (string, error) {
	raw, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp.*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(raw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o755)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// replaceBinary moves the staged file tmp over dst; on Windows the old file is moved aside first.
func replaceBinary(tmp, dst string) error {
	if runtime.GOOS == "windows" {
		_ = os.Remove(dst + ".old")
		_ = os.Rename(dst, dst+".old")
	}
	return os.Rename(tmp, dst)
}

const (
	macTeamID = "6KLGD3LLKF" // the Apple team of our release signing
	// windowsSigner is the Authenticode subject of our releases (rightkit packages/release/signing-identity.mjs).
	windowsSigner = "CN=Damned Ventures LLC"
)

// releasedBuild says why exe is not a signed build of our releases, or returns "" when it is. A check that cannot run is a refusal.
func releasedBuild(exe string) string {
	switch runtime.GOOS {
	case "darwin":
		return codesignProblem(exe)
	case "windows":
		return authenticodeProblem(exe)
	}
	// Linux has no signature here: the released installer checked the published checksum before it started this file.
	return ""
}

// signatureWait is how long a signature check may run before it is a refusal: a check that hangs must not hold an install (26 December 2026).
var signatureWait = 60 * time.Second

// codesignArgs is the command that checks path against the release requirement. The "=" says that the requirement follows the -R;
// without it codesign takes the text for a file's name and refuses every program.
func codesignArgs(path string) []string {
	// a Developer ID leaf (the release certificate), not any Apple-issued one that names our team
	req := `anchor apple generic and certificate leaf[subject.OU] = "` + macTeamID + `" and certificate leaf[field.1.2.840.113635.100.6.1.13] exists`
	return []string{"--verify", "--strict", "-R", "=" + req, path}
}

// codesignProblem is what codesign says against the release requirement, or "" when path satisfies it.
func codesignProblem(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), signatureWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/codesign", codesignArgs(path)...).CombinedOutput()
	if err != nil {
		return "codesign: " + either(ctx.Err() != nil, "ran out of time", strings.TrimSpace(string(out)))
	}
	return ""
}

// authenticodeProblem asks Windows PowerShell, by its full path and with no window, for the signature state and signer of exe.
func authenticodeProblem(exe string) string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		return "SystemRoot is not set, so Windows PowerShell cannot be found"
	}
	ps := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	ctx, cancel := context.WithTimeout(context.Background(), signatureWait)
	defer cancel()
	script := `$s = Get-AuthenticodeSignature -LiteralPath $env:GATE_CHECK; if ($s.Status -ne 'Valid' -or -not $s.SignerCertificate) { 'status ' + $s.Status; exit 3 }; ` +
		`$n = 'CN=' + $s.SignerCertificate.GetNameInfo([Security.Cryptography.X509Certificates.X509NameType]::SimpleName, $false); ` +
		`if ($n -cne '` + windowsSigner + `') { 'signer ' + $n; exit 3 }`
	c := exec.CommandContext(ctx, ps, "-NoProfile", "-NonInteractive", "-Command", script)
	c.Env = append(os.Environ(), "GATE_CHECK="+exe)
	quiet(c)
	out, err := c.CombinedOutput()
	if ctx.Err() != nil {
		return "the signature check ran out of time"
	}
	if err != nil {
		if said := strings.TrimSpace(string(out)); said != "" {
			return said
		}
		return err.Error()
	}
	return ""
}

// The contract's aliases (GATE-CONTRACT-FINAL.md): check is preflight, compile is build, ci-only is remote (P038).
var verbs = []string{"preflight", "check", "build", "compile", "ci", "remote", "ci-only", "wait", "status", "cancel", "stored", "standard", "fetch", "lock", "doctor", "standin", "version"}

func cliMain(args []string) int {
	if len(args) == 0 {
		fmt.Println(usage)
		return exitUsage
	}
	rest := args[1:]
	if args[0] != "_detached" && (slices.Contains(rest, "--help") || slices.Contains(rest, "-h")) && slices.Contains(verbs, args[0]) {
		fmt.Println(usage) // a verb's help is the usage; it never starts a stage
		return exitOK
	}
	if why := accountProblem(); why != "" { // nothing is written to a folder the account does not have (P265, 26 December 2026)
		eprint("gate: " + why)
		return exitFailed
	}
	if line := accountNote(); line != "" { // a HOME elsewhere still runs: one line says where its passes and runs are kept
		eprint(line)
	}
	switch args[0] {
	case "preflight", "check":
		return ended(cmdPreflight(rest))
	case "build", "compile":
		return ended(cmdBuild(rest))
	case "ci":
		return ended(cmdCI(rest))
	case "remote", "ci-only":
		return ended(cmdRemote(rest))
	case "wait":
		return cmdWait(rest)
	case "status":
		return cmdStatus(rest)
	case "cancel":
		return cmdCancel(rest)
	case "stored":
		return cmdStored(rest)
	case "fetch":
		return cmdFetch(rest)
	case "lock":
		return cmdLock(rest)
	case "standard":
		return cmdStandard(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "standin":
		return cmdStandin(rest)
	case "_detached":
		if len(rest) != 1 {
			return exitUsage
		}
		return runDetached(rest[0])
	case "version", "--version", "-V":
		return cmdVersion(rest)
	case "help", "--help", "-h":
		fmt.Println(usage)
		return exitOK
	}
	eprint(fmt.Sprintf("gate: unknown command %q\n\n%s", args[0], usage))
	return exitUsage
}
