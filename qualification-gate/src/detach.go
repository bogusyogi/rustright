// --detach, `gate wait` and `gate status` for a run that goes on after the command that started it. A detached run is
// this same gate, started in a session of its own, writing its answer to <GATE_HOME>/runs/<run_id>.json when it ends.
package main

import (
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// detachedID is the run id this process was started under with --detach, or "".
var detachedID string

// pinned is a detached run whose command named no commit: Gate gave it the files of that moment, and like the same run in the foreground it goes on
// with the files as they are when they change before anything is compiled.
var pinned bool

// stopping is set once the run is told to stop (an interrupt, or `gate cancel`); steps and waits end when it is.
var stopping atomic.Bool

func watchStopSignals() {
	endOnStop = true
	onStopRequest(func() { stopping.Store(true) })
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, stopSignals()...)
	go func() {
		<-ch
		stopping.Store(true)
	}()
}

// routes are the verbs that share argument validation and detached execution.
var routes = map[string]func([]string) int{
	"preflight": stageRoute("preflight", []string{"commit", "workspace"}, []string{"dry-run", "json", "detach"}, " --workspace ID... [--dry-run]", cmdPreflight),
	"check":     stageRoute("check", []string{"commit", "workspace"}, []string{"json", "detach"}, " --workspace ID...", cmdCheck),
	"build":     stageRoute("build", []string{"commit", "workspace", "to"}, []string{"json", "detach", "release"}, " [--workspace ID...] [--release] [--to package]", cmdBuild),
	"ci":        stageRoute("ci", []string{"commit", "workspace"}, []string{"json", "detach"}, " --workspace ID...", func(a *parsed) int { return runCI(a, "ci") }),
	"remote":    stageRoute("remote", []string{"commit"}, []string{"json", "detach"}, "", func(a *parsed) int { return runCI(a, "remote") }),
}

func stageRoute(route string, values, flags []string, usage string, run func(*parsed) int) func([]string) int {
	return func(args []string) int {
		a, err := parseArgs(args, values, flags)
		if to := a.one("to", "build"); err != nil || len(a.pos) > 1 || route == "build" && to != "build" && to != "package" {
			eprint("usage: gate " + route + " [repo] [--commit SHA]" + usage + " [--detach] [--json]")
			return exitUsage
		}
		if a.flag["detach"] {
			return detachRun(route, a, args)
		}
		history = beginHistory(route, detachedID, a)
		return run(a)
	}
}

func detachFile(id string) string { return p("runs", id+".json") }
func stepsOf(id string) string    { return p("runs", id+".steps") }

// processBirth keeps legacy wall-only identities exact, but Linux ticks must not depend on their display.
func processBirth(start string) string {
	if ticks, tagged := strings.CutPrefix(start, "ticks:"); tagged {
		n, _, complete := strings.Cut(ticks, "|")
		birth, err := strconv.ParseUint(n, 10, 64)
		return either(complete && err == nil && birth != 0, "ticks:"+n, "")
	}
	return start
}

// ownedSteps reports matching process identities, ending them first only after the run is gone.
func ownedSteps(id string, stop bool) string {
	var left []string
	for _, line := range splitLines(readText(stepsOf(id))) {
		pid, start, _ := strings.Cut(line, " ")
		n, err := strconv.Atoi(pid)
		birth := processBirth(start)
		if err != nil || birth == "" || processBirth(leaderStart(n)) != birth {
			continue
		}
		if stop {
			endGroup(n)
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && processBirth(leaderStart(n)) == birth; time.Sleep(20 * time.Millisecond) {
			}
		}
		if !stop || processBirth(leaderStart(n)) == birth {
			left = append(left, "process "+pid)
		}
	}
	return strings.Join(left, ", ")
}

func detachLock(id string) string   { return p("runs", id+".lock") }
func detachCancel(id string) string { return p("runs", id+".cancel") }

// runState says how an exit code ends a run.
func runState(code int) string {
	return either(code == exitOK, "pass", either(code == exitFailed, "fail", either(code == exitChanged, "changed", "refused")))
}

