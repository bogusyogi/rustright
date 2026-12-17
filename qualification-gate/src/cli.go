// The gate client delegates to the resident service. In one-shot CI mode it drives the broker itself.
package main

import (
	"fmt"
	"gate/internal/sourcecheck"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// version is the gate's version. It is in no cache key.
var version = "0.5.0"

// commit is the gate's own commit, set by `go build -ldflags "-X main.commit=<sha>"`; otherwise it is read from
// what Go records of the build. Every build says "0.5.0", so this is how one installed gate is told from another.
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
)

const usage = `gate: a small gate and broker. Preflight first, then Class B, then the heavy
compiles, one workspace at a time.

  gate run [path] [--to preflight|b|compile|build|package|ci|ci-only] [--commit SHA] [--workspace ID]... [--json] [--timeout S]
                          check the commit at HEAD, queue what still has to compile up to --to, then tests
  gate fetch [path] [--commit SHA] [--workspace ID]... [--json] [--timeout S]
                          download locked Cargo crates and Go modules for the commit's workspaces (no compile)
  gate lock [path] [--workspace ID]... [--offline] [--json] [--timeout S]
                          refresh stale Cargo.lock files in the working tree (no compile)
  gate status [job] [--json]   show the services, the queue and recent jobs, or one job
  gate wait <job>... [--timeout S]   wait for jobs to finish
  gate cancel <job>       stop a job by name, queued or running
  gate serve              run the gate service (always on)
  gate broker             run the broker (always on)
  gate ci [path] [--to preflight|b|compile|build|package|ci|ci-only] [--commit SHA] [--workspace ID]... [--json] [--timeout S]
                          run one request to its end in this process, with its own GATE_HOME
  gate doctor [repo]      show the setup; with a repository, whether its steps can run here
  gate paths [--json]     show engine-owned shared compiler and private output/cache paths
  gate stored [path] [--commit SHA] [--to package] [--workspace ID]
                          what the gate keeps of a commit's outputs, with their SHA-256 (reads only)
  gate trim [--days N]    remove what is older than N days (14): ended jobs, logs,
                          stored results, and workspaces not built in that time
  gate standin install|block|unblock|status
                          the compiler stand-in: install it, and refuse or allow
                          compiles outside the gate
  gate verdict-path [path]   print the Class A verdict path pattern for Legion
  gate selfcheck [src]     check gate source without starting a compiler
  gate version

Exit codes: 0 pass, 1 the code failed, 2 bad request, 3 the gate service is down, 4 timed out.`

type parsed struct {
	pos  []string
	val  map[string][]string
	flag map[string]bool
}

