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
	n, err := strconv.Atoi(either(raw == "", "300", raw))
	if err != nil || n < 1 || n > stepTimeoutS {
		eprint(fmt.Sprintf("gate %s: --timeout must be 1..%d seconds", cmd, stepTimeoutS))
		return 0, false
	}
	return n, true
}

func cmdFetch(args []string) int { return cmdDependency(args, "fetch") }
func cmdLock(args []string) int  { return cmdDependency(args, "lock") }

func cmdDependency(args []string, lane string) int {
	takes, flags, option := []string{"workspace", "timeout"}, []string{"json"}, "[--offline | --rightkit [--dry-run]]"
	if lane == "fetch" {
		takes, option = append(takes, "commit"), "[--commit SHA]"
	} else {
		flags = append(flags, "offline", "rightkit", "dry-run")
		takes = append(takes, "repair-plan")
	}
	a, err := parseArgs(args, takes, flags)
	if err != nil || len(a.pos) > 1 || len(a.val["repair-plan"]) > 0 && (!a.flag["rightkit"] || !a.flag["dry-run"] || !a.flag["json"] || len(a.val["repair-plan"]) != 1 || !historySHA.MatchString(a.one("repair-plan", ""))) || a.flag["dry-run"] && !a.flag["rightkit"] {
		eprint("usage: gate " + lane + " [path] [--workspace ID]... " + option + " [--json] [--timeout S]")
		return exitUsage
	}
	timeoutS, ok := parseTimeoutFlag(a.one("timeout", ""), lane)
	if !ok {
		return exitUsage
	}
	if a.flag["rightkit"] {
		return lockRightKit(a, timeoutS)
	}
	reply, code := execDependency(pathArg(a.pos), a.one("commit", ""), lane, a.val["workspace"], a.flag["offline"], timeoutS)
	a.show(reply, func(reply M) {
		if msg := str(reply, "error"); msg != "" {
			eprint("gate " + lane + ": " + msg)
		} else {
			printDependency(lane, reply)
		}
	})
	return code
}

func forEach(repo, sha, lane string, selected []*Workspace, reply M, deadline float64, do func(*Workspace, string) (M, int)) (M, int) {
	results, code := []M{}, either(reply["status"] == "timeout", exitTimeout, exitOK)
	passed, failed := map[string]string{}, map[string][]string{} // by lock file: who brought it, and who failed to
	probed := map[string]string{}                                // lock resolution by lane and path, scoped to this request
	for _, ws := range selected {
		row := M{"workspace": ws.ID, "kind": either(ws.Kind != "", ws.Kind, "cargo")}
		lock, problem := "", ""
		cancelled := code == exitUsage || endOnStop && stopping.Load()
		if code != exitTimeout && !cancelled {
			lock, problem = lockOf(repo, sha, lane, ws, deadline, probed)
		}
		end := exitOK
		switch {
		case code == exitTimeout:
			row["status"], row["tail"] = "not-run", "the time was over before its turn"
		case cancelled || endOnStop && stopping.Load():
			row["status"], row["tail"], end = "not-run", "the gate was told to stop before its turn", exitUsage
		case now() >= deadline:
			row["status"], row["tail"], end = "timeout", "request deadline reached", exitTimeout
		case problem != "":
			row["status"], row["tail"], end = "fail", problem, exitFailed
		case passed[lock] != "":
			row["status"], row["reason"] = "skipped", "same "+lock+" as "+passed[lock]
		case len(failed[lock]) > 1: // tried again once, for a fault that passes; not once for each of 300 crates
			row["status"], row["tail"] = "fail", lock+" failed for "+strings.Join(failed[lock], " and ")
		default:
			row, end = do(ws, lock)
			if lock != "" && row["status"] == "pass" {
				passed[lock] = ws.ID
			} else if lock != "" && end == exitFailed {
				failed[lock] = append(failed[lock], ws.ID)
			}
		}
		if end == exitTimeout || end == exitUsage || end != exitOK && code == exitOK {
			reply["status"], code = either(end == exitTimeout, "timeout", either(end == exitUsage, "cancelled", "fail")), end
		}
		results = append(results, row)
	}
	reply["workspaces"] = results
	return reply, code
}

