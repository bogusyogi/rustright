// The resident service reads the step list on each request, runs Class A,
// then queues only outstanding broker work.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var stopping atomic.Bool

func watchStopSignals() {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, stopSignals()...)
	go func() {
		<-ch
		stopping.Store(true)
	}()
}

var (
	repoLocks      = map[string]*sync.Mutex{}
	repoLocksGuard sync.Mutex
)

// lockFor: one request at a time per repository, because its checks share
// one check copy. A second request for the same commit then finds every
// pass already stored.
func lockFor(path string) *sync.Mutex {
	key := path
	if repo, err := toplevel(path); err == nil {
		if k, err := repoKey(repo); err == nil {
			key = k
		}
	} else if abs, err := filepath.Abs(path); err == nil {
		key = abs
	}
	repoLocksGuard.Lock()
	defer repoLocksGuard.Unlock()
	if repoLocks[key] == nil {
		repoLocks[key] = &sync.Mutex{}
	}
	return repoLocks[key]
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

func dispatchRequest(req M) M {
	switch str(req, "op") {
	case "ping":
		return serviceIdentity()
	case "fetch":
		path := either(str(req, "path") != "", str(req, "path"), ".")
		waitS, ok := num(req, "timeout")
		timeoutS := either(ok && waitS > 0, int(waitS), 300)
		if giveBack, ok := req["_place"].(func() func()); ok {
			defer giveBack()()
		}
		reply, code := execFetch(path, str(req, "commit"), stringsOf(req["workspaces"]), timeoutS)
		reply["exit_code"] = code
		return reply
	case "lock":
		path := either(str(req, "path") != "", str(req, "path"), ".")
		waitS, ok := num(req, "timeout")
		timeoutS := either(ok && waitS > 0, int(waitS), 300)
		offline, _ := req["offline"].(bool)
		if giveBack, ok := req["_place"].(func() func()); ok {
			defer giveBack()()
		}
		reply, code := execLock(path, stringsOf(req["workspaces"]), offline, timeoutS)
		reply["exit_code"] = code
		return reply
	case "run":
		path := either(str(req, "path") != "", str(req, "path"), ".")
		to := either(str(req, "to") != "", str(req, "to"), "check")
		execTo, wantCI, ok := normalizeTo(to)
		if !ok {
			return M{"status": "error", "error": fmt.Sprintf("unknown stage %q", to)}
		}
		workspaces := stringsOf(req["workspaces"])
		if refused := ciRefused(path, str(req, "commit"), workspaces); wantCI && refused != nil {
			refused["to"] = str(req, "to")
			return refused
		}
		var qa pendingQA
		reply := func() M { // released even if the run panics: a lock left held would stop every later request here
			lock := lockFor(path)
			lock.Lock()
			defer lock.Unlock()
			return planRequest(path, execTo, workspaces, str(req, "commit"), &qa, wantCI)
		}()
		if qa != nil {
			func() {
				// A wait for host outputs must hold neither the repo lock nor a service place.
				if giveBack, ok := req["_place"].(func() func()); ok {
					defer giveBack()()
				}
				qa.finish(reply)
			}()
		}
		if !wantCI {
			return reply
		}
		return finishServiceCI(reply, workspaces, req)
	}
	return M{"status": "error", "error": fmt.Sprintf("unknown request %q", str(req, "op"))}
}

func finishServiceCI(reply M, workspaces []string, req M) M {
	reply["to"] = either(str(req, "to") == "ci-only", "ci-only", "ci")
	status := str(reply, "status")
	// A Go failure must veto dispatch without hiding the jobs already
	// admitted. Collect their results even when QA finished first.
	qaFailed := status == "fail" || status == "timeout"
	if status == "queued" || qaFailed && len(objs(reply["jobs"])) != 0 {
		// Its place is given back while it only waits for its jobs (O7, 11 December: eight requests waiting on CI
		// held every place, and the service answered nothing else).
		if giveBack, ok := req["_place"].(func() func()); ok {
			defer giveBack()()
		}
		waitS, ok := num(req, "timeout")
		deadline, allPassed, results := time.Now().Add(time.Duration(either(ok && waitS > 0, int(waitS), 600))*time.Second), true, []M{}
		jobs := objs(reply["jobs"])
		for i, j := range jobs {
			for jid := str(j, "job"); ; time.Sleep(150 * time.Millisecond) {
				if res := readJSON(p("jobs", jid, "result.json")); res != nil && over(jid) {
					results, allPassed = append(results, res), allPassed && str(res, "status") == "pass"
					break
				}
				if stopping.Load() || time.Now().After(deadline) {
					// Only the asker's wait ended. The jobs go on, each bounded by its own request deadline (G16), and
					// the answer says so: it is not a failure, not an end and never a pass.
					var ids []string
					for _, rest := range jobs[i:] {
						if res := readJSON(p("jobs", str(rest, "job"), "result.json")); res != nil && over(str(rest, "job")) {
							results = append(results, res) // finished meanwhile: its result is given, not "running"
						} else {
							ids = append(ids, str(rest, "job"))
						}
					}
					bounded, unbounded := splitByDeadline(ids, jobDeadline)
					for _, id := range unbounded {
						stopUnbounded(id)
					}
					reply["job_results"] = results
					return stillRunning(reply, bounded, unbounded)
				}
			}
		}
		reply["job_results"] = results
		if qaFailed {
			return reply
		}
		if !allPassed {
			reply["status"] = "fail"
			return reply
		}
		status = "pass"
	}
	if status == "pass" {
		disp := ciDispatch(str(reply, "repo"), str(reply, "commit"), "", workspaces, replyDeadline(reply))
		reply["dispatch"], reply["status"] = disp, disp.Status
		if disp.Status == "dispatched" {
			reply["reason"] = "CI was started and its conclusion has not been observed: this is not a pass (run id " + disp.RunID + ")"
		}
	}
	return reply
}

// jobDeadline is the request deadline a job carries (G16): in the queue while it waits, in its job record once started.
func jobDeadline(id string) (float64, bool) {
	if d, ok := num(readJSON(p("queue", id+".json")), "deadline"); ok {
		return d, true
	}
	return num(readJSON(p("jobs", id, "job.json")), "deadline")
}

// splitByDeadline sorts jobs into those that carry a deadline (id and deadline) and those that carry none.
func splitByDeadline(ids []string, deadlineOf func(string) (float64, bool)) ([]M, []string) {
	bounded, unbounded := []M{}, []string{}
	for _, id := range ids {
		if d, ok := deadlineOf(id); ok {
			bounded = append(bounded, M{"job": id, "deadline": d})
		} else {
			unbounded = append(unbounded, id)
		}
	}
	return bounded, unbounded
}

// stopUnbounded ends a job that has no deadline, by the existing cancellation: out of the queue if it waits, a
// cancel file if it runs. With no deadline nothing else would end it, so it is not left running.
func stopUnbounded(id string) {
	if !cancelQueued(id, "cancelled: it carried no deadline and its asker stopped waiting") && isDir(p("jobs", id)) {
		_ = os.WriteFile(p("jobs", id, "cancel"), nil, 0o644)
	}
}

// stillRunning is the answer when the wait ended before the jobs did. "running" is not a failure and not a pass;
// ask again with `gate status` or the job ids, never submit again.
func stillRunning(reply M, bounded []M, cancelled []string) M {
	reply["status"], reply["running_jobs"], reply["cancelled_jobs"] = "running", bounded, cancelled
	reply["reason"] = "the wait ended while jobs were still running; each ends by its own deadline (deadline is in running_jobs); " +
		"ask for their ids, do not submit again"
	if len(cancelled) > 0 {
		reply["reason"] = str(reply, "reason") + "; jobs with no deadline were cancelled (cancelled_jobs)"
	}
	return reply
}

// gateProtocol is the request/reply contract's version: RightKit's door pins it with the gate's commit and digests.
const gateProtocol = 1

// serviceIdentity is what the running service is, for a client or RightKit's door to compare with what it pins
// (IF-1): its commit and version, the SHA-256 of its own program, the protocol, and the SHA-256 of the floor.
func serviceIdentity() M {
	exe, _ := os.Executable()
	raw, _ := os.ReadFile(exe)
	floor, _ := os.ReadFile(p("floor.json"))
	return M{"status": "ok", "version": version, "gate_commit": gateCommit(), "pid": os.Getpid(), "protocol": gateProtocol,
		"program_sha256": either(len(raw) > 0, sha256Hex(raw), ""), "floor_sha256": either(len(floor) > 0, sha256Hex(floor), "")}
}

func handleRequest(name string, place func() func()) {
	path := p("requests", name)
	rid := strings.TrimSuffix(name, ".req.json")
	req := readJSON(path)
	if req == nil {
		req = M{}
	}
	req["_place"] = place
	var reply M
	func() {
		// one bad request must not stop the service
		defer func() {
			if r := recover(); r != nil {
				reply = M{"status": "error", "error": fmt.Sprintf("gate error: %v", r)}
			}
		}()
		reply = dispatchRequest(req)
	}()
	_ = writeJSON(p("requests", rid+".reply.json"), reply)
	remove(path)
	logLine("gate", fmt.Sprintf("%s %s -> %s", str(req, "op"), str(req, "path"), str(reply, "status")))
}

func pruneRequests(maxAge time.Duration) {
	entries, _ := os.ReadDir(p("requests"))
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > maxAge {
			remove(p("requests", e.Name()))
		}
	}
}