func (a *parsed) one(name, def string) string {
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

// ask drops a request for the gate service and waits for its reply.
func ask(req M, timeoutS int) (M, int) { return askWithProgress(req, timeoutS, "") }

func askWithProgress(req M, timeoutS int, stage string) (M, int) {
	ensureHome()
	if !alive("gate") {
		return nil, exitDown
	}
	if str(req, "op") == "run" || str(req, "op") == "fetch" || str(req, "op") == "lock" { // the running service must be this same gate, or nothing is scheduled (owner, 12 Dec)
		pong, code := ask(M{"op": "ping"}, 15)
		if code == exitTimeout {
			return M{"error": "The gate service did not answer its identity check in 15 s. No run was submitted."}, code
		}
		if code != exitOK {
			return pong, code
		}
		if str(pong, "gate_commit") != gateCommit() || str(pong, "version") != version {
			return M{"status": "refused", "error": fmt.Sprintf("gate-mismatch: the running gate service is %s %s and this gate is %s %s; nothing was scheduled. Install one gate and restart its service",
				str(pong, "version"), either(str(pong, "gate_commit") != "", str(pong, "gate_commit"), "(no commit)"), version, gateCommit())}, exitOK
		}
	}
	rid := newID()
	if err := writeJSON(p("requests", rid+".req.json"), req); err != nil {
		return M{"error": fmt.Sprintf("Cannot write gate %s request: %v. Nothing was submitted.", str(req, "op"), err)}, exitDown
	}
	replyPath := p("requests", rid+".reply.json")
	started := time.Now()
	deadline := started.Add(time.Duration(timeoutS) * time.Second)
	next := started.Add(time.Second)
	if stage != "" {
		fmt.Fprintf(os.Stderr, "Submitted request %s. Waiting for the gate service.\n", rid)
	}
	for at := started; at.Before(deadline); at = time.Now() {
		if reply := readJSON(replyPath); reply != nil {
			remove(replyPath)
			return reply, exitOK
		}
		if stage != "" && !at.Before(next) {
			fmt.Fprintf(os.Stderr, "Request %s: waiting for --to %s (%s elapsed).\n", rid, stage, at.Sub(started).Round(time.Second))
			next = at.Add(10 * time.Second)
		}
		time.Sleep(30 * time.Millisecond)
	}
	return M{"request": rid}, exitTimeout
}

func printSteps(steps []M, indent string) {
	for _, step := range steps {
		status := str(step, "status")
		extra := ""
		if s, ok := num(step, "seconds"); ok {
			extra = fmt.Sprintf("  %.1f s", s)
		}
		if why := str(step, "why"); why != "" && (status == "pass" || status == "fail") {
			extra += fmt.Sprintf("  (%s)", why)
		}
		fmt.Printf("%s%-8s %s%s\n", indent, status, str(step, "name"), extra)
		if found, ok := step["cache"].(map[string]any); ok {
			compiled, _ := num(found, "compiled")
			reused, _ := num(found, "reused")
			note := either(str(found, "note") != "", "  ("+str(found, "note")+")", "")
			fmt.Printf("%s         cache: %d compiled, %d reused%s\n", indent, int(compiled), int(reused), note)
			unexpected := objs(found["unexpected"])
			for _, item := range unexpected {
				fmt.Printf("%s         unexpected rebuild: %s: %s\n", indent, str(item, "crate"), str(item, "reason"))
			}
			if len(unexpected) > 0 {
				fmt.Printf("%s         Recorded in logs/cache-anomalies.jsonl for follow-up; build result unaffected.\n", indent)
			}
		}
		if status == "fail" {
			fmt.Printf("%s         log: %s\n", indent, str(step, "log"))
			for _, text := range lastN(splitLines(str(step, "tail")), 12) {
				fmt.Printf("%s         %s\n", indent, text)
			}
		}
	}
}

func printRun(reply M) {
	status := str(reply, "status")
	if d, ok := reply["dispatch"].(map[string]any); ok { // `gate run --to ci`: the service asked for CI
		defer sayDispatch(false, str(d, "status"), str(d, "workflow"), str(d, "reason"))
	}
	if c := str(reply, "commit"); c != "" {
		fmt.Printf("commit %s  %s\n", short(c), str(reply, "repo"))
	}
	if n, ok := num(reply, "uncommitted"); ok && n > 0 {
		fmt.Printf("note: %d uncommitted change(s) in the working tree are not part of this run\n", int(n))
	}
	if s := str(reply, "steps_from"); s != "" {
		fmt.Printf("steps from %s\n", s)
	}
	switch status {
	case "error", "no-config", "refused":
		fmt.Printf("refused: %s\n", str(reply, "error"))
	case "running", "timeout", "fail":
		if why := either(str(reply, "reason") != "", str(reply, "reason"), str(reply, "error")); why != "" {
			fmt.Printf("%s: %s\n", status, why)
		}
	case "bad-config":
		fmt.Println("refused: the step list has problems:")
		printLines(stringsOf(reply["problems"]))
	}
	if classA, ok := either(reply["class_a"] != nil, reply["class_a"], reply["admission"]).(M); ok && classA != nil {
		c, _ := classA["counts"].(map[string]any)
		if typed, ok := classA["counts"].(ClassACounts); ok { // inside `gate ci` the counts have not been through JSON
			c = map[string]any{"total": typed.Total, "cached": typed.Cached, "ran": typed.Ran, "failed": typed.Failed}
		}
		n := func(key string) int { v, _ := num(c, key); return int(v) }
		seconds, _ := num(classA, "seconds")
		fmt.Printf("%s: %d checks, %d cached, %d ran, %d failed  (%.2f s)\n", either(reply["class_a"] != nil, "Preflight", "Admission"),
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
				for _, line := range lastN(splitLines(str(check, "tail")), 12) {
					fmt.Println("       " + line)
				}
			case "not-run":
				fmt.Printf("  not-run %s (setup failed)\n", str(check, "id"))
			case "pass":
				var notes []string
				if f := str(check, "files"); f != "" {
					notes = append(notes, "files: "+f)
				}
				if w := str(check, "why"); w != "" {
					notes = append(notes, w)
				}
				note := ""
				if len(notes) > 0 {
					note = "  (" + strings.Join(notes, "; ") + ")"
				}
				fmt.Printf("  ran  %s%s\n", str(check, "id"), note)
			}
		}
	}
	printGoFailures(reply)
	if status == "busy" {
		if e := str(reply, "error"); e != "" {
			fmt.Printf("refused: %s\n", e)
		}
		for _, held := range objs(reply["busy"]) {
			fmt.Printf("refused: workspace %s already has job %s %s for commit %s. Nothing was queued.\n"+
				"  Wait for it (gate wait %s), or cancel it and ask again (gate cancel %s).\n",
				str(held, "workspace"), str(held, "job"), str(held, "state"), short(held["commit"]),
				str(held, "job"), str(held, "job"))
		}
	}
	if status == "class-a-failed" {
		fmt.Println("stopped at preflight. Nothing was sent to the broker.")
	}
	for _, name := range stringsOf(reply["cached"]) {
		fmt.Printf("cached: workspace %s (nothing to run)\n", name)
	}
	jobs := objs(reply["jobs"])
	for _, job := range jobs {
		word := either(truthy(job["new"]), "queued", "already queued")
		fmt.Printf("%s: job %s  workspace %s  steps: %s\n", word, str(job, "job"),
			str(job, "workspace"), strings.Join(stringsOf(job["steps"]), " "))
	}
	if len(jobs) > 0 && !alive("broker") && !lockHeld(p("state", "broker.lock")) {
		fmt.Println("warning: the broker is not running, so queued jobs will wait.")
	}
	if status == "pass" {
		fmt.Printf("pass: nothing left to run for --to %s\n", str(reply, "to"))
	}
}

