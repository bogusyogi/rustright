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
	onStopRequest(func() { stopping.Store(true) })
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, stopSignals()...)
	go func() {
		<-ch
		stopping.Store(true)
		noteCancel(stopRunID(), "an interrupt") // a stop asked for by a signal: a kill after it is cancelled, not unknown (six3, 1)
		<-ch
		noteCancel(stopRunID(), "a second signal") // the request names who ended it (P045, 26 December 2026)
		killRun(os.Getpid())                       // a second request ends the tree at once, as the first does after its wait (P246, 26 December 2026)
	}()
}

// stopRunID is the id of the run this process is: a detached child's, or that of a foreground run once it holds its folder ("" before).
func stopRunID() string {
	if detachedID != "" {
		return detachedID
	}
	if held != nil {
		return str(held.rec, "run_id")
	}
	return ""
}

// recordGap is the point between a detached child's read of its record and its write of the pid: a test writes there, as another process would.
var recordGap = func() {}

// cancelFile is the stop request of a run, beside its record: a file of its own, so that a stop never rewrites the record the run writes its end into (six3, 2).
func cancelFile(id string) string { return p("runs", id+".cancel") }

// noteCancel records that a stop was asked for, and by whom (P045, 26 December 2026). It writes only the request's own file: the run's record
// is written by the run alone, so a stop cannot put back a state the run has already ended with (six3, 2).
func noteCancel(id, by string) {
	if id == "" {
		return
	}
	if err := writeBytes(cancelFile(id), []byte(by+"\n")); err != nil { // the stop is not on record: a run that ends then is unknown, not cancelled (attack 21, 2; attack 22, 1)
		eprint("gate: the stop request could not be recorded in run " + id + ": " + err.Error())
	}
}

// stopAsked is whether a stop was asked for: by its request file, or by the flag an older gate wrote into the record.
func stopAsked(id string) bool {
	return isFile(cancelFile(id)) || readJSON(detachFile(id))["cancel_requested"] == true
}

func stringsOf(v any) []string {
	out, _ := v.([]string) // as it is before it has been through a file
	for _, item := range listOf(v) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// routes are the verbs that can be detached, each the function that runs it here.
var routes = map[string]func([]string) int{"preflight": cmdPreflight, "build": cmdBuild, "ci": cmdCI, "remote": cmdRemote}

func detachFile(id string) string { return p("runs", id+".json") }
func stepsOf(id string) string    { return p("runs", id+".steps") }

// endOrphans ends the steps a run started that are still going, when the run itself is gone: each step leads a session of its own, so killing the run alone does not end
// them. A step is ended only if it is still the process that was recorded, by its start time.
func endOrphans(id string) {
	for _, line := range splitLines(readText(stepsOf(id))) {
		pid, start, _ := strings.Cut(line, " ")
		if n, err := strconv.Atoi(pid); err == nil && start != "" && leaderStart(n) == start {
			endGroup(n)
			for end := time.Now().Add(2 * time.Second); leaderStart(n) == start && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			}
		}
	}
}

// stepsLeft names the steps of a run that are still going.
func stepsLeft(id string) string {
	var left []string
	for _, line := range splitLines(readText(stepsOf(id))) {
		pid, start, _ := strings.Cut(line, " ")
		if n, err := strconv.Atoi(pid); err == nil && start != "" && leaderStart(n) == start {
			left = append(left, "process "+pid)
		}
	}
	return strings.Join(left, ", ")
}

func detachLock(id string) string { return p("runs", id+".lock") }

// runState says how an exit code ends a run.
func runState(code int) string {
	return either(code == exitOK, "pass", either(code == exitFailed, "fail", either(code == exitChanged, "changed", "refused")))
}

// startDetached starts the detached child; a test replaces it to make the start fail (P249, 26 December 2026).
var startDetached = spawnDetached