func serve() int {
	ensureHome()
	lock := &OsLock{path: p("state", "gate.lock")}
	if !acquireSoon(lock) {
		eprint("The gate service is already running on this machine.")
		return 3
	}
	defer lock.release()
	watchStopSignals()
	// A request left from before this start may have an asker still waiting:
	// it is answered. Only those older than any wait are removed.
	pruneRequests(time.Hour)
	_ = writeJSON(p("state", "gate.alive"), M{"pid": os.Getpid(), "at": now()})
	logLine("gate", fmt.Sprintf("up pid=%d version=%s", os.Getpid(), version))
	const poll = 50 * time.Millisecond
	seen := map[string]bool{}
	lastPrune, quietSince := time.Now(), time.Now()
	workers := make(chan struct{}, 8)
	for !stopping.Load() {
		entries, _ := os.ReadDir(p("requests"))
		present := map[string]bool{}
		var names []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".req.json") {
				names = append(names, e.Name())
				present[e.Name()] = true
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			quietSince = time.Now()
			go func(name string) {
				workers <- struct{}{}
				held := true
				defer func() {
					if held {
						<-workers
					}
				}()
				handleRequest(name, func() func() { // gives the place back; what it returns takes one again
					<-workers
					held = false
					return func() { workers <- struct{}{}; held = true }
				})
			}(name)
		}
		for name := range seen {
			if !present[name] {
				delete(seen, name)
			}
		}
		if time.Since(lastPrune) > 10*time.Minute {
			pruneRequests(time.Hour)
			lastPrune = time.Now()
		}
		// Answer quickly while busy; sleep longer when nothing is asked.
		time.Sleep(either(time.Since(quietSince) < 30*time.Second, poll, poll*4))
	}
	logLine("gate", "down")
	return 0
}