func printGoFailures(reply M) {
	for _, row := range objs(reply["go_qa"]) {
		if row["status"] != "pass" {
			fmt.Printf("Go QA %s  %s %s  %s  %s  %s\n", str(row, "status"), str(row, "workspace"),
				str(row, "name"), str(row, "cmd"), str(row, "reason"), str(row, "log"))
		}
	}
}

func printJSON(v any) { fmt.Print(string(encodeJSON(v))) }

func normalizeTo(to string) (string, bool, bool) {
	if to == "preflight" || to == "ci-only" {
		return "check", to == "ci-only", true
	}
	if to == "compile" || to == "ci" {
		return "build", to == "ci", true
	}
	return to, false, stageIndex(to) >= 0
}

// reportStaleConfig reads the repository's step list, read-only, so a request with a bad flag
// also names what is wrong with the step list. Nothing runs and no job is made.
func reportStaleConfig(args []string) {
	path := "."
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") && a != "--" {
			if !strings.Contains(a, "=") && slices.Contains([]string{"--to", "--commit", "--workspace", "--timeout"}, a) {
				i++
			}
			continue
		}
		path = a
		break
	}
	repo, err := toplevel(path)
	if err != nil {
		return
	}
	sha, err := headOf(repo)
	if err != nil {
		return
	}
	if _, _, err := resolveConfig(repo, sha); err != nil {
		if bad, ok := err.(*ConfigError); ok {
			for _, problem := range bad.Problems {
				eprint(problem)
			}
		}
	}
}

func cmdRun(args []string) int {
	a, err := parseArgs(args, []string{"to", "commit", "workspace", "timeout"}, []string{"json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate run [path] [--to preflight|b|compile|build|package|ci|ci-only] [--commit SHA] [--workspace ID]... [--json] [--timeout S]")
		if err != nil {
			eprint(err.Error())
		}
		reportStaleConfig(args)
		return exitUsage
	}
	execTo, wantCI, ok := normalizeTo(a.one("to", "check"))
	if !ok {
		eprint("gate run: --to must be one of: " + strings.Join(stages, ", ") + ", preflight, compile, ci, ci-only")
		return exitUsage
	}
	timeout, err := strconv.Atoi(a.one("timeout", "600"))
	if err != nil {
		eprint("gate run: --timeout must be a number of seconds")
		return exitUsage
	}
	abs, _ := filepath.Abs(pathArg(a.pos))
	req := M{"op": "run", "path": abs, "to": either(wantCI, a.one("to", "ci"), execTo), "timeout": timeout, "workspaces": nil, "commit": nil}
	if ws := a.val["workspace"]; len(ws) > 0 {
		req["workspaces"] = ws
	}
	if c := a.one("commit", ""); c != "" {
		req["commit"] = c
	}
	stage := ""
	if !a.flag["json"] {
		stage = a.one("to", "preflight")
		fmt.Fprintf(os.Stderr, "gate run --to %s: contacting the gate service for %s at %s.\n", stage, abs, a.one("commit", "HEAD"))
	}
	reply, code := askWithProgress(req, timeout, stage)
	if code != exitOK && str(reply, "error") != "" {
		eprint(str(reply, "error"))
		return code
	}
	switch code {
	case exitDown:
		eprint("The gate service is not running, and nothing runs without it. Start it with: gate serve")
		return exitDown
	case exitTimeout:
		eprint(fmt.Sprintf("No answer in %d s. Do not ask again: "+
			"this request is %s, and `gate status %s` gives its answer.", timeout, str(reply, "request"), str(reply, "request")))
		return exitTimeout
	}
	a.show(reply, printRun)
	switch str(reply, "status") {
	case "pass", "queued", "dispatched": // dispatched: CI started; its hosted conclusion is not a pass here
		return exitOK
	case "class-a-failed", "fail", "refused", "pending", "unbound":
		return exitFailed
	case "timeout", "running": // running: the wait ended, the jobs go on to their deadline
		return exitTimeout
	}
	return exitUsage
}

func jobState(jobID string) M {
	// Observe in transition order: queue -> running -> testing -> durable result.
	state := M{"status": "unknown", "job": jobID}
	if exists(p("queue", jobID+".json")) {
		state["status"] = "queued"
	}
	for _, lane := range []struct{ state, path string }{{"running", runningFile(jobID)}, {"testing", testingPath(jobID)}} {
		if job := readJSON(lane.path); job != nil {
			state = M{"status": lane.state, "job": jobID, "workspace": job["workspace"], "commit": job["commit"], "started": job["started"]}
		}
	}
	if result := readJSON(p("jobs", jobID, "result.json")); result != nil {
		return result
	}
	if state["status"] == "unknown" && isDir(p("jobs", jobID)) {
		state["status"] = "running" // it was started, and a started job always ends in a result
	}
	return state
}