// fetchGit bounds every Git read performed while preparing committed fetch inputs.
func fetchGit(repo string, deadline float64, args ...string) (string, error) {
	return gitRunUntil(repo, map[string]string{"LC_ALL": "C"}, "", deadline, args...)
}

// lockOf identifies the Cargo lock, committed pnpm lock or equivalent Go download work.
func lockOf(repo, sha, lane string, ws *Workspace, deadline float64, probed map[string]string) (string, string) {
	switch ws.Kind {
	case "", "cargo":
		key := "cargo:" + ws.Dir
		if lock := probed[key]; lock != "" || now() >= deadline {
			return lock, ""
		}
		dir := ws.Dir
		if manifest := cargoManifest(repo, dir); manifest != "" {
			dir, _ = filepath.Rel(repo, filepath.Dir(manifest))
		}
		probed[key] = path.Join(filepath.ToSlash(dir), "Cargo.lock")
		return probed[key], ""
	case "go": // fetchWorkspace uses the same base settings and disables GOWORK for every alias
		return either(lane == "fetch", path.Join(ws.Dir, "go.mod")+" using "+ws.Toolchain, ""), ""
	case "node":
		for at := path.Clean(ws.Dir); lane == "fetch" && now() < deadline; at = path.Dir(at) {
			lock := path.Join(at, "pnpm-lock.yaml")
			resolved, known := probed[lock]
			if !known {
				if _, err := fetchGit(repo, deadline, "cat-file", "-e", sha+":"+lock); err == nil {
					resolved = lock
				} else if msg := err.Error(); !(strings.HasPrefix(msg, "fatal: path ") && (strings.HasSuffix(msg, "does not exist in '"+sha+"'") || strings.HasSuffix(msg, "exists on disk, but not in '"+sha+"'"))) {
					return "", msg
				}
				probed[lock] = resolved
			}
			if resolved != "" || at == "." || at == "/" {
				return resolved, ""
			}
		}
	}
	return "", ""
}

// endRow gives a row the status of its command, with the end of the log when that is no pass.
func endRow(row M, logPath string, code int, timedOut bool) (M, int) {
	if cancelled := !timedOut && stepCancelled(code); timedOut || cancelled {
		row["status"], row["tail"] = either(cancelled, "cancelled", "timeout"), logTail(logPath)
		return row, either(cancelled, exitUsage, exitTimeout)
	}
	if code != 0 {
		row["status"], row["exit"], row["tail"] = "fail", code, logTail(logPath)
		return row, exitFailed
	}
	row["status"] = "pass"
	return row, exitOK
}

// An optional fetch input absent from the commit must also be absent on disk.
func uncommittedFetchInput(repo, rel string, committed map[string]bool) bool {
	if committed[rel] {
		return false
	}
	_, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(rel)))
	return !os.IsNotExist(err)
}

// Cargo reads each checkout ancestor starting in the selected manifest's directory.
func uncommittedCargoConfig(repo, dir string, committed map[string]bool, pin ...func(string) bool) string {
	for at := dir; ; at = path.Dir(at) {
		if len(pin) > 0 {
			for _, name := range []string{"rust-toolchain", "rust-toolchain.toml"} {
				rel := path.Join(at, name)
				if pin[0](rel) {
					return rel
				}
				if committed[rel] {
					pin = nil // rustup stops at the nearest pin, Cargo config lookup continues
					break
				}
			}
		}
		for _, name := range []string{".cargo/config", ".cargo/config.toml"} {
			if rel := path.Join(at, name); uncommittedFetchInput(repo, rel, committed) {
				return rel
			}
		}
		if at == "." {
			return ""
		}
	}
}

