// The gate's command line. Every verb runs in this process: there is no resident service.
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

// version is the gate's version. It is in no cache key.
var version = "0.6.48-dev.11"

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
  gate check [repo] [--commit SHA] --workspace ID... [--detach] [--json]
                          Stage 1 and Class B lints/type checks for the named workspaces only; compiles no binary and stores no pass
  gate build [repo] [--commit SHA] [--workspace ID...] [--release] [--to package] [--detach] [--json]
                          Stages 1 to 3. A sole paired desktop app defaults to its private entry. Use --release for production,
                          in the repository's main folder: no clone, no worktree. An edit does not stop it: it ends, names
                          the files that changed, and stores no pass
  gate campaign [repo] --commit SHA --workspace ID...
                          Build named Rust packages in bounded FIFO groups and verify their combined receipts
  gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]
                          Stages 1 to 4: the named workspaces' compile and tests, then CI watched to its conclusion
  gate remote [repo] [--commit SHA] [--detach] [--json]
                          Stage 1 here, then the commit's CI workflow on GitHub, watched to its conclusion
  gate wait <run_id>... [--timeout S]   wait for detached runs to end, with the exit code of a run
  gate status <run_id> [--json]         show a detached run
  gate status --folder PATH [--json]    the runs working in the checkout this path is in
  gate cancel <run_id>                  stop a run and everything it started: running or waiting in line, detached or not
  gate stored [repo] --commit SHA [--to preflight|compile|build|package] [--workspace ID]...
                          what the gate keeps of a commit's outputs, with their SHA-256 (reads only)
  gate fetch [repo] [--commit SHA] [--workspace ID]... [--json]
                          download locked Cargo crates and Go modules for the commit's workspaces (no compile)
  gate lock [repo] [--workspace ID]... [--offline] [--json]
                          refresh stale Cargo.lock files in the working tree (no compile)
  gate lock [repo] --rightkit [--dry-run] [--timeout S] [--json]
  gate lock [repo] --rightkit --dry-run --repair-plan SHA --json
                          refresh RightKit requirements & locks before qualification; --dry-run previews changes
  gate standard [repo] [--commit SHA] [--write-ratchet]
                          run the app standard's rules on a repository; --commit SHA checks that commit instead of disk files; --write-ratchet records P7-P9 (not with --commit)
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

// stagedJSON holds a staged route's final JSON until its terminal receipt is recorded.
var stagedJSON *M