func printJob(state M) {
	line := fmt.Sprintf("job %s: %s", str(state, "job"), str(state, "status"))
	if ws := str(state, "workspace"); ws != "" {
		line += fmt.Sprintf("  workspace %s  commit %s", ws, short(state["commit"]))
	}
	if budget, ok := state["budget"].(map[string]any); ok {
		if jobs, ok := num(budget, "jobs"); ok {
			line += fmt.Sprintf("  jobs %d", int(jobs))
		}
	}
	fmt.Println(line)
	if reason := str(state, "reason"); reason != "" {
		fmt.Println("  " + reason)
	}
	printSteps(objs(state["steps"]), "  ")
}

func namesIn(dir, suffix string) []string {
	names, _ := listNames(dir, suffix)
	return names
}

func listNames(dir, suffix string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	names := []string{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), suffix) {
			names = append(names, strings.TrimSuffix(e.Name(), suffix))
		}
	}
	sort.Strings(names)
	return names, err
}

func up(name string) string { return either(alive(name), "up", "DOWN") }

func cmdStatus(args []string) int {
	a, err := parseArgs(args, nil, []string{"json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate status [job] [--json]")
		return exitUsage
	}
	ensureHome()
	if len(a.pos) == 1 {
		if reply := readJSON(p("requests", a.pos[0]+".reply.json")); reply != nil {
			a.show(reply, printRun) // the answer to a request whose asker stopped waiting
			return exitOK
		}
		state := jobState(a.pos[0])
		if exists(p("requests", a.pos[0]+".req.json")) {
			state["status"] = "checking"
		}
		a.show(state, printJob)
		return exitOK
	}
	running, queued, recent := runningJobs(), namesIn(p("queue"), ".json"), []M{}
	for _, id := range lastN(namesIn(p("jobs"), ""), 5) {
		recent = append(recent, jobState(id))
	}
	if a.flag["json"] { // service: the running service's own identity, for RightKit's door to compare with its pin
		service := M{}
		if alive("gate") {
			if pong, code := ask(M{"op": "ping"}, 10); code == exitOK {
				service = pong
			}
		}
		brokerIdentity := M{} // as it started; "broker" stays the yes/no it has always been
		if alive("broker") {
			if got := readJSON(p("state", "broker.alive")); got != nil {
				delete(got, "at")
				brokerIdentity = got
			}
		}
		printJSON(M{"gate": alive("gate"), "broker": alive("broker"), "running": running, "queued": queued, "recent": recent,
			"service": service, "broker_identity": brokerIdentity, "client": M{"version": version, "gate_commit": gateCommit(), "protocol": gateProtocol}})
		return exitOK
	}
	fmt.Printf("gate service: %s   broker: %s\n", up("gate"), up("broker"))
	for _, job := range running {
		if truthy(job["_unreadable"]) {
			fmt.Printf("running: job %s  (record unreadable)\n", str(job, "id"))
			continue
		}
		fmt.Printf("running: job %s  workspace %s  commit %s\n", str(job, "id"), str(job, "workspace"), short(job["commit"]))
	}
	fmt.Printf("queued: %d\n", len(queued))
	printLines(queued)
	for _, state := range recent {
		printJob(state)
	}
	for _, note := range []struct {
		label string
		fn    func() (int, []string)
	}{{"unexpected rebuilds recorded", auditAlerts}, {"compiles refused outside the gate", standinRefused}} {
		if count, lines := note.fn(); count > 0 {
			fmt.Printf("%s: %d. Latest:\n", note.label, count)
			printLines(lines)
		}
	}
	return exitOK
}