// manifestsEdited says which files that decide what is fetched are not as the commit has them, or "".
func manifestsEdited(repo, sha string, deadline float64) string {
	tree, err := gitRunUntil(repo, nil, "", deadline, "rev-parse", sha+"^{tree}")
	if err != nil {
		return err.Error()
	}
	files, err := folderDiffers(repo, strings.TrimSpace(tree), deadline, "*Cargo.toml", "*Cargo.lock", "*.cargo/config.toml", "*.cargo/config", "*go.mod", "*go.sum")
	if err != nil {
		return err.Error()
	} else if len(files) > 0 {
		return "folder-changed: " + someOf(files) + " not as " + short(sha) + " has them"
	}
	return ""
}

func selectWorkspaces(cfg *Config, want []string, sha string) ([]*Workspace, error) {
	for _, id := range want {
		if cfg.workspace(id) == nil {
			return nil, fmt.Errorf("unknown workspace %q at %s", id, sha[:min(len(sha), 10)])
		}
	}
	var out []*Workspace
	for i := range cfg.Workspaces {
		if len(want) == 0 || slices.Contains(want, cfg.Workspaces[i].ID) {
			out = append(out, &cfg.Workspaces[i])
		}
	}
	return out, nil
}

// pnpmLocalIncludes reads the supported block form of pnpm's include mapping.
// Refuse unsupported YAML forms instead of omitting or widening a dependency.
func pnpmLocalIncludes(text string) ([]string, error) {
	scalar := func(raw string) (string, bool) {
		raw = strings.TrimSpace(raw)
		if len(raw) >= 2 && raw[0] == 0x27 && raw[len(raw)-1] == 0x27 {
			body := raw[1 : len(raw)-1]
			if strings.Contains(strings.ReplaceAll(body, "''", ""), "'") {
				return "", false
			}
			return strings.ReplaceAll(body, "''", "'"), true
		}
		if strings.HasPrefix(raw, `"`) {
			value, err := strconv.Unquote(raw)
			return value, err == nil
		}
		if raw == "" || strings.ContainsAny(raw, " \t\r\n#{}[],&*!|>'\"%@`") {
			return "", false
		}
		return raw, true
	}
	nameOK := func(raw string) bool {
		name, ok := scalar(raw)
		return ok && name != "" && !strings.ContainsAny(name, " \t\r\n:[]{}#")
	}
	var includes []string
	seen := map[string]bool{}
	inInclude, found, indent, listIndent, pendingList, listItems := false, false, 0, 0, false, 0
	invalid := func() ([]string, error) { return nil, fmt.Errorf("unsupported pnpm include mapping") }
	baseDepth, started := -1, false
	for _, line := range strings.Split(strings.TrimPrefix(text, "\uFEFF"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(line[:len(line)-len(strings.TrimLeft(line, " \t"))], "\t") {
			return invalid()
		}
		if strings.HasPrefix(trimmed, "%") {
			return invalid()
		}
		if trimmed == "---" || strings.HasPrefix(trimmed, "--- ") {
			if started || baseDepth >= 0 || trimmed != "---" && !strings.HasPrefix(strings.TrimSpace(trimmed[3:]), "#") {
				return invalid()
			}
			started = true
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, " "))
		if baseDepth < 0 {
			baseDepth = depth
		}
		depth -= baseDepth
		if depth < 0 {
			return invalid()
		}
		if depth == 0 {
			if pendingList && listItems == 0 {
				return invalid()
			}
			inInclude, pendingList = false, false
			key, value, ok := strings.Cut(trimmed, ":")
			if !ok {
				// A plain scalar carries no include mapping. Reject explicit YAML keys.
				if strings.HasPrefix(trimmed, "?") || strings.HasPrefix(trimmed, "{") || trimmed == "..." {
					return invalid()
				}
				continue
			}
			if value != "" && value[0] != ' ' {
				return invalid()
			}
			key, ok = scalar(key)
			if !ok || key == "<<" || key == "..." {
				return invalid()
			}
			if key == "include" {
				value = strings.TrimSpace(value)
				if found || value != "" && !strings.HasPrefix(value, "#") {
					return invalid()
				}
				inInclude, found, indent, listIndent, listItems = true, true, 0, 0, 0
			}
			continue
		}
		if !inInclude {
			continue
		}
		if indent == 0 {
			indent = depth
		}
		if depth > indent {
			if !pendingList || !strings.HasPrefix(trimmed, "- ") || !nameOK(strings.TrimSpace(trimmed[2:])) {
				return invalid()
			}
			if listIndent == 0 {
				listIndent = depth
			}
			if depth != listIndent {
				return invalid()
			}
			listItems++
			continue
		}
		if depth != indent || pendingList && listItems == 0 {
			return invalid()
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok || value != "" && value[0] != ' ' {
			return invalid()
		}
		key, ok = scalar(key)
		if !ok || key == "" || strings.ContainsAny(key, "\\:*?[]{}\x00\r\n\t") || path.IsAbs(key) || strings.HasPrefix(key, "~") {
			return nil, fmt.Errorf("unsupported pnpm include path %q", key)
		}
		rel := strings.TrimPrefix(key, "./")
		for _, part := range strings.Split(rel, "/") {
			if part == "" || part == "." || part == ".." {
				return nil, fmt.Errorf("unsupported pnpm include path %q", key)
			}
		}
		if seen[rel] {
			return invalid()
		}
		seen[rel] = true
		includes = append(includes, rel)
		value = strings.TrimSpace(value)
		pendingList, listIndent, listItems = value == "", 0, 0
		if !pendingList {
			if !strings.HasPrefix(value, "[") || !strings.HasSuffix(value, "]") {
				return invalid()
			}
			if items := strings.TrimSpace(value[1 : len(value)-1]); items != "" {
				for _, item := range strings.Split(items, ",") {
					if !nameOK(item) {
						return invalid()
					}
				}
			}
		}
	}
	if found && len(includes) == 0 || pendingList && listItems == 0 {
		return invalid()
	}
	return includes, nil
}

// pnpmLockCopy writes the committed files that `pnpm fetch` reads: the lock, pnpm's settings and the patches.
func pnpmLockCopy(repo, sha, at, to string, deadline float64) error {
	entries, err := fetchGit(repo, deadline, "ls-tree", "-r", "-z", "--full-tree", sha, "--", path.Join(at, "pnpm-lock.yaml"),
		path.Join(at, "pnpm-workspace.yaml"), path.Join(at, "package.json"), path.Join(at, ".npmrc"), path.Join(at, "patches"))
	if err != nil {
		return err
	}
	var includes []string
	for entry := range strings.SplitSeq(strings.TrimSuffix(entries, "\x00"), "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		rel := strings.TrimPrefix(name, either(at == ".", "", at+"/"))
		if mode, _, _ := strings.Cut(meta, " "); mode != "100644" && mode != "100755" || strings.Contains(rel, "/") && !strings.HasPrefix(rel, "patches/") {
			return fmt.Errorf("pnpm fetch input is not a regular file in the selected commit: %s", name)
		}
		text, err := fetchGit(repo, deadline, "show", sha+":"+name)
		if err != nil {
			return err
		}
		if rel == "pnpm-workspace.yaml" {
			if includes, err = pnpmLocalIncludes(text); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		file := filepath.Join(to, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	for _, rel := range includes {
		name := path.Join(at, rel)
		entry, err := fetchGit(repo, deadline, "ls-tree", "-z", "--full-tree", sha, "--", name)
		if err != nil {
			return err
		}
		meta, selected, ok := strings.Cut(strings.TrimSuffix(entry, "\x00"), "\t")
		mode, _, _ := strings.Cut(meta, " ")
		if !ok || selected != name || mode != "100644" && mode != "100755" {
			return fmt.Errorf("pnpm include is not a regular file in the selected commit: %s", name)
		}
		text, err := fetchGit(repo, deadline, "show", sha+":"+name)
		if err != nil {
			return err
		}
		file := filepath.Join(to, filepath.FromSlash(rel))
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

func goProbe(bin, cwd string, env Env, deadline float64, args ...string) (int, string, bool) {
	c := exec.Command(bin, args...)
	c.Dir, c.Env = cwd, env.list()
	quiet(c)
	if left := deadline - now(); left > 0 {
		return capture(c, time.Duration(min(left, goAnswerS)*float64(time.Second)))
	}
	return -1, "", false // no process started because there was no time
}

func fetchGoBin(toolchain string, env Env, deadline float64) (string, string) {
	realGo := realTool("go")
	if realGo == "" {
		return "", "go is not installed on this machine"
	}
	silent := false
	probe := func(in Env, bin string, args ...string) string {
		code, out, ok := goProbe(bin, "", in.with("GOTOOLCHAIN", "local"), deadline, args...)
		silent = either(!ok && code == -1, silent, !ok)
		return either(ok && code == 0, strings.TrimSpace(out), "")
	}
	got := probe(env, realGo, "env", "GOVERSION")
	if toolchain == "" || got == toolchain {
		return realGo, ""
	} else if silent {
		return "", goSilent
	}
	// Check Go's cached toolchain layout (GOMODCACHE/golang.org/toolchain@v0.0.1-<tc>.<os>-<arch>/bin/go).
	roots := [3]string{env["GOMODCACHE"]}
	rel := filepath.Join("golang.org", "toolchain@v0.0.1-"+toolchain+"."+runtime.GOOS+"-"+runtime.GOARCH, "bin", "go"+exeSuffix)
	for i := range roots {
		if i > 0 {
			roots[i] = probe(either(i == 1, env, env.with("GOMODCACHE", "")), realGo, "env", "GOMODCACHE")
		}
		if roots[i] == "" || slices.Contains(roots[:i], roots[i]) {
			continue
		}
		if cand := filepath.Join(roots[i], rel); isFile(cand) && probe(env, cand, "env", "GOVERSION") == toolchain {
			return cand, ""
		}
	}
	return "", either(silent, goSilent, fmt.Sprintf("workspace pins Go %s; this machine's go is %q", toolchain, got))
}

func fetchWorkspace(repo, sha, rkey, runID string, ws *Workspace, env Env, deadline float64, lock string) (M, int) { // the fetch environment names no workspace, so two uses of one lock are identical
	kind := either(ws.Kind != "", ws.Kind, "cargo")
	if kind == "node" && lock == "" {
		return M{"workspace": ws.ID, "kind": kind, "status": "skipped", "reason": "no pnpm-lock.yaml at or above " + ws.Dir}, exitOK
	}
	logPath := p("logs", "fetch", rkey, runID, ws.ID+".log")
	var cwd, label, goBin, why string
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
		lockAt := path.Dir(lock)
		cwd, label = p("state", "fetch-"+sha256Hex([]byte(lockAt))+"-"+runID), "pnpm fetch" // one folder for each lock, or ${PWD} would differ
		defer os.RemoveAll(cwd)
		if err := pnpmLockCopy(repo, sha, lockAt, cwd, deadline); err != nil {
			why = "the lock could not be copied: " + err.Error()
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
		goBin, why = fetchGoBin(ws.Toolchain, env, deadline)
		label, argv = "go mod download", []string{goBin, "mod", "download"}
	default:
		return M{"workspace": ws.ID, "kind": kind, "status": "skipped"}, exitOK
	}
	left := deadline - now()
	if left <= 0 {
		return M{"workspace": ws.ID, "kind": kind, "status": "timeout", "tail": "fetch deadline reached"}, exitTimeout
	}
	if why != "" {
		return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": why}, exitFailed
	}
	code, secs, timedOut := runLogged(label, argv != nil, cwd, env, logPath, left, argv...)
	row, end := endRow(M{"workspace": ws.ID, "kind": kind, "seconds": round3(secs), "log": logPath}, logPath, code, timedOut)
	if end != exitOK {
		return row, end
	}
	edited := manifestsEdited(repo, sha, deadline)
	if now() >= deadline {
		row["status"], row["tail"] = "timeout", "fetch deadline reached during post-fetch verification"
		return row, exitTimeout
	}
	if edited != "" {
		row["status"], row["tail"] = "fail", "fetch modified committed files: "+edited
		return row, exitFailed
	}
	return row, exitOK
}

func printDependency(lane string, reply M) {
	fmt.Printf("%s %s (%s): %s\n", lane, short(reply["commit"]), str(reply, "steps_from"), str(reply, "status"))
	if n, ok := num(reply, "uncommitted"); ok && n > 0 {
		fmt.Printf("  note: %.0f uncommitted file(s), none of them a manifest or lock file\n", n)
	}
	printRows(reply)
}

func execDependency(repoPath, rev, lane string, want []string, offline bool, timeoutS int) (M, int) {
	deadline := now() + float64(timeoutS)
	ensureHome()
	repo, err := toplevel(repoPath, deadline)
	if now() >= deadline {
		return M{"status": "timeout", "error": "request deadline reached while resolving the checkout", "workspaces": []M{}}, exitTimeout
	} else if err != nil {
		return M{"status": "error", "error": "not a git repository: " + err.Error()}, exitUsage
	}
	sha, err := filesAsked(repo, either(lane == "fetch", rev, ""), deadline)
	if now() >= deadline {
		return M{"status": "timeout", "error": "request deadline reached while resolving the checkout", "workspaces": []M{}}, exitTimeout
	} else if err != nil {
		return M{"status": "error", "error": either(lane == "fetch", "no such commit: ", "cannot read the files: ") + err.Error()}, exitUsage
	}
	cfg, source, err := resolveConfig(repo, sha, deadline)
	if now() >= deadline {
		return M{"status": "timeout", "error": "request deadline reached reading the step list", "workspaces": []M{}}, exitTimeout
	}
	rkey, kerr := repoKey(repo)
	if err != nil || kerr != nil {
		return M{"status": "error", "error": fmt.Sprintf("cannot read step list: %v %v", err, kerr)}, exitFailed
	}
	selected, err := selectWorkspaces(cfg, want, sha)
	if err != nil {
		return M{"status": "error", "error": err.Error()}, exitUsage
	}
	reply := M{"repo": repo, "commit": sha, "steps_from": source, "status": "pass", "workspaces": []M{}}
	if lane == "fetch" {
		changes, _ := dirty(repo, deadline)
		reply["uncommitted"] = len(changes)
	} else {
		reply["offline"] = offline
	}
	expired := func() (M, int) {
		reply["status"] = "timeout" // forEach records every selected workspace as not-run without probing
		return forEach(repo, sha, lane, selected, reply, deadline, nil)
	}
	if now() >= deadline {
		return expired()
	} else if len(selected) == 0 {
		return reply, exitOK
	}
	lock := &OsLock{path: p("builds", rkey, lane+".lock")}
	if !acquireSoon(lock) {
		if now() >= deadline {
			return expired()
		}
		return M{"status": "error", "error": either(lane == "fetch", "another fetch is already running for this repository", "another lock refresh is already running for this repository")}, exitFailed
	}
	defer lock.release()
	if lane == "fetch" {
		if edited := manifestsEdited(repo, sha, deadline); now() >= deadline {
			return expired()
		} else if edited != "" {
			return M{"status": "error", "error": edited}, exitUsage
		}
	}
	base := stepEnv(cfg.Env).with("GATE_HOME", home(), "GATE_COMMIT", sha, "GATE_LANE", lane,
		"RUSTC_WRAPPER", "", "CARGO_TERM_COLOR", "never")
	runID := sha[:12] + "-" + newID()
	return forEach(repo, sha, lane, selected, reply, deadline, func(ws *Workspace, lock string) (M, int) {
		if lane == "fetch" {
			switch ws.Kind {
			case "", "cargo":
				if !cfg.committed[lock] {
					return M{"workspace": ws.ID, "kind": "cargo", "status": "fail", "tail": "no committed Cargo.lock beside " + ws.Dir}, exitFailed
				}
				if rel := path.Join(path.Dir(lock), "Cargo.toml"); !cfg.committed[rel] {
					return M{"workspace": ws.ID, "kind": "cargo", "status": "fail", "tail": "Cargo manifest does not belong to the selected commit: " + rel}, exitFailed
				}
				pinChanged := func(rel string) bool {
					if !cfg.committed[rel] {
						return uncommittedFetchInput(repo, rel, cfg.committed)
					}
					file := filepath.Join(repo, filepath.FromSlash(rel))
					info, err := os.Lstat(file)
					if err != nil || !info.Mode().IsRegular() {
						return true
					}
					disk, err := os.ReadFile(file)
					selected, why := fetchGit(repo, deadline, "show", sha+":"+rel)
					return err != nil || why != nil || string(disk) != selected
				}
				if rel := uncommittedCargoConfig(repo, path.Dir(lock), cfg.committed, pinChanged); rel != "" {
					return M{"workspace": ws.ID, "kind": "cargo", "status": "fail", "tail": "Cargo config does not belong to the selected commit: " + rel}, exitFailed
				}
			case "go":
				if !cfg.committed[path.Join(ws.Dir, "go.mod")] || uncommittedFetchInput(repo, path.Join(ws.Dir, "go.sum"), cfg.committed) {
					return M{"workspace": ws.ID, "kind": "go", "status": "fail", "tail": "go.mod and any go.sum must belong to the selected commit: " + ws.Dir}, exitFailed
				}
			}
			return fetchWorkspace(repo, sha, rkey, runID, ws, base, deadline, lock)
		}
		return lockWorkspace(repo, rkey, runID, ws, base, offline, deadline)
	})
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
	info, err := os.Stat(lockFile)
	if !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular()) {
		return M{"workspace": ws.ID, "kind": kind, "status": "fail", "tail": "cannot inspect a regular Cargo.lock at " + lockFile}, exitFailed
	}
	before := ""
	label, argv := "cargo generate-lockfile", []string{realCargo, "generate-lockfile", "--manifest-path", manifest}
	if err == nil {
		before = fileDigest(lockFile)
		label, argv = "cargo update --workspace", []string{realCargo, "update", "--workspace", "--manifest-path", manifest}
	}
	if offline {
		label += " --offline"
		argv = append(argv, "--offline")
	}
	logPath := p("logs", "lock", rkey, runID, ws.ID+".log")
	code, secs, timedOut := runLogged(label, true, filepath.Dir(manifest), base.with("GATE_WORKSPACE", ws.ID), logPath, left, argv...)
	relLock, _ := filepath.Rel(repo, lockFile)
	after := ""
	if isFile(lockFile) {
		after = fileDigest(lockFile)
	}
	row := M{"workspace": ws.ID, "kind": kind, "lockfile": filepath.ToSlash(relLock), "changed": after != before, "seconds": round3(secs), "log": logPath}
	if code == 0 && !timedOut && after == "" {
		row["status"], row["tail"] = "fail", "Cargo did not leave a readable lockfile at "+filepath.ToSlash(relLock)
		return row, exitFailed
	}
	return endRow(row, logPath, code, timedOut)
}

// printRows is what gate fetch and gate lock did for each workspace; only a lock can have changed.
func printRows(reply M) {
	for _, row := range objs(reply["workspaces"]) {
		sec, _ := num(row, "seconds")
		note := ""
		if ch, ok := row["changed"].(bool); ok {
			note = either(ch, " [updated]", " [unchanged]")
		}
		fmt.Printf("  %-26s %-5s %-7s %.2fs%s\n", str(row, "workspace"), str(row, "kind"), str(row, "status"), sec, note)
		if t := str(row, "tail"); str(row, "status") != "pass" && str(row, "status") != "skipped" && t != "" {
			printLines("  ", lastN(splitLines(t), 12))
		}
	}
}