// show prints a reply as JSON when asked, or uses the optional text renderer.
func (a *parsed) show(reply M, text func(M)) {
	if a.flag["json"] {
		if stagedJSON != nil {
			*stagedJSON = reply
			return
		}
		printJSON(reply)
	} else if text != nil {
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

func printLines(indent string, lines []string) {
	for _, line := range lines {
		fmt.Println(indent + line)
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
			if len(out.val[name]) > 0 && name != "workspace" && out.val[name][0] != "" { // the last one won: --commit A --commit B built B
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
	if list, ok := v.([]M); ok {
		return list
	}
	return jsonItems[M](v)
}

func short(v any) string {
	s, _ := v.(string)
	return s[:min(len(s), 10)]
}

func lastN[T any](items []T, n int) []T { return items[max(0, len(items)-n):] }

// crateCount is what a step's Cargo output says of the shared build folder: the crates it built and the ones it reused.
func crateCount(log string) string {
	built, reused := 0, 0
	fresh, compiled := 0, 0
	for line := range strings.SplitSeq(log, "\n") {
		line = strings.TrimLeft(line, " ")
		if strings.HasPrefix(line, "{") {
			var artifact struct {
				Reason string
				Fresh  *bool
			}
			if json.Unmarshal([]byte(line), &artifact) == nil && artifact.Reason == "compiler-artifact" && artifact.Fresh != nil {
				if *artifact.Fresh {
					fresh++
				} else {
					compiled++
				}
			}
		}
		built += either(strings.HasPrefix(line, "Compiling ") || strings.HasPrefix(line, "Checking "), 1, 0)
		reused += either(strings.HasPrefix(line, "Fresh "), 1, 0)
	}
	if fresh+compiled > 0 {
		built, reused = compiled, fresh
	}
	if built+reused == 0 {
		return ""
	}
	return fmt.Sprintf("  crates: %d built, %d reused (%d%%)", built, reused, 100*reused/(built+reused))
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
			if log := str(step, "log"); log != "" {
				fmt.Printf("%s         log: %s\n", indent, log)
			}
			if reason := str(step, "reason"); reason != "" {
				fmt.Printf("%s         %s\n", indent, reason)
			}
			printLines(indent+"         ", lastN(splitLines(str(step, "tail")), either(strings.Contains(str(step, "tail"), "gate: FAILED "), 30, 12)))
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
		setup := slices.DeleteFunc(slices.Clone(objs(classA["setup"])), func(row M) bool { return str(row, "status") == "cached" })
		printSteps(setup, "  ")
		for _, check := range objs(classA["checks"]) {
			switch str(check, "status") {
			case "fail":
				why := either(check["edited"] != nil, "changed tracked files", fmt.Sprintf("exit %v", check["exit"]))
				why = either(truthy(check["timed_out"]), "over the time cap", why)
				fmt.Printf("  FAIL %s (%s)  log: %s\n", str(check, "id"), why, str(check, "log"))
				printLines("       ", lastN(splitLines(str(check, "tail")), 12))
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
	to = cmp.Or(map[string]string{"preflight": "check", "compile": "build"}[to], to)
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
				fmt.Printf("%s of %s %s in %s (requester %s); stop it with: gate cancel %s\n", str(run, "route"), short(run["commit"]), either(n < len(runs), "is running", "waits in line"), str(run, "folder"), requesterOf(run), str(run, "run_id"))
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
	id := runOf(a.pos[0])
	watchID := id
	if !strings.ContainsAny(id, `/\`) {
		if linked := str(readJSON(p("events", "links", id+".json")), "request_id"); linked != "" {
			if strings.ContainsAny(linked, `/\`) || !exists(completionPendingFile(linked)) {
				eprint("gate status: invalid hosted link")
				return exitUsage
			}
			id = linked
		}
		if pending := readJSON(completionPendingFile(id)); pending != nil {
			result, watchErr := recoverHosted(id, pending)
			if watchErr != nil {
				eprint("gate status: " + watchErr.Error())
				if result == nil {
					result = M{"request_id": id, "status": "unresolved", "terminal": false, "local_run_id": a.pos[0]}
				}
			}
			result["requester"] = either(requesterOf(pending) != "unknown", requesterOf(pending), requesterOf(readJSON(detachFile(watchID))))
			a.show(result, func(m M) {
				fmt.Printf("hosted request %s: %s  requester %s\n", id, either(str(m, "conclusion") != "", str(m, "conclusion"), str(m, "status")), requesterOf(m))
			})
			return exitOK
		}
	}
	rec, _, ok := observeRun(id, false)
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
	if err != nil || timeout < 0 || int64(timeout) > (1<<63-1)/int64(time.Second) {
		eprint("gate wait: --timeout must be a nonnegative whole-second duration")
		return exitUsage
	}
	ensureHome()
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	pending := a.pos
	grace := earlierTime(deadline, time.Now().Add(time.Second))
	worst, changed := exitOK, false
	for len(pending) > 0 && time.Now().Before(deadline) {
		pending = slices.DeleteFunc(pending, func(label string) bool {
			id := runOf(label)
			if !time.Now().Before(deadline) {
				return false
			}
			rec, _, ok := observeRunUntil(id, false, time.Now())
			switch {
			case !ok && time.Now().Before(grace):
				return false
			case !ok:
				eprint("gate wait: no such run: " + label)
				worst = max(worst, exitUsage)
			case rec["state"] == "running" || rec["state"] != "unreadable" && isFile(detachFile(id)) && lockHeld(detachLock(id)): // an end on record is no answer while the run still lives (L113)
				return false
			default:
				printRunStatus(rec)
				code, _ := num(rec, "exit_code")
				changed = changed || int(code) == exitChanged
				worst = max(worst, either(int(code) == exitChanged, exitOK, int(code)))
			}
			return true
		})
		if len(pending) > 0 {
			if left := time.Until(deadline); left > 0 {
				time.Sleep(min(200*time.Millisecond, left))
			}
		}
	}
	if len(pending) > 0 {
		eprint("still waiting on: " + strings.Join(pending, " "))
		return exitTimeout
	}
	return either(worst == exitOK && changed, exitChanged, worst)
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
	say(true, fmt.Sprintf("%d cores, %d for Cargo", runtime.NumCPU(), budgetNow()))
	raw, _ := os.ReadFile(p("logs", "builds.jsonl"))
	for _, line := range splitLines(string(raw)) {
		row := M{}
		_ = json.Unmarshal([]byte(line), &row)
		if at, _ := num(row, "at"); now()-at < 24*3600 {
			printLines("FLAG  ", flagsOf(row))
		}
	}
	if len(args) == 1 {
		repo, err := toplevel(args[0], 0)
		if err != nil {
			eprint("gate doctor: " + err.Error())
			return exitUsage
		}
		sha, _ := diskID(repo, 0)
		cfg, source, err := resolveConfig(repo, sha)
		say(err == nil, fmt.Sprintf("%s at %s: step list from %s%s", repo, short(sha), source, either(err == nil, "", ": "+fmt.Sprint(err))))
		if err == nil {
			err = cfg.checkContext(true, "package", nil)
			say(err == nil, "the machine's context for its steps"+either(err == nil, "", ": "+fmt.Sprint(err)))
		}
	}
	return code
}

// cmdStored reports verified output digests without building. Each selector must identify a distinct workspace.
func cmdStored(args []string) int { return storedReply(args, func(m M) { printJSON(m) }) }

func storedReply(args []string, emit func(M)) int {
	a, err := parseArgs(args, []string{"to", "commit", "workspace"}, nil)
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate stored [path] [--commit SHA] [--to preflight|compile|build|package] [--workspace ID]...")
		return exitUsage
	}
	ensureHome()
	repo, err := toplevel(pathArg(a.pos), 0)
	var sha string
	if err == nil {
		sha, err = filesAsked(repo, a.one("commit", ""), 0)
	}
	if err != nil {
		eprint("gate stored: " + err.Error())
		return exitUsage
	}
	to, ok := normalizeTo(a.one("to", "package"))
	if !ok {
		return exitUsage
	}
	cfg, _, err := resolveConfig(repo, sha)
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		eprint(fmt.Sprintf("gate stored: the step list or the repository cannot be read: %v %v", err, kerr))
		return exitFailed
	}
	tree, _ := treeOf(repo, sha)
	ids := a.val["workspace"]
	// A named artifact lookup can attest a historic build without authorizing
	// a new build, a package, or a repository-wide pass.
	historical := to == "build" && len(ids) == 1 && ids[0] != "" && a.one("commit", "") == sha && len(sha) == 40
	if err := storedSelectors(cfg, ids); err != nil {
		eprint("gate stored: " + err.Error())
		return exitUsage
	}
	var doc M
	raw := readJSONInto(resultFile(rkey, tree, "preflight"), &doc)
	absent := func(name string) bool {
		_, err := os.Lstat(resultFile(rkey, tree, name))
		return os.IsNotExist(err)
	}
	stage := func(name string) (M, string) {
		var receipt M
		if raw := readJSONInto(resultFile(rkey, tree, name), &receipt); raw != nil {
			return receipt, sha256Hex(raw)
		}
		return nil, resultDigest(rkey, tree, name) // a malformed existing record must not fall back to the verdict cache
	}
	build, buildDigest := stage("build")
	tests, testDigest := stage("test")
	archive := historical && build != nil && str(build, "test_policy") == "" && str(build, "commit") == sha && str(build, "tree") == tree
	if archive {
		cfg, _, err = resolveConfigMode(repo, sha, true)
		if err != nil {
			eprint(err.Error())
			return exitFailed
		}
	}
	standard := storedStandardCheck(repo, sha, standardCommitReadOnly)
	// Resolve the repository, configuration and receipt pair once. Check
	// each selection against its own admitting preflight and test keys.
	verify := func(id string) (M, int) {
		history := cfg.history
		defer func() { cfg.history = history }()
		var named []string
		if id != "" {
			named = []string{id}
		}
		latestScoped := str(doc, "schema") == "rustright.preflight/1" && str(doc, "tree") == tree && (id == "" || slices.Contains(strs(doc["named"]), id))
		latestPass := latestScoped && str(doc, "status") == "pass"
		admittedLatest := absent("preflight") || latestPass
		preflightDigest, scope := either(latestPass, sha256Hex(raw), ""), either(latestScoped, doc, nil)
		if to != "check" && build != nil {
			// Even matching latest bytes cannot replace the build's own admission.
			digest, admitted, valid := verifiedPreflight(build, id, tree)
			preflightDigest = either(valid, digest, "")
			if !latestScoped && valid {
				scope = admitted // another workspace's latest check cannot change this build's history
			}
		}
		if len(named) == 0 && scope["named"] != nil {
			named = strs(scope["named"])
		}
		if scope["trunk"] != nil && cfg.readsHistory() { // judged against the trunk it was checked with: a push of the commit itself moves it
			cfg.history, _ = historyOf(repo, sha, str(scope, "trunk"))
		}
		passed := classAPassed(repo, sha, cfg, named, false)
		if group := strs(either(passed, nil, scope["named"])); !passed && str(scope, "status") == "pass" && !slices.Equal(named, group) && !slices.ContainsFunc(named, func(id string) bool { return !slices.Contains(group, id) }) {
			// A named check can use its admitting group when that genuinely differs from the already-checked scope (RightKit, 23 December 2026).
			passed = classAPassed(repo, sha, cfg, group, false)
		}
		if !passed && to != "check" && preflightDigest != "" {
			checkScope := named
			if group := strs(scope["named"]); str(scope, "status") == "pass" && len(group) > 0 && !slices.ContainsFunc(named, func(id string) bool { return !slices.Contains(group, id) }) {
				checkScope = group
			}
			passed = storedClassAAfterUpgrade(repo, sha, cfg, checkScope, standard)
		}
		eligible := passed && (to != "check" || admittedLatest) && (to == "check" || (build != nil && preflightDigest != "" || build == nil && absent("build") && admittedLatest) &&
			(!(&stageRun{cfg: cfg}).lintsAlone() || classAPassed(repo, sha, cfg, named, true))) // a lints-only build leaves no build.json
		out, code := M{"commit": sha, "tree": tree, "to": to, "class_a": either(passed, "pass", "none"), "preflight_digest": preflightDigest,
			"build_digest": buildDigest, "build_status": storedBuildStatus(build, tree, ""), "test_digest": testDigest, "tests_status": "not-required"}, either(eligible, exitOK, exitFailed)
		spaces, required, legacy, authored := M{}, map[string]string{}, "pass", str(build, "commit")
		verdict, dirtyPair := map[string]string{}, to != "package" && authored == tree && authored != sha
		if to != "check" && str(tests, "schema") == testReceiptSchema && authored == sha && out["build_status"] != "missing" && str(tests, "commit") == sha && str(tests, "tree") == tree && buildDigest != "" && str(tests, "build_digest") == buildDigest {
			for _, row := range objs(tests["outcomes"]) {
				if str(row, "status") == "pass" {
					verdict[str(row, "workspace")+"\x00"+str(row, "name")] = str(row, "key")
				}
			}
		}
		for _, ws := range cfg.Workspaces {
			if id != "" && id != ws.ID {
				continue
			}
			kept, missing := []M{}, []string{}
			if to == "check" {
				spaces[ws.ID] = M{"stored": kept, "not_stored": missing}
				continue
			}
			if !archive {
				if err := cfg.admitWorkspaceTests(&ws, to, false); err != nil {
					eprint(err.Error())
					return nil, exitFailed
				}
			}
			steps, err := workspacePlan(repo, sha, cfg, &ws, to, false)
			if err != nil {
				eprint("gate stored: " + err.Error())
				return nil, exitFailed
			}
			for _, step := range steps {
				if step.Class == "test" {
					id := ws.ID + "\x00" + step.Name
					required[id] = step.Key
					dirtyPair = dirtyPair && step.Hit && cacheGet(step.Key, func(record M) bool {
						return str(record, "first_commit") == tree && cfg.firstDirtyCommit(repo, sha, str(record, "dirty_anchor"))
					})
					if len(step.Outputs) == 0 && step.Key != "" && verdict[id] == step.Key {
						continue
					}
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
			space := resultWorkspace(build, ws.ID)
			spaces[ws.ID] = M{"stored": kept, "not_stored": missing, "build_status": storedBuildStatus(build, tree, ws.ID)}
			if out["build_status"] != "missing" && (space["status"] == "fail" && str(space, "reason") != "" || slices.ContainsFunc(objs(space["steps"]), func(s M) bool { return s["status"] == "fail" && !strings.HasPrefix(str(s, "name"), "package:") })) {
				code = exitFailed // an early failure may leave no step; an explicit package-only failure does not undo a verified compile
			}
		}
		if to != "check" {
			if out["test_digest"] != "" || out["build_status"] == "missing" && (buildDigest != "" || !absent("build")) { // the stage record is read: a test with no passing outcome is refused (OD-10)
				status := linkedTestsStatus(tests, tree, either(authored != "" && out["build_status"] != "missing" && authored == str(tests, "commit") && (authored == sha || dirtyPair) && (id == "" || storedBuildStatus(build, tree, id) != "missing"), buildDigest, ""), required)
				out["tests_status"], code = either((dirtyPair || len(ids) > 1) && len(required) == 0 && status == "pass", "not-required", status), either(status != "pass", exitUsage, code)
			} else if to == "package" || !absent("test") {
				out["tests_status"], code = "missing", exitUsage // packages need Stage 3; an unreadable receipt is not legacy absence
			} else { // no record: the cache's word on each test, and the exit codes this verb always had
				out["tests_status"] = legacy
			}
		}
		out["workspaces"] = spaces
		if !archive && to != "check" {
			out["rust_tests"] = "not-run"
			out["rust_migration"] = "open"
			if len(required) == 0 && out["tests_status"] == "pass" {
				out["tests_status"] = "not-required"
			}
		}
		out["status"] = either(code == exitOK, "pass", "not-stored")
		return out, code
	}
	if to != "check" {
		for _, id := range ids {
			if w := cfg.workspace(id); w != nil && cfg.privateEntry(w) {
				testers, err := cfg.devTesters([]string{id})
				if err != nil {
					eprint("gate stored: " + err.Error())
					return exitFailed
				}
				for _, tid := range testers {
					proof, rc := verify(tid)
					if rc != exitOK || proof["status"] != "pass" || proof["tests_status"] != "pass" || proof["build_status"] != "pass" || proof["class_a"] != "pass" {
						eprint("gate stored: missing matching Go journey build and vet proof for " + tid)
						return exitFailed
					}
				}
			}
		}
	}
	if len(ids) < 2 {
		out, code := verify(a.one("workspace", ""))
		if archive && code == exitOK && !receiptBackedArtifact(out, build, tests, ids[0], sha, tree) {
			if err := cfg.admitWorkspaceTests(cfg.workspace(ids[0]), to, false); err != nil {
				eprint("gate stored: no exact historical artifact proof: " + err.Error())
				return exitFailed
			}
		}
		emit(out)
		return code
	}
	out := M{"commit": sha, "tree": tree, "to": to, "build_digest": buildDigest, "test_digest": testDigest}
	code := combineStored(out, ids, verify)
	emit(out)
	return code
}

// Require the original receipt chain and the same outputs that verify
// just checked against the current artifact seals. No legacy cache-only proof.
func receiptBackedArtifact(out, build, tests M, id, sha, tree string) bool {
	for _, r := range []M{out, build, tests} {
		if r["commit"] != sha || r["tree"] != tree || r["status"] != "pass" {
			return false
		}
	}
	if out["class_a"] != "pass" || out["build_status"] != "pass" || out["tests_status"] != "pass" ||
		str(out, "build_digest") == "" || str(out, "test_digest") == "" || str(out, "preflight_digest") == "" ||
		tests["build_digest"] != out["build_digest"] || build["preflight_digest"] != out["preflight_digest"] {
		return false
	}
	space := resultWorkspace(build, id)
	kept := objs(resultWorkspace(out, id)["stored"])
	if space["status"] != "pass" || len(kept) == 0 {
		return false
	}
	for _, k := range kept {
		if !slices.ContainsFunc(objs(space["steps"]), func(step M) bool {
			return step["status"] == "pass" && step["name"] == k["step"] && step["folder"] == k["folder"] &&
				reflect.DeepEqual(step["sha256"], k["sha256"])
		}) {
			return false
		}
	}
	return true
}

func combineStored(out M, ids []string, verify func(string) (M, int)) int {
	spaces := M{}
	out["workspaces"], out["status"], out["class_a"] = spaces, "pass", "pass"
	out["build_status"], out["tests_status"] = "not-required", "not-required"
	check := out["to"] == "check"
	if !check {
		out["build_status"] = "pass"
	}
	code := exitOK
	for _, id := range ids {
		part, rc := verify(id)
		row := resultWorkspace(part, id)
		if row == nil {
			row = M{"build_status": "missing"}
			rc = max(rc, exitFailed)
		}
		for _, key := range []string{"class_a", "preflight_digest", "tests_status", "status"} {
			row[key] = part[key]
		}
		if row["class_a"] != "pass" {
			out["class_a"] = "none"
		}
		if !check {
			if row["build_status"] != "pass" {
				out["build_status"] = "not-stored"
				rc = max(rc, exitFailed)
			}
			// A legacy cache hit cannot replace a linked test receipt for publication.
			if str(out, "test_digest") == "" {
				row["tests_status"] = "missing"
			}
			switch row["tests_status"] {
			case "pass":
				if out["tests_status"] == "not-required" {
					out["tests_status"] = "pass"
				}
			case "not-required":
			default:
				out["tests_status"] = "not-stored"
				rc = max(rc, exitFailed)
			}
		}
		if rc != exitOK || row["status"] != "pass" {
			row["status"], out["status"] = "not-stored", "not-stored"
			code = max(code, rc, exitFailed)
		}
		spaces[id] = row
	}
	return code
}

func storedSelectors(cfg *Config, ids []string) error {
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || cfg.workspace(id) == nil {
			return fmt.Errorf("unknown workspace %q", id)
		}
		if seen[id] {
			return fmt.Errorf("duplicate workspace %q", id)
		}
		seen[id] = true
	}
	return nil
}

func resultWorkspace(doc M, id string) M {
	spaces, _ := doc["workspaces"].(M)
	row, _ := spaces[id].(M)
	return row
}

// The top-level receipt applies to this run; carried rows may have their own.
func admittedPreflight(build M, id string) (string, string) {
	if digest := str(resultWorkspace(build, id), "preflight_digest"); digest != "" {
		receipts, _ := build["preflight_receipts"].(M)
		return digest, str(receipts, digest)
	}
	return str(build, "preflight_digest"), str(build, "preflight_receipt")
}

// verifiedPreflight validates the exact bytes bound by this workspace's build.
func verifiedPreflight(build M, id, tree string) (string, M, bool) {
	if storedBuildStatus(build, tree, "") == "missing" {
		return "", nil, false
	}
	digest, receipt := admittedPreflight(build, id)
	body := []byte(receipt)
	var doc M
	valid := digest != "" && sha256Hex(body) == digest && json.Unmarshal(body, &doc) == nil &&
		str(doc, "schema") == "rustright.preflight/1" && str(doc, "tree") == tree && str(doc, "status") == "pass" &&
		(id == "" || slices.Contains(strs(doc["named"]), id))
	return digest, doc, valid
}

func storedBuildStatus(doc M, tree, workspace string) string {
	status := str(either(workspace != "", resultWorkspace(doc, workspace), doc), "status")
	return either(str(doc, "schema") == "rustright.build/1" && str(doc, "tree") == tree && (status == "pass" || status == "fail"), status, "missing")
}

// OD-10: validate linked receipt structure and selected outcomes; nil required checks structure only.
func linkedTestsStatus(doc M, tree, buildDigest string, required map[string]string, rosters ...map[string][2]int) string {
	raw, _ := doc["outcomes"].([]any)
	typed, _ := doc["outcomes"].([]M)
	bound := str(doc, "schema") == testReceiptSchema && str(doc, "tree") == tree && buildDigest != "" && str(doc, "build_digest") == buildDigest
	rows := objs(either(bound, doc["outcomes"], nil))
	if !bound || raw == nil && typed == nil || raw != nil && len(raw) != len(rows) || slices.ContainsFunc(typed, func(row M) bool { return row == nil }) {
		return "missing"
	}
	status, seen := "pass", map[string]bool{}
	for _, row := range rows {
		key := str(row, "workspace") + "\x00" + str(row, "name")
		want, needed := required[key]
		got := str(row, "status")
		n, _ := strconv.Atoi(strings.TrimPrefix(str(row, "name"), "test:"))
		if str(row, "workspace") == "" || n < 1 || stepName("test", n-1) != str(row, "name") || needed && (seen[key] || got == "pass" && (want == "" || str(row, "key") != want)) {
			return "missing"
		}
		if !needed && len(rosters) == 0 {
			continue
		}
		if len(rosters) != 0 {
			id, roster := str(row, "workspace"), rosters[0]
			roster[id] = [2]int{either(seen[key] || roster[id][0] < 0, -1, roster[id][0]+1), max(roster[id][1], n)}
		}
		seen[key] = true
		if needed && got != "pass" && status == "pass" {
			status = either(got == "fail" || got == "failed" || got == "pending" || got == "cancelled", got, "missing")
		}
	}
	return either(required != nil && len(seen) != len(required), "missing", status)
}

func repoFromArgs(pos []string) (string, error) {
	abs, _ := filepath.Abs(pathArg(pos))
	return toplevel(abs, 0)
}

func requestedCommit(a *parsed) (repo, sha string, err error) {
	if repo, err = repoFromArgs(a.pos); err != nil {
		return "", "", refusal{fmt.Sprintf("not a git repository: %v", err)}
	}
	if sha, err = filesAsked(repo, a.one("commit", ""), 0); err != nil {
		return "", "", refusal{fmt.Sprintf("no such commit: %v", err)}
	}
	return repo, sha, nil
}

// inspectSteps deterministically lists a commit’s checks and steps without gate home or service; the in-process check has an empty cmd.
func inspectSteps(a *parsed) int {
	repo, sha, err := requestedCommit(a)
	if err != nil {
		eprint(err.Error())
		return exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha)
	if err != nil {
		printJSON(M{"commit": sha, "error": err.Error()})
		return exitUsage
	}
	list := func(in []string) []string { return append([]string{}, in...) }
	if err := cfg.admitTestPolicy(a); err != nil {
		return refused(a, err)
	}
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
		base := cmp.Or(os.Getenv("LOCALAPPDATA"), filepath.Join(home, "AppData", "Local"))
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
		exe, err := os.Executable()
		if err == nil {
			var raw []byte
			if raw, err = os.ReadFile(exe); err == nil {
				dst := a.one("to", defaultHostBin())
				if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
					tmp := fmt.Sprintf("%s.tmp.%d", dst, os.Getpid())
					if err = os.WriteFile(tmp, raw, 0o755); err == nil {
						if runtime.GOOS == "windows" {
							_ = os.Remove(dst + ".old")
							_ = os.Rename(dst, dst+".old")
						}
						err = os.Rename(tmp, dst)
						_ = os.Remove(tmp)
					}
				}
			}
		}
		if err != nil {
			eprint(fmt.Sprintf("gate: install-bin: %v", err))
			return exitFailed
		}
	}
	a.show(M{"kind": "gate-version", "status": "complete", "version": version, "commit": gateCommit()}, func(reply M) {
		fmt.Println("simple-gate", reply["version"], reply["commit"])
	})
	return exitOK
}

// The standard commands share one lookup; routes below add lifecycle recording only to staged commands.
var directCommands = map[string]func([]string) int{
	"wait": cmdWait, "status": cmdStatus, "cancel": func(args []string) int { return cancelObserved(args, observeRun, cancelProcess) },
	"campaign": cmdCampaign, "stored": cmdStored, "standard": cmdStandard, "fetch": cmdFetch, "lock": cmdLock,
	"doctor": cmdDoctor, "standin": cmdStandin, "version": cmdVersion,
}

func cliMain(args []string) int {
	if len(args) == 0 {
		fmt.Println(usage)
		return exitUsage
	}
	verb, rest := args[0], args[1:]
	if (slices.Contains(rest, "--help") || slices.Contains(rest, "-h")) && (routes[verb] != nil || directCommands[verb] != nil) {
		fmt.Println(usage) // a verb's help is the usage; it never starts a stage
		return exitOK
	}
	if run := routes[verb]; run != nil {
		var reply M
		if slices.Contains(rest, "--json") {
			stagedJSON = &reply
			defer func() { stagedJSON = nil }()
		}
		code, err := finishForeground(run(rest))
		finishHistory(code)
		if reply != nil {
			if err != nil {
				reply = M{"status": "refused", "error": "could not record the terminal receipt: " + err.Error()}
			}
			printJSON(reply)
		}
		return code
	}
	if run := directCommands[verb]; run != nil {
		return run(rest)
	}
	switch verb {
	case "_detached":
		if len(rest) != 1 {
			return exitUsage
		}
		return runDetached(rest[0])
	case "--version", "-V":
		return cmdVersion(rest)
	case "help", "--help", "-h":
		fmt.Println(usage)
		return exitOK
	}
	eprint(fmt.Sprintf("gate: unknown command %q\n\n%s", verb, usage))
	return exitUsage
}