func cmdWait(args []string) int {
	a, err := parseArgs(args, []string{"timeout"}, nil)
	if err != nil || len(a.pos) == 0 {
		eprint("usage: gate wait <job>... [--timeout S]")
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
	worst := exitOK
	for len(pending) > 0 && time.Now().Before(deadline) {
		var still []string
		for _, id := range pending {
			state := jobState(id)
			if s := str(state, "status"); s == "queued" || s == "running" || s == "testing" || (s != "unknown" && !over(id)) {
				still = append(still, id)
				continue
			}
			printJob(state)
			if str(state, "status") != "pass" {
				worst = exitFailed
			}
		}
		pending = still
		if len(pending) > 0 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if len(pending) > 0 {
		eprint("still waiting on: " + strings.Join(pending, " "))
		return exitTimeout
	}
	return worst
}

// cancelQueued takes a job out of the queue and leaves a record, so that a
// cancelled job is never read as a failed one. False when it was not queued.
func cancelQueued(id, reason string) bool {
	job := jobFile(p("queue", id+".json"), id)
	if !remove(p("queue", id+".json")) {
		return false
	}
	finishJob(job, M{"status": "cancelled", "steps": []M{}, "reason": reason}, nil)
	return true
}

// cmdCancel takes a job out of the queue, or stops one that has started.
// It is the only way a running step ends before its cap, and it happens
// only when someone asks for that job by name.
func cmdCancel(args []string) int {
	if len(args) != 1 {
		eprint("usage: gate cancel <job>")
		return exitUsage
	}
	ensureHome()
	id := args[0]
	if cancelQueued(id, "cancelled before it started; nothing ran") {
		fmt.Printf("cancelled queued job %s\n", id)
		return exitOK
	}
	if s := str(jobState(id), "status"); s != "running" && s != "testing" {
		fmt.Printf("job %s is not queued or running; nothing to cancel\n", id)
		return exitFailed
	}
	_ = os.WriteFile(p("jobs", id, "cancel"), []byte(fmt.Sprintf("pid=%d\n", os.Getpid())), 0o644)
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if result := readJSON(p("jobs", id, "result.json")); result != nil {
			if str(result, "status") == "cancelled" {
				fmt.Printf("cancelled running job %s; the step in progress was stopped\n", id)
				return exitOK
			}
			fmt.Printf("job %s finished before the cancel reached it: %s\n", id, str(result, "status"))
			return exitFailed
		}
	}
	fmt.Printf("job %s was asked to stop and has not answered yet\n", id)
	return exitTimeout
}

// cmdCI runs the same admission and runner on an isolated CI home without
// launching resident services. The one-shot scheduler shares dispatch/settle
// and the Cargo jobserver with the resident path.
func cmdCI(args []string) int {
	if os.Getenv("GATE_HOME") == "" {
		eprint("gate ci needs GATE_HOME set to a folder that is this run's own")
		return exitUsage
	}
	a, err := parseArgs(args, []string{"to", "commit", "workspace", "timeout"}, []string{"json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate ci [path] [--to preflight|b|compile|build|package|ci|ci-only] [--commit SHA] [--workspace ID] [--timeout S]")
		return exitUsage
	}
	execTo, wantCI, ok := normalizeTo(a.one("to", "check"))
	if !ok {
		return exitUsage
	}
	timeout, err := strconv.Atoi(a.one("timeout", "86400"))
	if err != nil || timeout <= 0 {
		return exitUsage
	}
	ensureHome()
	gate := &OsLock{path: p("state", "gate.lock")}
	broker := &OsLock{path: p("state", "broker.lock")}
	if !gate.acquire() {
		eprint("gate ci: a gate is already running")
		return exitDown
	}
	defer gate.release()
	if !broker.acquire() {
		eprint("gate ci: a broker is already running")
		return exitDown
	}
	defer broker.release()
	// What a run that was killed left here, with no lock held on it, is closed
	// out. Only a job some runner still holds leaves the home unfinished.
	alive := settle()
	for _, id := range namesIn(p("queue"), ".json") {
		cancelQueued(id, "left in the queue by a gate ci that ended first; nothing ran")
	}
	if len(alive) > 0 || len(testsRunning()) > 0 || len(namesIn(p("queue"), ".json")) > 0 {
		eprint("gate ci: unfinished jobs in this home")
		return exitDown
	}
	// CI always installs the compiler guard in its private home; it does
	// not touch Cargo's global configuration or a live installation.
	if _, err := standinInstall(""); err != nil {
		eprint(err.Error())
		return exitDown
	}
	watchStopSignals() // before Class A: a check this process has running is ended with it
	endOnStop = true
	if refused := ciRefused(pathArg(a.pos), a.one("commit", ""), a.val["workspace"]); wantCI && refused != nil {
		if a.flag["json"] {
			refused["to"] = a.one("to", "ci")
			refused["final"] = "refused"
			printJSON(refused)
		} else {
			fmt.Printf("refused: %s\nNothing ran: CI could not be started for this commit.\n", str(refused, "error"))
		}
		return exitFailed
	}
	var qa pendingQA
	reply := planRequest(pathArg(a.pos), execTo, a.val["workspace"], a.one("commit", ""), &qa, wantCI)
	// The one-shot command drives both the broker and Go. Neither gets a
	// fresh timeout when the other finishes.
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	until := float64(deadline.UnixNano()) / 1e9
	if str(reply, "status") != "queued" && qa != nil {
		recordGoQA(reply, qa(until))
	}
	if wantCI {
		reply["to"] = a.one("to", "ci")
	}
	results := []M{}
	// With --json there is one answer, printed when every job has ended:
	// "final" is never "queued".
	final := func(code int, status string) int {
		if a.flag["json"] {
			reply["final"], reply["results"] = status, results
			printJSON(reply)
		}
		return code
	}
	dispatchCI := func() int {
		disp := ciDispatch(str(reply, "repo"), str(reply, "commit"), "", a.val["workspace"], replyDeadline(reply))
		reply["dispatch"] = disp
		sayDispatch(a.flag["json"], disp.Status, disp.Workflow, disp.Reason)
		if disp.Status != "dispatched" {
			reply["status"] = disp.Status
			return final(exitFailed, disp.Status)
		}
		return final(exitOK, "dispatched")
	}
	if !a.flag["json"] {
		printRun(reply)
	}
	switch str(reply, "status") {
	case "pass":
		if wantCI {
			return dispatchCI()
		}
		return final(exitOK, "pass")
	case "refused":
		if d, ok := reply["dispatch"].(M); ok {
			sayDispatch(a.flag["json"], "refused", str(d, "workflow"), str(d, "reason"))
			return final(exitFailed, "refused")
		}
		return final(exitUsage, "refused")
	case "class-a-failed", "fail":
		return final(exitFailed, "fail")
	case "timeout":
		return final(exitTimeout, "timeout")
	case "queued":
	default:
		return final(exitUsage, "refused")
	}
	pending := map[string]bool{}
	for _, j := range objs(reply["jobs"]) {
		pending[str(j, "job")] = true
	}
	worst := exitOK
	// This process drives the broker. Never wait for an input before dispatching its job.
	var qaDone chan []M
	if qa != nil {
		qaDone = make(chan []M, 1)
		go func() { qaDone <- qa(until) }()
	}
	cancelled := false
	for len(pending) > 0 {
		running := settle()
		_ = testsRunning()
		for id := range pending {
			// Not before its runner has let go and nothing of the job is left
			// in this home: the next request must find it free.
			if result := readJSON(p("jobs", id, "result.json")); result != nil && over(id) && !exists(runningFile(id)) && !exists(testingPath(id)) {
				if results = append(results, result); !a.flag["json"] {
					printJob(result)
				}
				if str(result, "status") != "pass" {
					worst = exitFailed
				}
				delete(pending, id)
			}
		}
		if len(pending) == 0 {
			break
		}
		if !cancelled && (stopping.Load() || time.Now().After(deadline)) {
			cancelled = true
			for id := range pending {
				if !cancelQueued(id, "CI interrupted or timed out") {
					_ = os.WriteFile(p("jobs", id, "cancel"), []byte("CI interrupted or timed out"), 0600)
				}
			}
		}
		if !cancelled && dispatch(running) {
			continue
		}
		time.Sleep(100 * time.Millisecond)
	}
	if qaDone != nil && !recordGoQA(reply, <-qaDone) {
		worst = exitFailed
		if !a.flag["json"] {
			printGoFailures(reply)
		}
	}
	if cancelled || reply["status"] == "timeout" || qaDone != nil && time.Now().After(deadline) {
		reply["status"] = "timeout"
		return final(exitTimeout, "timeout")
	}
	if worst == exitOK && wantCI {
		return dispatchCI()
	}
	return final(worst, either(worst == exitOK, "pass", "fail"))
}

// sayDispatch tells a person what the third command did about CI.
func sayDispatch(quiet bool, status, workflow, reason string) {
	if !quiet && status != "" {
		fmt.Println("CI: " + status + "  " + workflow + either(reason != "", "  ("+reason+")", ""))
	}
}

func cmdDoctor(args []string) int {
	ensureHome()
	if len(args) == 1 {
		return doctorRepo(args[0])
	}
	budget := cargoBudget()
	fmt.Printf("simple-gate %s (Go)\ngate commit: %s\nhome: %s\ngate service: %s\nbroker: %s\ncores: %v   Cargo jobs: %v, one compile at a time on this machine (lane %s, %s)\nbuild folder: %s\n",
		version, gateCommit(), home(), up("gate"), up("broker"), budget["cores"], budget["budget"], laneLock().path,
		either(lockHeld(laneLock().path), "compiling now", "free"), buildDir())
	// The installed program and its digest, to compare with the qualified commit: the install is the build
	// account's own (DECISIONS.md, 12 December), so this is how a swapped gate is seen.
	if self, err := os.Executable(); err == nil {
		raw, _ := os.ReadFile(self)
		fmt.Printf("gate program: %s sha256 %s\n", self, sha256Hex(raw))
	}
	if total, free, ok := memoryMB(); ok {
		fmt.Printf("memory: %.0f MB of %.0f MB free; a job starts beside running tests above %d%% free\n", free, total, int(memoryFloor*100))
	}
	standin := standinPath()
	fmt.Printf("step lists: %s in each commit\nstandard check: %s\nprocess ownership: %s\ncompiler stand-in: %s\ndirect compiles outside gate: %s\n",
		configFile, either(isFile(p("floor.json")), p("floor.json")+" is required of every step list", "none pinned: step lists are not held to one ("+p("floor.json")+")"),
		ownershipMode(), either(standin != "", standin, "not installed (gate standin install)"),
		either(standinBlocking(), "refused", "not blocked (gate standin block)"))
	c := exec.Command("git", "--version")
	quiet(c)
	if out, err := c.Output(); err == nil {
		fmt.Println(strings.TrimSpace(string(out)))
	} else {
		fmt.Println("git: NOT FOUND")
	}
	cargo, err := exec.LookPath("cargo")
	fmt.Printf("cargo on this PATH: %s\n", either(err == nil, cargo, "NOT FOUND"))
	if shim := cargoShim(); shim != "" {
		fmt.Println("PROBLEM: " + shim)
	}
	if runtime.GOOS == "windows" {
		if lld, err := exec.LookPath("lld-link"); err == nil {
			configured := strings.Contains(strings.ToLower(readText(cargoConfig())), "lld-link")
			fmt.Printf("windows fast linker: %s (%s)\n", lld, either(configured, "configured in cargo config", "tip: add [target.x86_64-pc-windows-msvc] linker = \"lld-link.exe\""))
		} else {
			fmt.Println("windows fast linker: lld-link not on PATH (using MSVC link.exe)")
		}
	}
	if w := os.Getenv("RUSTC_WRAPPER"); w != "" {
		fmt.Printf("caller RUSTC_WRAPPER: %s (scrubbed from gate steps automatically)\n", w)
	}
	if self, err := os.Executable(); err == nil {
		fmt.Printf("this program: %s\n", self)
	}
	return exitOK
}

func storedPending(rkey, id, sha string) bool {
	if jobPending(rkey, id, sha) {
		return true
	}
	for _, path := range namesIn(p("state", "testing"), ".json") {
		job := readJSON(p("state", "testing", path+".json"))
		if str(job, "repo_key") == rkey && str(job, "workspace") == id && str(job, "commit") == sha {
			return true
		}
	}
	return false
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
	sha, err := resolveRev(repo, a.one("commit", "HEAD"))
	if err != nil {
		eprint("gate stored: " + err.Error())
		return exitUsage
	}
	to, dispatch, ok := normalizeTo(a.one("to", "package"))
	if !ok || dispatch {
		return exitUsage
	}
	cfg, _, err := resolveConfig(repo, sha)
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		eprint(fmt.Sprintf("gate stored: the step list or the repository cannot be read: %v %v", err, kerr))
		return exitFailed
	}
	if _, why := standardPins(cfg); why != "" {
		eprint("gate stored: " + why)
		return exitFailed
	}
	verdict := readJSON(p("verdicts", rkey, sha+".json"))
	classA := either(str(verdict, "commit") == sha && str(verdict, "repoKey") == rkey && str(verdict, "step_list_sha256") == cfg.digest(), str(verdict, "status"), "none")
	if classA == "pass" && !classAPassed(repo, sha, cfg) {
		classA = "none"
	}
	out, code := M{"commit": sha, "to": to, "class_a": classA}, either(classA == "pass", exitOK, exitFailed)
	spaces := M{}
	for _, ws := range cfg.Workspaces {
		if ids := a.val["workspace"]; len(ids) != 0 && ids[0] != ws.ID {
			continue
		}
		kept, missing := []M{}, []string{}
		if to != "check" && storedPending(rkey, ws.ID, sha) {
			missing, code = append(missing, "pending"), exitFailed
		}
		if to != "check" && ws.Kind == "go" && !goQAPassed(repo, sha, cfg, rkey, &ws) {
			missing, code = append(missing, "go-qa"), exitFailed
		}
		if to == "check" || ws.Kind == "go" && len(ws.Build) == 0 {
			spaces[ws.ID] = M{"stored": kept, "not_stored": missing}
			continue
		}
		steps, err := workspacePlan(repo, sha, cfg, &ws, to, false)
		if err != nil {
			eprint("gate stored: " + err.Error())
			return exitFailed
		}
		for _, step := range steps {
			if len(step.Outputs) == 0 && !step.Run {
				continue
			}
			if s := stored(step); s != nil && !step.Run && outputsStored(step.Key, step.Outputs) { // each file still as stored
				kept = append(kept, s)
			} else {
				missing, code = append(missing, step.Name), exitFailed
			}
		}
		spaces[ws.ID] = M{"stored": kept, "not_stored": missing}
	}
	if len(a.val["workspace"]) != 0 && len(spaces) == 0 {
		eprint(fmt.Sprintf("gate stored: unknown workspace %q at %s", a.val["workspace"][0], sha))
		return exitUsage
	}
	out["workspaces"] = spaces
	printJSON(out)
	return code
}

