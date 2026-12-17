// gate fetch: populate local Cargo and Go dependency caches from a commit's lockfiles, without compiling.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

func askOrRun(req M, timeoutS int, local func() (M, int)) (M, int) {
	if alive("gate") {
		res, askCode := ask(req, timeoutS+30)
		if askCode == exitTimeout {
			return M{"status": "timeout", "error": either(str(res, "error") != "", str(res, "error"), "timed out waiting for gate service")}, exitTimeout
		}
		if askCode != exitDown {
			if n, ok := num(res, "exit_code"); ok {
				return res, int(n)
			}
			return res, either(str(res, "status") == "pass", exitOK, either(str(res, "status") == "timeout", exitTimeout, exitFailed))
		}
	}
	return local()
}

func parseTimeoutFlag(raw, cmd string) (int, bool) {
	if raw == "" {
		return 300, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > stepTimeoutS {
		eprint(fmt.Sprintf("gate %s: --timeout must be 1..%d seconds", cmd, stepTimeoutS))
		return 0, false
	}
	return n, true
}

func emitSubcmd(cmd string, a *parsed, reply M, code int, text func(M)) int {
	if msg := str(reply, "error"); msg != "" {
		if a.flag["json"] {
			printJSON(reply)
		} else {
			eprint("gate " + cmd + ": " + msg)
		}
		return code
	}
	a.show(reply, text)
	return code
}

func cmdFetch(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace", "timeout"}, []string{"json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate fetch [path] [--commit SHA] [--workspace ID]... [--json] [--timeout S]")
		return exitUsage
	}
	timeoutS, ok := parseTimeoutFlag(a.one("timeout", ""), "fetch")
	if !ok {
		return exitUsage
	}
	ensureHome()
	absPath, err := filepath.Abs(pathArg(a.pos))
	if err != nil {
		eprint("gate fetch: " + err.Error())
		return exitUsage
	}
	req := M{"op": "fetch", "path": absPath, "commit": a.one("commit", ""), "workspaces": a.val["workspace"], "timeout": timeoutS}
	reply, code := askOrRun(req, timeoutS, func() (M, int) {
		return execFetch(absPath, a.one("commit", ""), a.val["workspace"], timeoutS)
	})
	return emitSubcmd("fetch", a, reply, code, printFetch)
}

func execFetch(path, rev string, want []string, timeoutS int) (M, int) {
	ensureHome()
	if err := ensureCompilerGuards(); err != nil {
		return M{"status": "error", "error": err.Error()}, exitFailed
	}
	repo, err := toplevel(path)
	if err != nil {
		return M{"status": "error", "error": "not a git repository: " + err.Error()}, exitUsage
	}
	sha, err := resolveRev(repo, either(rev != "", rev, "HEAD"))
	if err != nil {
		return M{"status": "error", "error": "no such commit: " + err.Error()}, exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha)
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		return M{"status": "error", "error": fmt.Sprintf("cannot read step list: %v %v", err, kerr)}, exitFailed
	}
	selected, err := selectWorkspaces(cfg, want, sha)
	if err != nil {
		return M{"status": "error", "error": err.Error()}, exitUsage
	}
	changes, _ := dirty(repo)
	reply := M{"repo": repo, "commit": sha, "steps_from": source, "uncommitted": len(changes), "status": "pass", "workspaces": []M{}}
	if len(selected) == 0 {
		return reply, exitOK
	}
	lock := &OsLock{path: p("builds", rkey, "fetch-src.lock")}
	if !acquireSoon(lock) {
		return M{"status": "error", "error": "another fetch is already running for this repository"}, exitFailed
	}
	defer lock.release()
	src := p("builds", rkey, "fetch-src")
	if _, _, err := syncCopy(repo, sha, src, src+".index", nil); err != nil {
		return M{"status": "error", "error": "cannot copy commit: " + err.Error()}, exitFailed
	}
	base := stepEnv(cfg.Env).with("GATE_HOME", home(), "GATE_COMMIT", sha, "GATE_LANE", "fetch",
		"RUSTC_WRAPPER", standinInstalled(), "RUSTDOC", standinInstalled(), "CARGO_TERM_COLOR", "never")
	runID, deadline := sha[:12]+"-"+newID(), now()+float64(timeoutS)
	results, code := []M{}, exitOK
	for _, ws := range selected {
		row, exitCode := fetchWorkspace(repo, sha, rkey, runID, src, ws, base, deadline)
		results = append(results, row)
		if exitCode == exitTimeout {
			if code == exitOK {
				reply["status"], code = "timeout", exitTimeout
			}
			break
		}
		if exitCode != exitOK {
			reply["status"], code = "fail", exitFailed
		}
	}
	reply["workspaces"] = results
	return reply, code
}