// detachRun starts the route again in a session of its own and gives its run id at once. args are the command's own, --detach included.
func detachRun(route string, a *parsed, args []string) int {
	ensureHome()
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		return refused(a, refusal{fmt.Sprintf("not a git repository: %v", err)})
	}
	sha, err := filesAsked(repo, a.one("commit", ""))
	if err != nil {
		return refused(a, refusal{fmt.Sprintf("no such commit: %v", err)})
	}
	self, err := os.Executable()
	if err != nil {
		return refused(a, err)
	}
	id := newID()
	var child []string
	for _, arg := range args {
		if arg != "--detach" {
			child = append(child, arg)
		}
	}
	if a.one("commit", "") == "" { // the run is of the files as they are now, not as they are when it starts
		child = append(child, "--commit", sha)
	}
	rec := M{"run_id": id, "pinned": a.one("commit", "") == "", "pid": 0, "repo": repo, "commit": sha, "route": route, "state": "running", "status": "running",
		"started_at": time.Now().UTC().Format(time.RFC3339), "log": p("runs", id+".log"), "args": child}
	if err := writeJSON(detachFile(id), rec); err != nil {
		return refused(a, err)
	}
	if _, err := startDetached([]string{self, "_detached", id}, os.Environ()); err != nil {
		recordEnd(rec, "fail", exitFailed, "could not start the run: "+err.Error()) // else its record says running for 10 s (P249, 26 December 2026)
		return refused(a, fmt.Errorf("could not start the run: %v", err))
	}
	if a.flag["json"] {
		printJSON(M{"run_id": id, "state": "running", "commit": sha, "route": route})
	} else {
		fmt.Println(id)
	}
	return exitOK
}

// finishRun records how a run ended, unless it already has an end on record. A run that was asked to stop ended
// cancelled, whatever the code of the process that stopped, unless its steps had all passed: a complete pass stays one (six1, 1).
func finishRun(id, state string, code int, why string) error {
	rec := readJSON(detachFile(id))
	if rec == nil || rec["state"] != "running" {
		return nil
	}
	if stopAsked(id) && state != "pass" {
		state, code, why = "cancelled", exitUsage, either(why != "", why, "cancelled by name")
	}
	rec["state"], rec["status"], rec["exit_code"], rec["finished_at"] = state, state, code, time.Now().UTC().Format(time.RFC3339)
	if why != "" {
		rec["reason"] = why
	}
	if held != nil && detachedID == id {
		rec["commit"] = held.rec["commit"] // of the files it built
	}
	if err := writeJSON(detachFile(id), rec); err != nil { // the run's log says so; a status reads it as unknown, not as a verdict (attack 20, 3)
		eprint("gate: the run's end could not be recorded: " + err.Error())
		return err
	}
	return nil
}

// ended keeps how a run in the foreground ended, for whoever waits for it by its id: `gate wait` knew it only while it ran.
func ended(code int) int {
	if held != nil && held.known {
		state := either(stopping.Load() && code != exitOK, "cancelled", runState(code))
		recordEnd(held.rec, state, either(state == "cancelled", exitUsage, code), "")
	}
	return code
}

// recordEnd writes the end of a run that has no record of being detached.
func recordEnd(run M, state string, code int, why string) {
	rec := maps.Clone(run)
	rec["state"], rec["status"], rec["exit_code"], rec["finished_at"] = state, state, code, time.Now().UTC().Format(time.RFC3339)
	if why != "" {
		rec["reason"] = why
	}
	if err := writeJSON(detachFile(str(run, "run_id")), rec); err != nil { // as finishRun: a run whose end is not written reads as unknown (attack 20, 3)
		eprint("gate: the run's end could not be recorded: " + err.Error())
	}
}