// doctorRepo is `gate doctor <repo>`: whether the step list at the repository's HEAD can run on this machine,
// every stage: its context, and the programs its steps name.
func doctorRepo(path string) int {
	repo, err := toplevel(path)
	if err != nil {
		eprint("gate doctor: " + err.Error())
		return exitUsage
	}
	sha, err := resolveRev(repo, "HEAD")
	if err != nil {
		eprint("gate doctor: " + err.Error())
		return exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha)
	if err != nil {
		fmt.Printf("%s at %s: the step list cannot be read: %v\n", repo, sha[:12], err)
		return exitFailed
	}
	fmt.Printf("%s at %s, steps from %s\n", repo, sha[:12], source)
	code := exitOK
	if err := cfg.checkContext("package", nil); err != nil {
		fmt.Printf("context: %v\n", err)
		code = exitFailed
	}
	missing := cfg.missingPrograms("package", nil)
	for _, m := range missing {
		fmt.Println("missing: " + m)
	}
	if len(missing) > 0 {
		code = exitFailed
	}
	if code == exitOK {
		fmt.Println("every program the steps name is here, and the machine's context can be read")
	}
	return code
}

// cmdStandin installs the compiler stand-in, and switches the refusal of
// direct compiles on or off.
func cmdStandin(args []string) int {
	if len(args) == 0 || len(args) > 2 {
		eprint("usage: gate standin install|block|unblock|status [binary]")
		return exitUsage
	}
	ensureHome()
	switch args[0] {
	case "install":
		dest, err := standinInstall(either(len(args) == 2, args[len(args)-1], ""))
		if err != nil {
			eprint(err.Error())
			return exitUsage
		}
		fmt.Printf("installed: %s\nPreflight checks and setup steps that try to compile Rust are now refused.\nDirect compiles outside the gate are still allowed. To refuse them: gate standin block\n", dest)
		return exitOK
	case "block", "unblock":
		done, message := setBlocking(args[0] == "block")
		if !done {
			eprint(message)
			return exitUsage
		}
		fmt.Println(either(args[0] == "block",
			"Cargo's config now runs the stand-in: "+message+"\nEvery Rust compile outside the gate is now refused. To undo: gate standin unblock",
			"removed the gate's line from "+message))
		return exitOK
	case "status":
		standin := standinPath()
		count, lines := standinRefused()
		fmt.Printf("stand-in: %s\ndirect compiles outside the gate: %s\nCargo config: %s\ncompiles refused so far: %d\n",
			either(standin != "", standin, "not installed"), either(standinBlocking(), "refused", "not blocked"), cargoConfig(), count)
		printLines(lines)
		return exitOK
	}
	eprint("usage: gate standin install|block|unblock|status [binary]")
	return exitUsage
}