func selectWorkspaces(cfg *Config, want []string, sha string) ([]*Workspace, error) {
	if len(want) == 0 {
		out := make([]*Workspace, len(cfg.Workspaces))
		for i := range cfg.Workspaces {
			out[i] = &cfg.Workspaces[i]
		}
		return out, nil
	}
	for _, id := range want {
		if cfg.workspace(id) == nil {
			return nil, fmt.Errorf("unknown workspace %q at %s", id, sha[:min(len(sha), 10)])
		}
	}
	var out []*Workspace
	for i := range cfg.Workspaces {
		if slices.Contains(want, cfg.Workspaces[i].ID) {
			out = append(out, &cfg.Workspaces[i])
		}
	}
	return out, nil
}

func cargoManifest(src, dir string) string {
	base := filepath.Join(src, filepath.FromSlash(dir))
	for _, rel := range []string{"Cargo.toml", filepath.Join("src-tauri", "Cargo.toml")} {
		if p := filepath.Join(base, rel); isFile(p) {
			return p
		}
	}
	return ""
}

func fetchGoBin(toolchain string, env Env, deadline float64) (string, string) {
	realGo := realTool("go")
	if realGo == "" {
		return "", "go is not installed on this machine"
	}
	probe := func(bin string, args ...string) string {
		left := deadline - now()
		if left <= 0 {
			return ""
		}
		c := exec.Command(bin, args...)
		c.Env = env.with("GOTOOLCHAIN", "local").list()
		quiet(c)
		if code, out, ok := capture(c, time.Duration(min(left, 15)*float64(time.Second))); ok && code == 0 {
			return strings.TrimSpace(out)
		}
		return ""
	}
	got := probe(realGo, "env", "GOVERSION")
	if toolchain == "" || got == toolchain {
		return realGo, ""
	}
	// Check Go's cached toolchain layout (GOMODCACHE/golang.org/toolchain@v0.0.1-<tc>.<os>-<arch>/bin/go).
	var roots []string
	if v := env["GOMODCACHE"]; v != "" {
		roots = append(roots, v)
	}
	if d := probe(realGo, "env", "GOMODCACHE"); d != "" && !slices.Contains(roots, d) {
		roots = append(roots, d)
	}
	rel := filepath.Join("golang.org", "toolchain@v0.0.1-"+toolchain+"."+runtime.GOOS+"-"+runtime.GOARCH, "bin", "go"+exeSuffix)
	for _, root := range roots {
		if cand := filepath.Join(root, rel); isFile(cand) && probe(cand, "env", "GOVERSION") == toolchain {
			return cand, ""
		}
	}
	return "", fmt.Sprintf("workspace pins Go %s; this machine's go is %q", toolchain, got)
}

