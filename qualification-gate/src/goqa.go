package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// A completion record lets stored check Go QA. It never lets a run skip Go QA.
// Give each attempt its own result so a slower, older attempt cannot overwrite a newer one.
func goQARecord(rkey, sha, id string) string {
	return p("verdicts", rkey, sha, "qa-"+digestOf(id)+".json")
}
func goQAPassed(repo, sha string, cfg *Config, rkey string, ws *Workspace) bool {
	at := goQARecord(rkey, sha, ws.ID)
	attempt := str(readJSON(at), "run")
	refs, err := inputRefs(repo, sha, cfg, ws)
	if attempt == "" || err != nil {
		return false
	}
	checked := map[string]bool{}
	for _, ref := range refs {
		if ref.Sha256 == "" || storedPending(rkey, ref.Workspace, sha) {
			return false
		}
		if !checked[ref.Workspace] {
			steps, err := workspacePlan(repo, sha, cfg, cfg.workspace(ref.Workspace), "package", false)
			if err != nil {
				return false
			}
			for _, step := range steps {
				if step.Class == "test" && step.Run {
					return false
				}
			}
			checked[ref.Workspace] = true
		}
	}
	return str(readJSON(at+"."+digestOf(attempt)), "passed") == digestOf([]any{cfg.digest(), refs}) && str(readJSON(at), "run") == attempt
}

// G20 runs Go QA on the admitted commit outside the broker, using Go's own caches.
func goQA(repo, sha string, cfg *Config, rkey string, wss []*Workspace, deadline float64, producers map[string]string) []M {
	left := func() float64 { return deadline - now() }
	run := sha[:12] + "-" + newID() // one copy and one log folder per request: two at once never share either
	for _, ws := range wss {
		if err := writeJSON(goQARecord(rkey, sha, ws.ID), M{"run": run}); err != nil {
			return []M{{"status": "fail", "reason": err.Error()}}
		}
	}
	if standinPath() == "" || slices.ContainsFunc(nativeTools, func(name string) bool { return !isFile(filepath.Join(nativeDir(), name+exeSuffix)) }) {
		return []M{{"status": "fail", "reason": "Go QA needs the installed compiler guards to reject hidden product builds; run gate standin install (copies the prebuilt gate only, no Rust toolchain or compilation)"}}
	}
	src := p("builds", rkey, "goqa", run)
	defer os.RemoveAll(src)
	if _, _, err := syncCopy(repo, sha, src, src+".index", nil); err != nil {
		return []M{{"status": "fail", "reason": "could not copy the commit for Go QA: " + err.Error()}}
	}
	defer os.Remove(src + ".index")
	// Go hashes the package directory unless -trimpath replaces it with module identity.
	// Keep the request copies private and let Go reuse the compiled packages across them.
	base := stepEnv(cfg.Env).with("GOTOOLCHAIN", "local", "GOFLAGS", "-mod=readonly -trimpath", "GOWORK", "off", "GOPROXY", "off", "GATE_COMMIT", sha,
		"GATE_HOME", home(), "GATE_LANE", "go-qa", "RUSTC_WRAPPER", standinInstalled(), "RUSTDOC", standinInstalled())
	// RUSTC_WRAPPER covers Cargo. A Go test can also start rustc directly.
	tools := src + ".tools"
	defer os.RemoveAll(tools)
	if err := copyFile(standinInstalled(), filepath.Join(tools, "rustc"+exeSuffix)); err != nil {
		return []M{{"status": "fail", "reason": "could not install the Go QA rustc guard: " + err.Error()}}
	}
	base["PATH"] = tools + string(os.PathListSeparator) + base["PATH"]
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		if value := os.Getenv(key); value != "" {
			base[key] = value
		}
	}
	var out []M
	for _, ws := range wss {
		cwd := filepath.Join(src, filepath.FromSlash(ws.Dir))
		env := base.with("GATE_WORKSPACE", ws.ID)
		why := goReady(ws, cwd, env, left())
		if why == "" {
			why = waitForGoInputs(ws, sha, producers, left)
		}
		var refs []inputRef
		if why == "" && len(ws.Inputs) > 0 {
			refs, why = stageInputs(repo, sha, cfg, ws, cwd, rkey, left)
		}
		if why != "" {
			out = append(out, M{"workspace": ws.ID, "status": either(left() <= 0, "timeout", "fail"), "reason": why})
			continue
		}
		passed := len(ws.Tests) > 0
		for n, step := range ws.Tests {
			if left() <= 0 {
				out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "cmd": step.Cmd, "status": "timeout", "reason": "Go QA deadline reached before starting the test"})
				passed = false
				break
			}
			log := p("logs", "goqa", rkey, run, fmt.Sprintf("%s-test-%d.log", ws.ID, n+1))
			_ = os.MkdirAll(filepath.Dir(log), 0o755)
			leaseName := randomHex(16)
			lease := M{"job": "goqa-" + run, "workspace": ws.ID, "commit": sha, "stage": "go-qa", "ops": []string{"go-native"}}
			if err := writeJSON(p("leases", leaseName), lease); err != nil {
				out = append(out, M{"workspace": ws.ID, "status": "fail", "reason": "could not bind Go QA native compiler authority: " + err.Error()})
				passed = false
				continue
			}
			args := words(step.Cmd)
			if args[1] == "test" && !slices.Contains(args, "-json") {
				args = slices.Insert(args, 2, "-json")
			}
			args[0] = realTool("go") // never start the PATH guard as the direct-QA root
			code, seconds, timedOut := runLogged(step.Cmd, true, cwd, env.with("GATE_LEASE", leaseName), log, left(), func(pid int) {
				lease["root"], lease["root_started"] = pid, strconv.FormatInt(started(pid), 10)
				_ = writeJSON(p("leases", leaseName), lease)
			}, args...)
			endLease(leaseName)
			if code == 0 && args[1] == "test" && !testsCompleted(log) {
				code = 1
				if f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0); err == nil {
					fmt.Fprintln(f, "required Go test skipped or no passing test observed")
					f.Close()
				}
			}
			out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "cmd": step.Cmd, "seconds": round3(seconds), "log": log,
				"status": either(timedOut, "timeout", either(code == 0, "pass", "fail"))})
			passed = passed && code == 0
			if timedOut {
				return out
			}
			if code != 0 && len(args) > 1 && args[1] == "vet" {
				break // a failed vet check blocks later compilation; independent test failures are still collected
			}
		}
		if passed {
			if err := writeJSON(goQARecord(rkey, sha, ws.ID)+"."+digestOf(run), M{"passed": digestOf([]any{cfg.digest(), refs})}); err != nil {
				out = append(out, M{"workspace": ws.ID, "status": "fail", "reason": err.Error()})
			}
		}
	}
	return out
}

// go test exits zero when every selected test skips or a filter selects none.
func testsCompleted(log string) bool {
	f, err := os.Open(log)
	if err != nil {
		return false
	}
	defer f.Close()
	seen := false
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var event struct{ Action, Test string }
		if json.Unmarshal(scan.Bytes(), &event) != nil || event.Test == "" {
			continue
		}
		if event.Action == "skip" || event.Action == "fail" {
			return false
		}
		seen = seen || event.Action == "pass"
	}
	return seen && scan.Err() == nil
}
