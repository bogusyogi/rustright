package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// pendingQA belongs to the request, never to the broker queue.
type pendingQA func(until float64) []M

func (qa pendingQA) finish(reply M) {
	if qa != nil {
		recordGoQA(reply, qa(replyDeadline(reply)))
	}
}

func recordGoQA(reply M, results []M) bool {
	reply["go_qa"] = results
	passed := true
	for _, r := range results {
		if r["status"] == "timeout" {
			reply["status"] = "timeout"
			return false
		}
		if r["status"] != "pass" {
			reply["status"] = "fail"
			passed = false
		}
	}
	return passed
}

// Only wait for producers actually queued by this request. Cached inputs and
// producers outside its scope still require verified storage in stageInputs.
func waitForGoInputs(ws *Workspace, sha string, producers map[string]string, left func() float64) string {
	for _, input := range ws.Inputs {
		id := producers[input.Workspace]
		if id == "" {
			continue
		}
		for {
			if stopping.Load() {
				return "inputs: stopped waiting for " + input.Workspace
			}
			remaining := left()
			if remaining <= 0 {
				return "inputs: deadline passed waiting for " + input.Workspace
			}
			if over(id) && !exists(runningFile(id)) && !exists(testingPath(id)) {
				result := readJSON(p("jobs", id, "result.json"))
				if str(result, "job") != id || str(result, "workspace") != input.Workspace ||
					str(result, "commit") != sha || str(result, "status") != "pass" {
					return fmt.Sprintf("inputs: producer %s job %s did not pass for this commit", input.Workspace, id)
				}
				break
			}
			time.Sleep(time.Duration(min(remaining, 0.1) * float64(time.Second)))
		}
	}
	return ""
}

// goQA runs each Go workspace's tests directly once Class A has passed (G20, Adrian, 13 December: "tests don't block
// compile and are supposed to run outside the comile limts"): plain go test on the exact commit, in a copy of its
// own, with Go's own build and test cache, and outside the gate's queue, compile lane, budgets and pass cache. Only
// Class A comes first. Verify each required output after its producer finishes.
func goQA(repo, sha string, cfg *Config, rkey string, wss []*Workspace, deadline float64, producers map[string]string) []M {
	left := func() float64 { return deadline - now() }
	run := sha[:12] + "-" + newID() // one copy and one log folder per request: two at once never share either
	src := p("builds", rkey, "goqa", run)
	defer os.RemoveAll(src)
	if _, _, err := syncCopy(repo, sha, src, src+".index", nil); err != nil {
		return []M{{"status": "fail", "reason": "could not copy the commit for Go QA: " + err.Error()}}
	}
	defer os.Remove(src + ".index")
	var out []M
	for _, ws := range wss {
		cwd := filepath.Join(src, filepath.FromSlash(ws.Dir))
		// The machine's own Go caches (the user's GOCACHE and GOMODCACHE, never the gate's); read-only from go.sum,
		// no network, no go.work, the toolchain installed.
		env := stepEnv(cfg.Env).with("GOTOOLCHAIN", "local", "GOFLAGS", "-mod=readonly", "GOWORK", "off", "GOPROXY", "off",
			"GATE_COMMIT", sha, "GATE_WORKSPACE", ws.ID)
		why := goReady(ws, cwd, env, left())
		if why == "" {
			why = waitForGoInputs(ws, sha, producers, left)
		}
		if why == "" && len(ws.Inputs) > 0 {
			_, why = stageInputs(repo, sha, cfg, ws, cwd, rkey, left)
		}
		if why != "" {
			out = append(out, M{"workspace": ws.ID, "status": either(left() <= 0, "timeout", "fail"), "reason": why})
			continue
		}
		for n, step := range ws.Tests {
			if left() <= 0 {
				out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "cmd": step.Cmd, "status": "timeout", "reason": "Go QA deadline reached before starting the test"})
				break
			}
			log := p("logs", "goqa", rkey, run, fmt.Sprintf("%s-test-%d.log", ws.ID, n+1))
			_ = os.MkdirAll(filepath.Dir(log), 0o755)
			code, seconds, timedOut := runLogged(step.Cmd, true, cwd, env, log, left(), nil)
			out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "cmd": step.Cmd, "seconds": round3(seconds), "log": log,
				"status": either(timedOut, "timeout", either(code == 0, "pass", "fail"))})
			if timedOut {
				return out
			}
		}
	}
	return out
}