func repoFromArgs(pos []string) (string, error) {
	abs, _ := filepath.Abs(pathArg(pos))
	return toplevel(abs)
}

// cmdVerdictPath prints the value for Legion's ladder.R0.verdict_file.
func cmdVerdictPath(args []string) int {
	ensureHome()
	repo, err := repoFromArgs(args)
	var rkey string
	if err == nil {
		rkey, err = repoKey(repo)
	}
	if err != nil {
		eprint(fmt.Sprintf("not a git repository: %v", err))
		return exitUsage
	}
	fmt.Println(p("verdicts", rkey, "{commit}.json"))
	return exitOK
}

// cmdInspect prints what the gate would decide for a commit, without
// running anything: the step list in force, its id, and whether Class A has
// passed. For the owner and for tests.
func cmdInspect(args []string) int {
	a, err := parseArgs(args, []string{"commit"}, []string{"steps", "no-floor"})
	if err != nil {
		eprint("usage: gate _inspect [--steps] [path] [--commit SHA]")
		return exitUsage
	}
	if a.flag["steps"] {
		return inspectSteps(a)
	}
	ensureHome()
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		eprint(fmt.Sprintf("not a git repository: %v", err))
		return exitUsage
	}
	sha, err := headOf(repo)
	if rev := a.one("commit", ""); err == nil && rev != "" {
		sha, err = resolveRev(repo, rev)
	}
	if err != nil {
		eprint(fmt.Sprintf("no such commit: %v", err))
		return exitUsage
	}
	rkey, _ := repoKey(repo)
	out := M{"repo": repo, "commit": sha, "repo_key": rkey}
	if cfg, source, err := resolveConfig(repo, sha); err != nil {
		out["error"] = err.Error()
	} else {
		out["steps_from"], out["steps_digest"], out["class_a_passed"] = source, cfg.digest(), classAPassed(repo, sha, cfg)
	}
	printJSON(out)
	return exitOK
}