func fetchWorkspace(repo, sha, rkey, runID, src string, ws *Workspace, base Env, deadline float64) (M, int) {
	kind := either(ws.Kind != "", ws.Kind, "cargo")
	if kind == "node" {
		return M{"workspace": ws.ID, "kind": kind, "status": "skipped", "reason": "node workspace has no Cargo/Go fetch"}, exitOK
	}
	if deadline-now() <= 0 {
		return M{"workspace": ws.ID, "kind": kind, "status": "timeout", "tail": "fetch deadline reached"}, exitTimeout
	}
	logPath := p("logs", "fetch", rkey, runID, ws.ID+".log")
	env := base.with("GATE_WORKSPACE", ws.ID)
	var cwd, label string
	var argv []string
	switch kind {
	case "cargo":
		manifest := cargoManifest(src, ws.Dir)
		if manifest == "" {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "no Cargo.toml found for workspace " + ws.ID}, exitFailed
		}
		if !isFile(filepath.Join(filepath.Dir(manifest), "Cargo.lock")) {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "no committed Cargo.lock beside " + ws.Dir}, exitFailed
		}
		realCargo := realTool("cargo")
		if realCargo == "" {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "cargo is not installed on this machine"}, exitFailed
		}
		cwd, label, argv = filepath.Dir(manifest), "cargo fetch --locked", []string{realCargo, "fetch", "--locked", "--manifest-path", manifest}
	case "go":
		cwd = filepath.Join(src, filepath.FromSlash(ws.Dir))
		if !isFile(filepath.Join(cwd, "go.mod")) {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "no go.mod found for workspace " + ws.ID}, exitFailed
		}
		for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB", "GONOSUMDB", "GOPRIVATE"} {
			if v := os.Getenv(k); v != "" {
				env[k] = v
			}
		}
		env = env.with("GOTOOLCHAIN", "local", "GOWORK", "off")
		goBin, why := fetchGoBin(ws.Toolchain, env, deadline)
		if why != "" {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": why}, exitFailed
		}
		label, argv = "go mod download", []string{goBin, "mod", "download"}
	default:
		return M{"workspace": ws.ID, "kind": kind, "status": "skipped"}, exitOK
	}
	left := deadline - now()
	if left <= 0 {
		return M{"workspace": ws.ID, "kind": kind, "status": "timeout", "tail": "fetch deadline reached"}, exitTimeout
	}
	code, secs, timedOut := runLogged(label, true, cwd, env, logPath, left, nil, argv...)
	row := M{"workspace": ws.ID, "kind": kind, "seconds": round3(secs), "log": logPath}
	if timedOut {
		row["status"], row["tail"] = "timeout", logTail(logPath)
		return row, exitTimeout
	}
	if code != 0 {
		row["status"], row["exit"], row["tail"] = "fail", code, logTail(logPath)
		return row, exitFailed
	}
	if edited, known := copyDiffers(repo, sha, src, src+".index", true); !known || len(edited) > 0 {
		_, _, _ = syncCopy(repo, sha, src, src+".index", nil)
		row["status"] = "fail"
		row["tail"] = either(!known, "fetch copy integrity could not be verified", "fetch modified committed files: "+strings.Join(edited, ", "))
		return row, exitFailed
	}
	row["status"] = "pass"
	return row, exitOK
}

func printFetch(reply M) {
	fmt.Printf("fetch %s (%s): %s\n", short(reply["commit"]), str(reply, "steps_from"), str(reply, "status"))
	if n, ok := num(reply, "uncommitted"); ok && n > 0 {
		fmt.Printf("  note: %.0f uncommitted file(s) ignored; fetched from committed HEAD only\n", n)
	}
	for _, row := range objs(reply["workspaces"]) {
		sec, _ := num(row, "seconds")
		fmt.Printf("  %-26s %-5s %-7s %.2fs\n", str(row, "workspace"), str(row, "kind"), str(row, "status"), sec)
		if str(row, "status") != "pass" && str(row, "status") != "skipped" {
			if t := str(row, "tail"); t != "" {
				printLines(lastN(splitLines(t), 12))
			}
		}
	}
}

func cmdLock(args []string) int {
	a, err := parseArgs(args, []string{"workspace", "timeout"}, []string{"offline", "json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate lock [path] [--workspace ID]... [--offline] [--json] [--timeout S]")
		return exitUsage
	}
	timeoutS, ok := parseTimeoutFlag(a.one("timeout", ""), "lock")
	if !ok {
		return exitUsage
	}
	ensureHome()
	absPath, err := filepath.Abs(pathArg(a.pos))
	if err != nil {
		eprint("gate lock: " + err.Error())
		return exitUsage
	}
	req := M{"op": "lock", "path": absPath, "workspaces": a.val["workspace"], "offline": a.flag["offline"], "timeout": timeoutS}
	reply, code := askOrRun(req, timeoutS, func() (M, int) {
		return execLock(absPath, a.val["workspace"], a.flag["offline"], timeoutS)
	})
	return emitSubcmd("lock", a, reply, code, printLock)
}