// detachRun starts the route again in a session of its own and gives its run id at once. args are the command's own, --detach included.
func detachRun(route string, a *parsed, args []string) int {
	ensureHome()
	repo, sha, err := requestedCommit(a)
	if err != nil {
		return refused(a, err)
	}
	self, err := os.Executable()
	if err != nil {
		return refused(a, err)
	}
	id := newID()
	parentHistory := beginHistory(route, id, a)
	defer parentHistory.close()
	child := slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--detach" })
	child = either(len(child) == 0, nil, child)
	if a.one("commit", "") == "" { // the run is of the files as they are now, not as they are when it starts
		child = append(child, "--commit", sha)
	}
	rec := M{"run_id": id, "requester": requester(), "pinned": a.one("commit", "") == "", "pid": 0, "repo": repo, "commit": sha, "route": route, "state": "running", "status": "running",
		"started_at": time.Now().UTC().Format(time.RFC3339), "log": p("runs", id+".log"), "args": child}
	rec["request_id"] = id
	if err := writeJSON(detachFile(id), rec); err != nil {
		return refused(a, err)
	}
	if _, err := spawnDetached([]string{self, "_detached", id}, os.Environ()); err != nil {
		return refused(a, fmt.Errorf("could not start the run: %v", err))
	}
	a.show(M{"run_id": id, "state": "running", "commit": sha, "route": route}, func(reply M) {
		fmt.Println(reply["run_id"])
	})
	return exitOK
}

// finishRun records how a run ended, unless it already has an end on record. A run that was asked to stop ended
// cancelled, whatever the code of the process that stopped.
func finishRun(id, state string, code int, why string) error {
	rec := readJSON(detachFile(id))
	if str(rec, "run_id") != id {
		return fmt.Errorf("run %s has no matching receipt", id)
	}
	if rec["state"] != "running" || rec["status"] != "running" {
		if state == "cancelled" && rec["state"] == "cancelled" && rec["status"] == "cancelled" && rec["exit_code"] == float64(exitUsage) {
			return nil // A late cancellation leaves the terminal receipt intact.
		}
		return fmt.Errorf("run %s has no running receipt", id)
	}
	if rec["cancel_requested"] == true || isFile(detachCancel(id)) {
		rec["cancel_requested"] = true
		state, code, why = "cancelled", exitUsage, either(why != "", why, "cancelled by name")
	}
	if held != nil && detachedID == id {
		rec["commit"] = held.rec["commit"] // of the files it built
	}
	return recordEnd(id, rec, state, code, why)
}

// ended keeps how a run in the foreground ended, for whoever waits for it by its id: `gate wait` knew it only while it ran.
func ended(code int) int {
	code, _ = finishForeground(code)
	return code
}

// A foreground pass requires its terminal receipt to be stored successfully.
func finishForeground(code int) (int, error) {
	if held == nil || !held.known {
		return code, nil
	}
	state := either(stopping.Load() && code != exitOK, "cancelled", runState(code))
	err := recordEnd(str(held.rec, "run_id"), held.rec, state, either(state == "cancelled", exitUsage, code), "")
	if err != nil {
		eprint("gate: could not record the terminal receipt: " + err.Error())
		return either(code == exitOK, exitDown, code), err
	}
	return code, nil
}

// recordEnd writes a terminal receipt without changing the caller's running record.
func recordEnd(id string, run M, state string, code int, why string) error {
	rec := maps.Clone(run)
	rec["state"], rec["status"], rec["exit_code"], rec["finished_at"] = state, state, code, time.Now().UTC().Format(time.RFC3339)
	if why != "" {
		rec["reason"] = why
	}
	if err := writeJSON(detachFile(id), rec); err != nil {
		return err
	}
	history.terminal(id, state, code, rec)
	// Receipt precedes event; a later observer can repair interrupted publication.
	if err := repairCompletion(id, rec); err != nil {
		eprint("gate: completion notification pending: " + err.Error())
	}
	return nil
}

// runDetached is the child: it holds the run's lock for as long as it lives, writes its output to the run's log, runs
// the route, and records the exit code. A child killed outright leaves no end on record and no lock held.
func runDetached(id string) int { return runDetachedPublishing(id, writeJSON) }