// inspectSteps prints the checks and workspace steps a commit resolves to, as canonical JSON: the same bytes for
// the same commit. It reads the commit only: no service, no gate home and no floor.json, whose standard command is
// this machine's and so is left out (the standard check is listed with an empty cmd).
func inspectSteps(a *parsed) int {
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		eprint(fmt.Sprintf("not a git repository: %v", err))
		return exitUsage
	}
	sha, err := headOf(repo)
	if rev := a.one("commit", ""); err == nil && rev != "" {
		sha, err = resolveRev(repo, rev)
	}
	if err != nil {
		eprint(fmt.Sprintf("no such commit: %v", err))
		return exitUsage
	}
	cfg, source, err := resolveConfigFloor(repo, sha, false)
	if err != nil {
		printJSON(M{"commit": sha, "error": err.Error()})
		return exitOK
	}
	list := func(in []string) []string { return append([]string{}, in...) }
	checks, workspaces := []M{}, []M{}
	for _, c := range cfg.Checks {
		checks = append(checks, M{"id": c.ID, "kind": c.Kind, "dir": c.Dir, "cmd": c.Cmd, "reads": list(c.Reads), "standard": c.Standard})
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

func cliMain(args []string) int {
	if len(args) == 0 {
		fmt.Println(usage)
		return exitUsage
	}
	rest := args[1:]
	switch args[0] {
	case "run":
		return cmdRun(rest)
	case "fetch":
		return cmdFetch(rest)
	case "lock":
		return cmdLock(rest)
	case "selfcheck":
		if len(rest) > 1 {
			return exitUsage
		}
		return either(sourcecheck.Check(pathArg(rest), os.Stdout), exitOK, exitFailed)
	case "status":
		return cmdStatus(rest)
	case "wait":
		return cmdWait(rest)
	case "cancel":
		return cmdCancel(rest)
	case "serve":
		return serve()
	case "broker":
		return brokerServe()
	case "ci":
		return cmdCI(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "paths":
		return cmdPaths(rest)
	case "stored":
		return cmdStored(rest)
	case "trim":
		return cmdTrim(rest)
	case "standin":
		return cmdStandin(rest)
	case "verdict-path":
		return cmdVerdictPath(rest)
	case "_runner":
		if len(rest) != 1 {
			return exitUsage
		}
		return runJob(rest[0])
	case "_inspect":
		return cmdInspect(rest)
	case "authorize":
		return cmdAuthorize(rest)
	case "version", "--version", "-V":
		fmt.Println("simple-gate", version, gateCommit())
		return exitOK
	case "help", "--help", "-h":
		fmt.Println(usage)
		return exitOK
	}
	eprint(fmt.Sprintf("gate: unknown command %q\n\n%s", args[0], usage))
	return exitUsage
}
