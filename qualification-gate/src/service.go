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
		return M{"status": "ok", "version": version, "pid": os.Getpid()}
	case "run":
		path := str(req, "path")
		if path == "" {
			path = "."
		}
		to := str(req, "to")
		if to == "" {
			to = "check"
		}
		// One request at a time per repository: a second one waits for the
		// first to answer, then queues behind it (DECISIONS.md G12).
		lock := lockFor(path)
		lock.Lock()
		defer lock.Unlock()
		return pipelineRun(path, to, stringsOf(req["workspaces"]), str(req, "commit"), str(req, "nonce"))
	}
	return M{"status": "error", "error": fmt.Sprintf("unknown request %q", str(req, "op"))}
}

func handleRequest(name string) {
	path := p("requests", name)
	rid := strings.TrimSuffix(name, ".req.json")
	req := readJSON(path)
	if req == nil {
		req = M{}
	}
	var reply M
	sums.Range(func(k, _ any) bool { sums.Delete(k); return true })                         // each request hashes afresh
	fingerprintCache.Range(func(k, _ any) bool { fingerprintCache.Delete(k); return true }) // and takes fingerprints afresh
	var broker []string                                                                     // and keys with the broker's environment
	readJSONInto(p("state", "broker-env.json"), &broker)
	environ = either(len(broker) > 0, func() []string { return broker }, os.Environ)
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
	startHeartbeat("gate")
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
				defer func() { <-workers }()
				handleRequest(name)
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
