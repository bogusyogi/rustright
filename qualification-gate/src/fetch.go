// gate fetch: populate local Cargo and Go dependency caches from a commit's lockfiles, without compiling.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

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
	reply, code := execFetch(absPath, a.one("commit", ""), a.val["workspace"], timeoutS)
	return emitSubcmd("fetch", a, reply, code, printFetch)
}

func execFetch(path, rev string, want []string, timeoutS int) (M, int) {
	ensureHome()
	repo, err := toplevel(path)
	if err != nil {
		return M{"status": "error", "error": "not a git repository: " + err.Error()}, exitUsage
	}
	sha, err := filesAsked(repo, rev)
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
	lock := &OsLock{path: p("builds", rkey, "fetch.lock")}
	if !acquireSoon(lock) {
		return M{"status": "error", "error": "another fetch is already running for this repository"}, exitFailed
	}
	defer lock.release()
	if edited := manifestsEdited(repo, sha); edited != "" {
		return M{"status": "error", "error": edited}, exitUsage
	}
	base := stepEnv(cfg.Env).with("GATE_HOME", home(), "GATE_COMMIT", sha, "GATE_LANE", "fetch",
		"RUSTC_WRAPPER", "", "CARGO_TERM_COLOR", "never")
	runID, deadline := sha[:12]+"-"+newID(), now()+float64(timeoutS)
	results, code := []M{}, exitOK
	once := map[string]string{} // the crates of one Cargo workspace share its Cargo.lock: it is fetched once
	for _, ws := range selected {
		if row, dup := sameLock(once, ws); dup {
			results = append(results, row)
			continue
		}
		row, exitCode := fetchWorkspace(repo, sha, rkey, runID, ws, base, deadline)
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

// manifestsEdited says which files that decide what is fetched are not as the commit has them, or "".
func manifestsEdited(repo, sha string) string {
	tree, err := treeOf(repo, sha)
	if err != nil {
		return err.Error()
	}
	files, err := folderDiffers(repo, tree, "*Cargo.toml", "*Cargo.lock", "*.cargo/config.toml", "*go.mod", "*go.sum")
	if err != nil {
		return err.Error()
	} else if len(files) > 0 {
		return "folder-changed: " + someOf(files) + " not as " + short(sha) + " has them"
	}
	return ""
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

// sameLock answers for a Cargo workspace whose folder, and so whose Cargo.lock, an earlier one in the request had.
func sameLock(once map[string]string, ws *Workspace) (M, bool) {
	if ws.Kind != "" && ws.Kind != "cargo" {
		return nil, false
	}
	if first, ok := once[ws.Dir]; ok {
		return M{"workspace": ws.ID, "kind": "cargo", "status": "skipped", "reason": "same Cargo.lock as " + first}, true
	}
	once[ws.Dir] = ws.ID
	return nil, false
}

// pnpmLockAbove is the nearest folder of the commit, from dir up to the root, that holds a pnpm-lock.yaml; "" if none.
func pnpmLockAbove(repo, sha, dir string) string {
	for at := path.Clean(dir); ; at = path.Dir(at) {
		if _, err := gitRun(repo, nil, "", "cat-file", "-e", sha+":"+path.Join(at, "pnpm-lock.yaml")); err == nil {
			return at
		} else if at == "." || at == "/" {
			return ""
		}
	}
}

// pnpmLockCopy writes the committed files that `pnpm fetch` reads: the lock, pnpm's settings and the patches.
func pnpmLockCopy(repo, sha, at, to string) error {
	names, err := gitRun(repo, nil, "", "ls-tree", "-r", "-z", "--name-only", "--full-tree", sha, "--", path.Join(at, "pnpm-lock.yaml"),
		path.Join(at, "pnpm-workspace.yaml"), path.Join(at, "package.json"), path.Join(at, ".npmrc"), path.Join(at, "patches")+"/")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(strings.Trim(names, "\x00"), "\x00") {
		text, err := gitRun(repo, nil, "", "show", sha+":"+name)
		if err != nil {
			return err
		}
		file := filepath.Join(to, filepath.FromSlash(strings.TrimPrefix(name, either(at == ".", "", at+"/"))))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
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

// goSilent is said of a Go that did not answer. On a Dell with much to do three questions went unanswered for 15 s each, and the build was refused
// for a Go of the wrong version, "" (24 December 2026).
const goSilent, goAnswerS = "go did not start, or gave no answer in time, as on a machine that is too busy. That says nothing of its version: run the gate again", 60.0

func fetchGoBin(toolchain string, env Env, deadline float64) (string, string) {
	realGo := realTool("go")
	if realGo == "" {
		return "", "go is not installed on this machine"
	}
	silent := false
	probe := func(in Env, bin string, args ...string) string {
		left := deadline - now()
		if left <= 0 {
			return ""
		}
		c := exec.Command(bin, args...)
		c.Env = in.with("GOTOOLCHAIN", "local").list()
		quiet(c)
		code, out, ok := capture(c, time.Duration(min(left, goAnswerS)*float64(time.Second)))
		if silent = !ok; ok && code == 0 {
			return strings.TrimSpace(out)
		}
		return ""
	}
	got := probe(env, realGo, "env", "GOVERSION")
	if toolchain == "" || got == toolchain {
		return realGo, ""
	}
	if silent {
		return "", goSilent
	}
	// Check Go's cached toolchain layout (GOMODCACHE/golang.org/toolchain@v0.0.1-<tc>.<os>-<arch>/bin/go).
	var roots []string
	if v := env["GOMODCACHE"]; v != "" {
		roots = append(roots, v)
	}
	for _, in := range []Env{env, env.with("GOMODCACHE", "")} { // and Go's default, where its toolchain switch downloads
		if d := probe(in, realGo, "env", "GOMODCACHE"); d != "" && !slices.Contains(roots, d) {
			roots = append(roots, d)
		}
	}
	rel := filepath.Join("golang.org", "toolchain@v0.0.1-"+toolchain+"."+runtime.GOOS+"-"+runtime.GOARCH, "bin", "go"+exeSuffix)
	for _, root := range roots {
		if cand := filepath.Join(root, rel); isFile(cand) && probe(env, cand, "env", "GOVERSION") == toolchain {
			return cand, ""
		}
	}
	return "", either(silent, goSilent, fmt.Sprintf("workspace pins Go %s; this machine's go is %q", toolchain, got))
}

func fetchWorkspace(repo, sha, rkey, runID string, ws *Workspace, base Env, deadline float64) (M, int) {
	kind := either(ws.Kind != "", ws.Kind, "cargo")
	lockAt := ""
	if kind == "node" {
		if lockAt = pnpmLockAbove(repo, sha, ws.Dir); lockAt == "" {
			return M{"workspace": ws.ID, "kind": kind, "status": "skipped", "reason": "no pnpm-lock.yaml at or above " + ws.Dir}, exitOK
		}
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
		manifest := cargoManifest(repo, ws.Dir)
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
	case "node": // into pnpm's store from a copy of the lock, so that the checkout's node_modules is left alone
		cwd, label = p("state", "fetch-"+runID+"-"+ws.ID), "pnpm fetch"
		defer os.RemoveAll(cwd)
		if err := pnpmLockCopy(repo, sha, lockAt, cwd); err != nil {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "the lock could not be copied: " + err.Error()}, exitFailed
		}
	case "go":
		cwd = filepath.Join(repo, filepath.FromSlash(ws.Dir))
		if !isFile(filepath.Join(cwd, "go.mod")) {
			return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "no go.mod found for workspace " + ws.ID}, exitFailed
		}
		env = env.with("GOCACHE", p("go-build"), "GOMODCACHE", p("go-mod")) // the cache build reads with GOPROXY=off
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
	code, secs, timedOut := runLogged(label, argv != nil, cwd, env, logPath, left, argv...)
	row := M{"workspace": ws.ID, "kind": kind, "seconds": round3(secs), "log": logPath}
	if timedOut {
		row["status"], row["tail"] = "timeout", logTail(logPath)
		return row, exitTimeout
	}
	if code != 0 {
		row["status"], row["exit"], row["tail"] = "fail", code, logTail(logPath)
		return row, exitFailed
	}
	if edited := manifestsEdited(repo, sha); edited != "" {
		row["status"], row["tail"] = "fail", "fetch modified committed files: "+edited
		return row, exitFailed
	}
	row["status"] = "pass"
	return row, exitOK
}

func printFetch(reply M) {
	fmt.Printf("fetch %s (%s): %s\n", short(reply["commit"]), str(reply, "steps_from"), str(reply, "status"))
	if n, ok := num(reply, "uncommitted"); ok && n > 0 {
		fmt.Printf("  note: %.0f uncommitted file(s), none of them a manifest or lock file\n", n)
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
	reply, code := execLock(absPath, a.val["workspace"], a.flag["offline"], timeoutS)
	return emitSubcmd("lock", a, reply, code, printLock)
}

func execLock(path string, want []string, offline bool, timeoutS int) (M, int) {
	ensureHome()
	repo, err := toplevel(path)
	if err != nil {
		return M{"status": "error", "error": "not a git repository: " + err.Error()}, exitUsage
	}
	sha, err := diskID(repo)
	if err != nil {
		return M{"status": "error", "error": "cannot read the files: " + err.Error()}, exitUsage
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
		"RUSTC_WRAPPER", "", "CARGO_TERM_COLOR", "never")
	runID, deadline := sha[:12]+"-"+newID(), now()+float64(timeoutS)
	results, code := []M{}, exitOK
	once := map[string]string{} // the crates of one Cargo workspace share its Cargo.lock: it is locked once
	for _, ws := range selected {
		if row, dup := sameLock(once, ws); dup {
			results = append(results, row)
			continue
		}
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
	code, secs, timedOut := runLogged(label, true, filepath.Dir(manifest), base.with("GATE_WORKSPACE", ws.ID), logPath, left, argv...)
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
