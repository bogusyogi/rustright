package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// goQA runs each Go workspace's tests directly once Class A has passed (G20, Adrian, 13 December: "tests don't block
// compile and are supposed to run outside the comile limts"): plain go test on the exact commit, in a copy of its
// own, with Go's own build and test cache, and outside the gate's queue, compile lane, budgets and pass cache. Only
// Class A comes first. Another workspace's stored outputs it takes are staged verified before its tests; one not
// yet stored refuses that workspace, to be asked again once its producer's job has passed.
func goQA(repo, sha string, cfg *Config, rkey string, wss []*Workspace, deadline float64) []M {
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
		if why == "" && len(ws.Inputs) > 0 {
			_, why = stageInputs(repo, sha, cfg, ws, cwd, rkey, left)
		}
		if why != "" {
			out = append(out, M{"workspace": ws.ID, "status": "fail", "reason": why})
			continue
		}
		for n, step := range ws.Tests {
			if left() <= 0 {
				out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "status": "fail", "reason": "over-deadline: the request's time (G16) ran out"})
				break
			}
			log := p("logs", "goqa", rkey, run, fmt.Sprintf("%s-test-%d.log", ws.ID, n+1))
			_ = os.MkdirAll(filepath.Dir(log), 0o755)
			code, seconds, timedOut := runLogged(step.Cmd, true, cwd, env, log, left(), nil)
			out = append(out, M{"workspace": ws.ID, "name": stepName("test", n), "cmd": step.Cmd, "seconds": round3(seconds), "log": log,
				"status": either(code == 0 && !timedOut, "pass", "fail")})
		}
	}
	return out
}