// runDetached is the child: it holds the run's lock for as long as it lives, writes its output to the run's log, runs
// the route, and records the exit code. A child killed outright leaves no end on record and no lock held.
func runDetached(id string) (code int) {
	lock := &OsLock{path: detachLock(id)}
	rec := readJSON(detachFile(id))
	route := routes[str(rec, "route")]
	if rec == nil || route == nil {
		return exitDown
	}
	if !lockFor(lock, 5*time.Second) {
		if lock.err != nil { // a lock that cannot be opened is said as the run's end, not left as running (six2, 1)
			_ = finishRun(id, "fail", exitFailed, "the run's lock cannot be opened: "+lock.err.Error())
		}
		return exitDown
	}
	defer lock.release()
	stepsFile, detachedID, pinned = stepsOf(id), id, rec["pinned"] == true
	recordGap()
	if cur := readJSON(detachFile(id)); cur != nil { // narrowed, not closed (P045, 26 December 2026): a cancel written since the read is kept, but the re-read and the write are not under one lock
		rec = cur
	}
	rec["pid"] = os.Getpid()
	if err := writeJSON(detachFile(id), rec); err != nil { // a run whose pid is not on record cannot be found or stopped: it does not start (attack 24, 4)
		eprint("gate: the run's pid could not be recorded, so the run does not start: " + err.Error())
		return exitFailed
	}
	if log, err := os.OpenFile(str(rec, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		defer log.Close()
		os.Stdout, os.Stderr = log, log
	}
	defer func() {
		if r := recover(); r != nil {
			code = exitFailed
			fmt.Fprintf(os.Stderr, "the run stopped: %v\n", r)
		}
		finishRun(id, runState(code), code, "")
	}()
	return route(stringsOf(rec["args"]))
}

// runStatus is a run's record as it stands now: a run that is still going, or one that ended. A run whose child is gone with no end on record was killed: it is
// cancelled, and what its steps left running is ended. ok is false for an id that is no run's.
func runStatus(id string) (rec M, ok bool) {
	if strings.ContainsAny(id, `/\`) {
		return nil, false
	}
	id = runOf(id)
	for end := time.Now().Add(time.Second); !isFile(detachFile(id)); time.Sleep(50 * time.Millisecond) { // a run in the foreground, by its own id or by that of the job it is in: "no such run", while it ran (Prana, 22 December 2026)
		live := append(liveRuns("running"), liveRuns("asked")...)
		if at := slices.IndexFunc(live, func(rec M) bool { return str(rec, "run_id") == id }); at >= 0 {
			rec = maps.Clone(live[at])
			rec["state"], rec["status"] = "running", "running"
			return rec, true
		} else if time.Now().After(end) { // a run gives up its folder a moment before it writes how it ended
			return nil, false
		}
	}
	rec = readJSON(detachFile(id))
	for end := time.Now().Add(2 * time.Second); rec == nil && time.Now().Before(end); rec = readJSON(detachFile(id)) {
		time.Sleep(50 * time.Millisecond)
	}
	if rec == nil { // corrupt is not running (L111)
		return M{"run_id": id, "state": "unreadable", "status": "fail", "exit_code": float64(exitUsage), "reason": "the run's record cannot be read: " + detachFile(id)}, true
	}
	started, _ := time.Parse(time.RFC3339, str(rec, "started_at"))
	if rec["state"] == "running" { // a lock that cannot be opened is neither held nor free: the state is unknown, and said with its reason (six2, 1)
		if err := lockFaultB(detachLock(id)); err != nil {
			return M{"run_id": id, "state": "unknown", "status": "fail", "exit_code": float64(exitUsage), "reason": "the run's lock cannot be opened: " + err.Error()}, true
		}
	}
	// The child takes the run's lock before it records its pid, so a lock nobody holds is a dead child once there is a pid.
	pid, _ := num(rec, "pid")
	dead := rec["state"] == "running" && !lockHeld(detachLock(id)) && (pid > 0 || time.Since(started) > 10*time.Second)
	if dead && pid == 0 { // a child that has not taken its lock may be only asleep with the machine, or still starting: it has five seconds (attack 20, 6)
		dead = !heldFor(detachLock(id), 5*time.Second)
	}
	if dead { // an end that was never recorded is unknown, not cancelled: only a stop asked for makes it cancelled (attack 20, 3)
		endOrphans(id)
		if err := finishRun(id, "unknown", exitUsage, "the run's process ended and its end was not recorded"); err != nil { // the end is still answered: ended, result unknown (six2, 2)
			return M{"run_id": id, "state": "unknown", "status": "fail", "exit_code": float64(exitUsage), "reason": "the run's process ended; its end could not be recorded: " + err.Error()}, true
		}
		rec = readJSON(detachFile(id))
	}
	return rec, true
}

func printRunStatus(rec M) {
	code, _ := num(rec, "exit_code")
	line := fmt.Sprintf("run %s: %s", str(rec, "run_id"), str(rec, "state"))
	if rec["state"] != "running" {
		line += fmt.Sprintf(" (exit %d)", int(code))
	}
	fmt.Printf("%s  %s %s\n", line, str(rec, "route"), short(rec["commit"]))
	if why := str(rec, "reason"); why != "" {
		fmt.Println("  " + why)
	}
}

// cancelRun stops a run and everything it started: its process is asked to stop, which ends the steps it owns, and
// one that does not end in 20 seconds is killed with its steps. Exit 0 when the run is stopped.
func cancelRun(id string) int {
	rec, _ := runStatus(id)
	if rec["state"] != "running" {
		fmt.Printf("run %s is not running (%s); nothing to cancel\n", id, str(rec, "state"))
		return exitFailed
	}
	noteCancel(id, "the request's owner") // as it is now: the child may have written its pid since runStatus read the record (P045, 26 December 2026)
	pid, _ := num(rec, "pid")
	for end := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		pid, _ = num(readJSON(detachFile(id)), "pid")
	}
	if pid <= 1 { // nothing to ask: the child reads the request before its next step, and the run is not reported cancelled before it ends (attack 20, 2)
		fmt.Printf("run %s has no process yet: it stops before its next step, and is not cancelled until then\n", id)
		return exitFailed
	}
	if goneB(int(pid)) { // it ended by itself before the stop: nothing is cancelled (attack 21, 3)
		fmt.Printf("run %s had ended by itself before the stop: nothing was cancelled\n", id)
		return exitFailed
	}
	asked := stopRun(int(pid)) == nil // a stop that could not be written is not waited for (P050, 26 December 2026)
	for end := time.Now().Add(20 * time.Second); asked && lockHeld(detachLock(id)) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
	}
	if lockHeld(detachLock(id)) {
		killRun(int(pid))
		for end := time.Now().Add(5 * time.Second); lockHeld(detachLock(id)) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		}
	}
	if lockHeld(detachLock(id)) { // it lives and holds its folder: saying it is cancelled would be a lie (attack 20, 4)
		fmt.Printf("run %s still holds its folder after it was killed: it is not cancelled\n", id)
		return exitFailed
	}
	endOrphans(id)
	if readJSON(detachFile(id))["state"] == "pass" { // it passed by itself during the wait: a stop does not make that a cancel (attack 21, 3)
		fmt.Printf("run %s had ended by itself with a pass during the wait: nothing was cancelled\n", id)
		return exitFailed
	}
	if err := finishRun(id, "cancelled", exitUsage, "cancelled by name"); err != nil { // ended, and not recorded as cancelled: the answer says so (six2, 2)
		fmt.Printf("run %s ended after the stop, but its end could not be recorded: %v\n", id, err)
		return exitFailed
	}
	if state := readJSON(detachFile(id))["state"]; state != "cancelled" { // a pass written between the check and the end stays the state (six3, 2)
		fmt.Printf("run %s had ended by itself (%v) before the stop was recorded: nothing was cancelled\n", id, state)
		return exitFailed
	}
	fmt.Printf("cancelled run %s\n", id)
	return exitOK
}

// cancelAsked is whether a stop has been asked for in the run's record: a step looks before it starts (attack 20, 2).
func cancelAsked(id string) bool { return stopAsked(id) }

// lockFor takes a lock, trying for up to the time given: a status question takes it for a moment (attack 20, 5).
func lockFor(lock *OsLock, within time.Duration) bool {
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		if lock.acquire() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// heldFor is whether a lock is held now, or is taken within the time given (attack 20, 6).
func heldFor(path string, within time.Duration) bool {
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		if lockHeld(path) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}