func execLock(path string, want []string, offline bool, timeoutS int) (M, int) {
	ensureHome()
	if err := ensureCompilerGuards(); err != nil {
		return M{"status": "error", "error": err.Error()}, exitFailed
	}
	repo, err := toplevel(path)
	if err != nil {
		return M{"status": "error", "error": "not a git repository: " + err.Error()}, exitUsage
	}
	sha, err := headOf(repo)
	if err != nil {
		return M{"status": "error", "error": "cannot read HEAD: " + err.Error()}, exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha)
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		return M{"status": "error", "error": fmt.Sprintf("cannot read step list: %v %v", err, kerr)}, exitFailed
	}
	selected, err := selectWorkspaces(cfg, want, sha)
	if err != nil {
		return M{"status": "error", "error": err.Error()}, exitUsage
	}
	reply := M{"repo": repo, "commit": sha, "steps_from": source, "offline": offline, "status": "pass", "workspaces": []M{}}
	if len(selected) == 0 {
		return reply, exitOK
	}
	lock := &OsLock{path: p("builds", rkey, "lock.lock")}
	if !acquireSoon(lock) {
		return M{"status": "error", "error": "another lock refresh is already running for this repository"}, exitFailed
	}
	defer lock.release()
	base := stepEnv(cfg.Env).with("GATE_HOME", home(), "GATE_COMMIT", sha, "GATE_LANE", "lock",
		"RUSTC_WRAPPER", standinInstalled(), "RUSTDOC", standinInstalled(), "CARGO_TERM_COLOR", "never")
	runID, deadline := sha[:12]+"-"+newID(), now()+float64(timeoutS)
	results, code := []M{}, exitOK
	for _, ws := range selected {
		row, exitCode := lockWorkspace(repo, rkey, runID, ws, base, offline, deadline)
		results = append(results, row)
		if exitCode == exitTimeout {
			if code == exitOK {
				reply["status"], code = "timeout", exitTimeout
			}
			break
		}
		if exitCode != exitOK {
			reply["status"], code = "fail", exitFailed
		}
	}
	reply["workspaces"] = results
	return reply, code
}

func lockWorkspace(repo, rkey, runID string, ws *Workspace, base Env, offline bool, deadline float64) (M, int) {
	kind := either(ws.Kind != "", ws.Kind, "cargo")
	if kind != "cargo" {
		return M{"workspace": ws.ID, "kind": kind, "status": "skipped", "reason": kind + " workspace uses no Cargo.lock"}, exitOK
	}
	left := deadline - now()
	if left <= 0 {
		return M{"workspace": ws.ID, "kind": kind, "status": "timeout", "tail": "lock deadline reached"}, exitTimeout
	}
	manifest := cargoManifest(repo, ws.Dir)
	if manifest == "" {
		return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "no Cargo.toml found for workspace " + ws.ID}, exitFailed
	}
	realCargo := realTool("cargo")
	if realCargo == "" {
		return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "cargo is not installed on this machine"}, exitFailed
	}
	lockFile := filepath.Join(filepath.Dir(manifest), "Cargo.lock")
	before := fileDigest(lockFile)
	label, argv := "cargo generate-lockfile", []string{realCargo, "generate-lockfile", "--manifest-path", manifest}
	if isFile(lockFile) {
		label, argv = "cargo update --workspace", []string{realCargo, "update", "--workspace", "--manifest-path", manifest}
	}
	if offline {
		label += " --offline"
		argv = append(argv, "--offline")
	}
	logPath := p("logs", "lock", rkey, runID, ws.ID+".log")
	code, secs, timedOut := runLogged(label, true, filepath.Dir(manifest), base.with("GATE_WORKSPACE", ws.ID), logPath, left, nil, argv...)
	relLock, _ := filepath.Rel(repo, lockFile)
	row := M{"workspace": ws.ID, "kind": kind, "lockfile": filepath.ToSlash(relLock), "changed": fileDigest(lockFile) != before, "seconds": round3(secs), "log": logPath}
	if timedOut {
		row["status"], row["tail"] = "timeout", logTail(logPath)
		return row, exitTimeout
	}
	if code != 0 {
		row["status"], row["exit"], row["tail"] = "fail", code, logTail(logPath)
		return row, exitFailed
	}
	row["status"] = "pass"
	return row, exitOK
}

func printLock(reply M) {
	fmt.Printf("lock %s (%s): %s\n", short(reply["commit"]), str(reply, "steps_from"), str(reply, "status"))
	for _, row := range objs(reply["workspaces"]) {
		sec, _ := num(row, "seconds")
		note := ""
		if ch, ok := row["changed"].(bool); ok {
			note = either(ch, " [updated]", " [unchanged]")
		}
		fmt.Printf("  %-26s %-5s %-7s %.2fs%s\n", str(row, "workspace"), str(row, "kind"), str(row, "status"), sec, note)
		if str(row, "status") != "pass" && str(row, "status") != "skipped" {
			if t := str(row, "tail"); t != "" {
				printLines(lastN(splitLines(t), 12))
			}
		}
	}
}