func runDetachedPublishing(id string, publish func(string, any) error) (code int) {
	lock := &OsLock{path: detachLock(id)}
	if !lock.acquire() {
		return exitDown
	}
	defer lock.release()
	rec := readJSON(detachFile(id))
	route := routes[str(rec, "route")]
	raw, array := rec["args"].([]any)
	args := strs(raw)
	if str(rec, "run_id") != id || rec["state"] != "running" || rec["status"] != "running" || route == nil || rec["args"] != nil && (!array || len(args) != len(raw)) {
		eprint("gate: detached route was not admitted from " + detachFile(id))
		return exitDown
	}
	if rec["cancel_requested"] == true || isFile(detachCancel(id)) {
		if err := finishRun(id, "cancelled", exitUsage, "cancelled before start"); err != nil {
			eprint("gate: could not record cancellation: " + err.Error())
			return exitDown
		}
		return exitUsage
	}
	rec["pid"] = os.Getpid()
	if err := publish(detachFile(id), rec); err != nil {
		eprint("gate: could not record detached runner: " + err.Error())
		return exitDown
	}
	stepsFile, detachedID, pinned = stepsOf(id), id, rec["pinned"] == true
	if log, err := os.OpenFile(str(rec, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		defer log.Close()
		os.Stdout, os.Stderr = log, log
	}
	defer func() {
		if r := recover(); r != nil {
			code = exitFailed
			fmt.Fprintf(os.Stderr, "the run stopped: %v\n", r)
		}
		defer func() { finishHistory(code) }()
		if err := finishRun(id, runState(code), code, ""); err != nil {
			eprint("gate: could not record the terminal receipt: " + err.Error())
			if code == exitOK {
				code = exitDown
			}
		}
	}()
	return route(args)
}

// observeRun returns a run's record as it stands now: a run that is still going, or one that ended. A run whose child is gone with no end on record was killed: it is
// cancelled, and what its steps left running is ended. ok is false for an id that is no run's.
func observeRun(id string, preferAsked bool) (M, bool, bool) {
	return observeRunUntil(id, preferAsked, time.Now().Add(2*time.Second))
}

func earlierTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// observationPause sleeps only within the caller's remaining observation budget.
func observationPause(deadline time.Time) bool {
	left := time.Until(deadline)
	if left <= 0 {
		return false
	}
	time.Sleep(min(50*time.Millisecond, left))
	return true
}

func observeRunUntil(id string, preferAsked bool, deadline time.Time) (rec M, foreground, ok bool) {
	if id == "" || strings.ContainsAny(id, `/\`) {
		return nil, false, false
	}
	for end := time.Now().Add(time.Second); !isFile(detachFile(id)); { // a run in the foreground, by its own id or by that of the job it is in: "no such run", while it ran (Prana, 22 December 2026)
		live := append(liveRuns(either(preferAsked, "asked", "running")), liveRuns(either(preferAsked, "running", "asked"))...)
		if at := slices.IndexFunc(live, func(rec M) bool { return str(rec, "run_id") == id }); at >= 0 {
			rec = maps.Clone(live[at])
			rec["state"], rec["status"] = "running", "running"
			return rec, true, true
		}
		if !observationPause(earlierTime(end, deadline)) {
			return nil, false, false
		}
	}
	rec = readJSON(detachFile(id))
	for rec == nil && observationPause(deadline) {
		rec = readJSON(detachFile(id))
	}
	n, hasExit := num(rec, "exit_code")
	state, code := str(rec, "state"), int(n)
	if str(rec, "run_id") != id || str(rec, "status") != state || state != "running" && (!hasExit || n < 0 || n > 1<<31-1 || n != float64(code) || state != runState(code) && !(state == "cancelled" && code == exitUsage)) { // corrupt is not running (L111)
		return M{"run_id": id, "state": "unreadable", "status": "fail", "exit_code": float64(exitUsage), "reason": "the run's record cannot be read: " + detachFile(id)}, false, true
	}
	started, _ := time.Parse(time.RFC3339, str(rec, "started_at"))
	// The child takes the run's lock before it records its pid, so a lock nobody holds is a dead child once there is a pid.
	lock := &OsLock{path: detachLock(id)}
	if pid, _ := num(rec, "pid"); rec["state"] == "running" && (pid > 0 || time.Since(started) > 10*time.Second) && lock.acquire() {
		defer lock.release()
		if ownedSteps(id, true) == "" {
			finishRun(id, "cancelled", exitUsage, "the run's process ended without a result")
			rec = readJSON(detachFile(id))
		}
	}
	if lock.err != nil {
		return M{"run_id": id, "state": "unreadable", "status": "fail", "exit_code": float64(exitUsage), "reason": "the run's lock cannot be read: " + lock.err.Error()}, false, true
	}
	if rec["state"] != "running" {
		if err := repairCompletion(id, rec); err != nil {
			eprint("gate: completion notification pending: " + err.Error())
		}
	}
	return rec, false, true
}

func printRunStatus(rec M) {
	code, _ := num(rec, "exit_code")
	line := fmt.Sprintf("run %s: %s", str(rec, "run_id"), str(rec, "state"))
	if rec["state"] != "running" {
		line += fmt.Sprintf(" (exit %d)", int(code))
	}
	fmt.Printf("%s  %s %s  requester %s\n", line, str(rec, "route"), short(rec["commit"]), requesterOf(rec))
	if why := str(rec, "reason"); why != "" {
		fmt.Println("  " + why)
	}
}

func cancelProcess(pid int, held func() bool) bool {
	if pid > 1 {
		for attempt, signal := range []func(int){stopRun, killRun} {
			if !held() {
				return true
			}
			signal(pid)
			budget := either(attempt == 0, 20*time.Second, 5*time.Second)
			for end := time.Now().Add(budget); time.Now().Before(end) && held(); time.Sleep(100 * time.Millisecond) {
			}
		}
	}
	return !held()
}

// cancelObserved stops a named run and its owned steps. A run still held after 20 seconds is killed.
func cancelObserved(args []string, observe func(string, bool) (M, bool, bool), process func(int, func() bool) bool) int {
	if len(args) != 1 {
		eprint("usage: gate cancel <run_id>")
		return exitUsage
	}
	ensureHome()
	label, id := args[0], runOf(args[0])
	rec, foreground, ok := observe(id, true)
	if !ok {
		eprint("gate cancel: no such run: " + label)
		return exitUsage
	}
	if foreground {
		return cancelAnswer(label, cancelForeground(id, rec))
	}
	if rec["state"] != "running" {
		fmt.Printf("run %s is not running (%s); nothing to cancel\n", label, str(rec, "state"))
		return exitFailed
	}
	if err := writeBytes(detachCancel(id), nil); err != nil {
		eprint("gate cancel: could not record the request: " + err.Error())
		return exitFailed
	}
	lock := &OsLock{path: detachLock(id)}
	var pid float64
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		rec = readJSON(detachFile(id))
		if pid, _ = num(rec, "pid"); str(rec, "run_id") != id || rec["state"] != "running" || rec["status"] != "running" || pid != 0 || !lockHeld(lock.path, true) || !time.Now().Before(end) {
			break
		}
	}
	if str(rec, "run_id") != id || rec["state"] == "running" && (rec["status"] != "running" || pid > 1 && (pid > 1<<31-1 || pid != float64(int(pid)) || !process(int(pid), func() bool { return lockHeld(lock.path, true) }))) || !lock.acquire() {
		return cancelAnswer(label, false)
	}
	defer lock.release()
	if ownedSteps(id, true) != "" {
		return cancelAnswer(label, false)
	}
	if err := finishRun(id, "cancelled", exitUsage, "cancelled by name"); err != nil {
		eprint("gate cancel: could not record cancellation: " + err.Error())
		return cancelAnswer(label, false)
	}
	rec = readJSON(detachFile(id))
	return cancelAnswer(label, str(rec, "run_id") == id && rec["state"] == "cancelled" && rec["status"] == "cancelled" && rec["exit_code"] == float64(exitUsage))
}

func cancelAnswer(label string, stopped bool) int {
	if !stopped {
		eprint("gate cancel: requested but not confirmed: " + label)
		return exitFailed
	}
	fmt.Printf("cancelled run %s\n", label)
	return exitOK
}
