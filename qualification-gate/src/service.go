// The gate service: always on, and the only door to the broker.
//
// It answers requests dropped into the requests folder. It runs Class A
// itself, keeps the cache, and queues for the broker only what still has to
// compile, after Class A has passed. It keeps nothing in memory that can go
// stale: the step list is read on every request.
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
		return M{"status": "ok", "version": version, "gate_commit": gateCommit(), "pid": os.Getpid()}
	case "run":
		path := either(str(req, "path") != "", str(req, "path"), ".")
		to := either(str(req, "to") != "", str(req, "to"), "check")
		execTo, wantCI, ok := normalizeTo(to)
		if !ok {
			return M{"status": "error", "error": fmt.Sprintf("unknown stage %q", to)}
		}
		workspaces := stringsOf(req["workspaces"])
		if refused := ciRefused(path, str(req, "commit")); wantCI && refused != nil {
			return refused
		}
		lock := lockFor(path)
		lock.Lock()
		reply := pipelineRun(path, execTo, workspaces, str(req, "commit"))
		lock.Unlock()
		if !wantCI {
			return reply
		}
		return finishServiceCI(reply, workspaces, req)
	}
	return M{"status": "error", "error": fmt.Sprintf("unknown request %q", str(req, "op"))}
}

func finishServiceCI(reply M, workspaces []string, req M) M {
	reply["to"] = "ci"
	status := str(reply, "status")
	if status == "queued" {
		// Its place is given back while it only waits for its jobs (O7, 11 December: eight requests waiting on CI
		// held every place, and the service answered nothing else).
		if giveBack, ok := req["_place"].(func() func()); ok {
			defer giveBack()()
		}
		waitS, ok := num(req, "timeout")
		deadline, allPassed, results := time.Now().Add(time.Duration(either(ok && waitS > 0, int(waitS), 600))*time.Second), true, []M{}
		for _, j := range objs(reply["jobs"]) {
			for jid := str(j, "job"); ; time.Sleep(150 * time.Millisecond) {
				if res := readJSON(p("jobs", jid, "result.json")); res != nil && over(jid) {
					results, allPassed = append(results, res), allPassed && str(res, "status") == "pass"
					break
				}
				if stopping.Load() || time.Now().After(deadline) {
					reply["status"] = "timeout"
					return reply
				}
			}
		}
		reply["job_results"] = results
		if !allPassed {
			reply["status"] = "fail"
			return reply
		}
		status = "pass"
	}
	if status == "pass" {
		disp := ciDispatch(str(reply, "repo"), str(reply, "commit"), "", workspaces)
		reply["dispatch"], reply["status"] = disp, either(disp.Status == "dispatched", "pass", disp.Status)
	}
	return reply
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
