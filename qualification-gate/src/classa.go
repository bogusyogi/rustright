// Parallel compile-free checks on a selected commit, cached by input.
package main

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// planItem is what one Class A check needs at a commit: nothing (a pass is stored) or a run.
type planItem struct {
	noCargo bool // the standard row of a build that names no Cargo workspace: what it says of Cargo.lock is not asked
	check   *Check
	extra   Extra
	hit     bool
	key     string
	inputs  [][2]string
	names   string // of a named check: the workspaces asked for, by spaces; "" for all
}

// Of the checks that are about one workspace, only those of the workspaces named (nil: all) are asked. One changed crate of RightKit had
// all 259 checked (Adrian, 22 December 2026: only the crates named, never the whole repository).
// lint asks for the lints, which are Class B, and otherwise they are left out.
func planChecks(repo, sha string, cfg *Config, named []string, lint bool) ([]*planItem, error) {
	if err := cfg.checkGoPins(); err != nil {
		return nil, err
	}
	made := map[string][]string{} // the keys of each setup, by its owner
	setupOf := func(check *Check) ([]string, error) {
		steps, owner := cfg.setupOfChecks(lint, []*Check{check})
		if keys, known := made[owner]; known {
			return keys, nil
		}
		keys, err := setupKeys(repo, sha, steps, owner, cfg.checkSetupContext())
		made[owner] = keys
		return keys, err
	}
	// One Git query names the blob of everything the checks read.
	var union []string
	for _, check := range cfg.Checks {
		if check.Lint != lint {
			continue
		}
		for _, read := range check.Reads {
			if name := cleanOrDot(read); !slices.Contains(union, name) {
				union = append(union, name)
			}
		}
	}
	pairs, err := objectIDs(repo, sha, union)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, pair := range pairs {
		ids[pair[0]] = pair[1]
	}
	var out []*planItem
	for i := range cfg.Checks {
		check := &cfg.Checks[i]
		if check.Lint != lint || check.Workspace != "" && named != nil && !slices.Contains(named, check.Workspace) {
			continue
		}
		// Cargo's own checks are asked only of a Cargo workspace under that manifest: a Go build was refused for a Cargo.lock whose crates
		// were not published yet, and no app could compile its Go journeys (ScrapeRight and RightPass, 23 December 2026).
		if cargos := strings.HasPrefix(check.ID, "lock-") || strings.HasPrefix(check.ID, "fmt-"); named != nil && cargos && !slices.ContainsFunc(cfg.Workspaces, func(ws Workspace) bool {
			return slices.Contains(named, ws.ID) && ws.Kind != "go" && ws.Kind != "node" && ws.touches(check.Dir)
		}) {
			continue
		}
		if named != nil && check.ofOnePackage() && !cfg.asksPackage(check.Dir, named) {
			continue
		}
		item := &planItem{check: check, extra: Extra{Dir: cleanOrDot(check.Dir), Context: cfg.contextOfCheck(check)}}
		if !check.needsNoSetup() { // a changed npm lockfile had every crate's format checked again
			if item.extra.Setup, err = setupOf(check); err != nil {
				return nil, err
			}
		}
		if check.Named {
			if slices.ContainsFunc(cfg.Workspaces, func(ws Workspace) bool { return !slices.Contains(named, ws.ID) }) { // all of them is "": everything
				item.names = strings.Join(slices.Sorted(slices.Values(named)), " ")
			}
			item.extra.Context.Fingerprints = append([][2]string{{"named-workspaces", item.names}}, item.extra.Context.Fingerprints...)
		}
		if check.ReadsCommit {
			item.extra.Context.Fingerprints = append([][2]string{{"selected-commit", sha}}, item.extra.Context.Fingerprints...)
		}
		if check.Standard {
			// The gate's own rules over the commit: no tool, setup or toolchain is part of its answer.
			item.extra = Extra{Dir: ".", Context: Context{Fingerprints: [][2]string{{"standard", standardRulesID}, {"gate", ownDigest()}}}}
			// ScrapeRight's Go journeys were refused for crates its Cargo.lock could drop only after RightKit's publish (23 December 2026).
			if item.noCargo = named != nil && !slices.ContainsFunc(cfg.Workspaces, func(ws Workspace) bool {
				return slices.Contains(named, ws.ID) && ws.Kind != "go" && ws.Kind != "node"
			}); item.noCargo {
				item.extra.Context.Fingerprints = append(item.extra.Context.Fingerprints, [2]string{"cargo-locks", "not asked"})
			}
		}
		for _, read := range check.Reads {
			name := cleanOrDot(read)
			id, inside := ids[name], func(path, folder string) bool {
				return folder == "." || path == folder || strings.HasPrefix(path, folder+"/")
			}
			if slices.ContainsFunc(check.Skips, func(skip string) bool { return inside(skip, name) }) { // a folder's own id is of all its files
				files, err := lsFiles(repo, sha, []string{name})
				if err != nil {
					return nil, err
				}
				files = slices.DeleteFunc(files, func(f [2]string) bool {
					return slices.ContainsFunc(check.Skips, func(skip string) bool { return inside(f[0], skip) })
				})
				slices.SortFunc(files, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
				id = digestOf(files)
			}
			item.inputs = append(item.inputs, [2]string{name, id})
		}
		item.key = cacheKey("check", check.ID, check.Cmd, item.inputs, item.extra)
		item.hit = cacheGet(item.key)
		out = append(out, item)
	}
	return out, nil
}

// ofTheMachine is a check of what a release asks of this machine (the signing identity, the disk, the credentials, the registry), which no file
// of the commit tells: a pass of last week does not answer it.
func (c *Check) ofTheMachine() bool { return c.Workspace != "" && strings.HasPrefix(c.ID, "release-") }

// asksPackage is whether a build of the named workspaces asks the lint and types of the web package in dir: when one of them reads the package,
// its package.json or a file in it. Every crate of a Cargo workspace at the root has the root as its folder, and none is asked all 21 of
// RightKit's for that. A package that no workspace reads is asked of every one that touches it, or nobody would ever ask it.
func (c *Config) asksPackage(dir string, named []string) bool {
	of := func(does func(*Workspace, string) bool, any bool) bool {
		return slices.ContainsFunc(c.Workspaces, func(ws Workspace) bool { return (any || slices.Contains(named, ws.ID)) && does(&ws, dir) })
	}
	return of((*Workspace).readsPackage, false) || !of((*Workspace).readsPackage, true) && of((*Workspace).touches, false)
}

func (w *Workspace) readsPackage(dir string) bool {
	dir = cleanOrDot(dir)
	return slices.ContainsFunc(w.Reads, func(read string) bool {
		read = cleanOrDot(read)
		return read == "." || read == dir || read == path.Join(dir, "package.json") || strings.HasPrefix(dir, read+"/") || dir != "." && strings.HasPrefix(read, dir+"/")
	})
}

// ofOnePackage is a lint or type check Gate wrote for one web package, asked only of a workspace that reads its folder (OD-31: RightKit's Go build ran 22).
func (c *Check) ofOnePackage() bool {
	return c.Lint && c.Workspace == "" && (strings.HasPrefix(c.ID, "types-") || strings.HasPrefix(c.ID, "lint-"))
}

// touches is whether a workspace's folder, or anything it reads, is the folder, in it, or around it. Every folder is in the repository's
// root, so of a package there a Go workspace is asked only when it reads outside its own folder: MailRight's Go journeys ran the app's
// web lint, whose install failed on a pnpm lock that waited for RightKit's publish (23 December 2026).
func (w *Workspace) touches(dir string) bool {
	dir, own := cleanOrDot(dir), cleanOrDot(w.Dir)
	return slices.ContainsFunc(append([]string{w.Dir}, w.Reads...), func(read string) bool {
		if read = cleanOrDot(read); dir == "." && w.Kind == "go" && own != "." {
			return read != own && !strings.HasPrefix(read, own+"/")
		}
		return read == "." || dir == "." || read == dir || strings.HasPrefix(read, dir+"/") || strings.HasPrefix(dir, read+"/")
	})
}

// setupOfChecks is what these checks of preflight, or these lints, need made first, and whose it is. A lint needs only the install of the lockfile
// nearest above its package: the lockfile of another one, out of date, refused every build of the repository.
func (c *Config) setupOfChecks(lint bool, asked []*Check) ([]Step, string) {
	if !lint {
		return c.Setup, "checks"
	}
	folder := func(step Step) string { return path.Dir(cleanOrDot(step.Reads[0])) } // of the package.json beside the lockfile
	all := slices.ContainsFunc(c.LintSetup, func(step Step) bool { return len(step.Reads) == 0 }) ||
		slices.ContainsFunc(asked, func(check *Check) bool { return !check.ofOnePackage() }) // written by the repository: it may use any of them
	needed := map[string]bool{}
	for _, check := range asked {
		nearest := ""
		for _, step := range c.LintSetup {
			if all {
				break
			}
			at, dir := folder(step), cleanOrDot(check.Dir)
			if at == "." && nearest == "" || (at == dir || strings.HasPrefix(dir, at+"/")) && (nearest == "." || len(at) > len(nearest)) {
				nearest = at
			}
		}
		needed[nearest] = true
	}
	steps, owner := slices.DeleteFunc(slices.Clone(c.LintSetup), func(step Step) bool { return !all && !needed[folder(step)] }), "lints"
	if len(steps) != len(c.LintSetup) {
		owner += "-" + digestOf(steps)
	}
	return append(steps, c.Setup...), owner
}

// needsNoSetup is whether a check is one Gate writes that runs only Cargo over committed files, or its own rules.
func (c *Check) needsNoSetup() bool {
	return c.Standard || strings.HasPrefix(c.ID, "fmt-") || strings.HasPrefix(c.ID, "lock-")
}

func classAPassed(repo, sha string, cfg *Config, named []string) bool {
	planned, err := planChecks(repo, sha, cfg, named, false)
	if err != nil {
		return false
	}
	for _, item := range planned {
		if !item.hit {
			return false
		}
	}
	return len(planned) > 0
}

type outcome struct {
	code     int
	seconds  float64
	timedOut bool
	logPath  string
}

// runCheck runs one check in its folder of the checkout. deadline is the request's (G16): a check is never given more time than is left of it.
func runCheck(repo string, item *planItem, logDir string, env Env, deadline float64) outcome {
	check := item.check
	logPath := filepath.Join(logDir, check.ID+".log")
	remove(logPath)
	cwd := filepath.Join(repo, filepath.FromSlash(check.Dir))
	if !isDir(cwd) {
		return outcome{127, 0, false, logPath}
	}
	limit := float64(either(check.TimeoutS > 0, check.TimeoutS, checkTimeoutS))
	if check.Named {
		env = env.with("GATE_WORKSPACES", item.names)
	}
	code, seconds, timedOut := runLogged(check.Cmd, false, cwd, env, logPath, min(limit, max(deadline-now(), 0.001)))
	return outcome{code, seconds, timedOut, logPath}
}

// changedAt is when a file last changed; for one that was deleted, its folder.
func changedAt(name string) time.Time {
	for {
		if info, err := os.Lstat(name); err == nil {
			return info.ModTime()
		}
		if up := filepath.Dir(name); up != name {
			name = up
			continue
		}
		return time.Time{}
	}
}

// ownDigest is this program by its content: another gate judges a commit anew (L36).
var ownDigest = sync.OnceValue(func() string {
	exe, _ := os.Executable()
	return fileDigest(exe)
})

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[name] = true
	}
	return out
}

// classARun runs every check that is not already satisfied, in the checkout, which must hold the commit. The
// standard check reads the commit itself, so it alone needs nothing of the folder.
func classARun(repo, sha string, cfg *Config, named []string, lint bool, rkey, logDir string, deadline float64) (M, error) {
	started := time.Now()
	planned, err := planChecks(repo, sha, cfg, named, lint)
	if err != nil {
		return nil, err
	}
	results := map[string]M{}
	var todo []*planItem
	for _, item := range planned {
		if item.hit && (!item.check.ofTheMachine() || slices.Contains(cfg.carried, item.check.Workspace)) {
			results[item.check.ID] = M{"id": item.check.ID, "status": "cached"}
		} else {
			todo = append(todo, item)
		}
	}
	setupReport, ran, setupOK := []M{}, 0, true
	onDisk := slices.ContainsFunc(todo, func(item *planItem) bool { return !item.check.Standard })
	var env Env
	if onDisk {
		if held == nil {
			holdFolder("preflight", repo, sha)
		}
		if why := held.enter(); why != "" {
			return nil, refusal{why}
		}
		defer held.leave()
		if why := folderProblem(repo, sha); why != "" {
			return nil, refusal{why}
		}
		env = stepEnv(cfg.Env).with("GATE_COMMIT", sha, "GATE_HOME", home(), "GATE_LANE", "check").with(goEnv("1")...) // a check is one place
		env = tripwireEnv(env)                                                                                         // a check that tries to compile Rust is refused: Stage 1 compiles nothing
		if slices.ContainsFunc(todo, func(item *planItem) bool { return !item.check.needsNoSetup() }) {
			checks := make([]*Check, len(todo))
			for i, item := range todo {
				checks[i] = item.check
			}
			steps, owner := cfg.setupOfChecks(lint, checks)
			setupReport, setupOK = setupRun(repo, sha, steps, repo, setupMarks(rkey, repo, owner),
				env.with("GATE_LANE", "setup"), logDir, func() float64 { return deadline - now() }, owner, cfg.checkSetupContext())
		}
	}
	if len(todo) > 0 && !setupOK {
		for _, item := range todo {
			results[item.check.ID] = M{"id": item.check.ID, "status": "not-run", "reason": "setup-failed"}
		}
	} else if len(todo) > 0 {
		// A setup step may not change the commit's files: the checks would judge other files under the commit's name.
		outcomes, slots := make([]outcome, len(todo)), make(chan struct{}, budgetNow()) // the checks share the machine's cores
		began, ended := make([]time.Time, len(todo)), make([]time.Time, len(todo))
		var wg sync.WaitGroup
		for i, item := range todo {
			wg.Add(1)
			go func(i int, item *planItem) {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				if item.check.Standard {
					outcomes[i] = standardRow(repo, sha, filepath.Join(logDir, item.check.ID+".log"), item.noCargo)
					return
				}
				began[i] = time.Now()
				outcomes[i] = runCheck(repo, item, logDir, env, deadline)
				ended[i] = time.Now()
			}(i, item)
		}
		wg.Wait()
		// A check may not change the commit's files, and nobody may while the checks read them: no pass is stored then.
		edited, suspects := map[string][]string{}, []string{}
		if onDisk {
			tree, _ := treeOf(repo, sha)
			changed, err := folderDiffers(repo, tree)
			if err != nil {
				return nil, fmt.Errorf("the folder could not be compared with the commit after the checks: %v", err)
			}
			// The check that was running when a file changed is named; one that had ended before the first change read the commit and keeps its pass (L125).
			first, during := time.Time{}, map[int]bool{}
			for _, name := range changed {
				at := changedAt(filepath.Join(repo, filepath.FromSlash(name)))
				for i := range todo {
					during[i] = during[i] || !began[i].IsZero() && !at.Before(began[i]) && !at.After(ended[i])
				}
				if first.IsZero() || at.Before(first) {
					first = at
				}
			}
			known := slices.ContainsFunc(todo, func(item *planItem) bool { return during[slices.Index(todo, item)] })
			for i, item := range todo {
				if len(changed) > 0 && !item.check.Standard && !(known && ended[i].Before(first)) {
					edited[item.check.ID] = changed
					if known && during[i] {
						suspects = append(suspects, item.check.ID)
					}
				}
			}
		}
		for i, item := range todo {
			check, got := item.check, outcomes[i]
			ran++
			entry := M{"id": check.ID, "seconds": round3(got.seconds), "log": got.logPath}
			passed := got.code == 0 && edited[check.ID] == nil
			entry["status"] = either(passed, "pass", "fail")
			if passed {
				cachePut(item.key, "check", rkey+"/"+check.ID, sha, "", got.seconds, check.Cmd, item.inputs, item.extra)
			}
			if files := edited[check.ID]; files != nil {
				note := "files changed while the checks of this request ran: " + someOf(files) + "\n" +
					either(len(suspects) > 0, "Running at that moment: "+strings.Join(suspects, ", ")+".\n", "") +
					"A check must leave the folder as the commit has it. No pass was stored for a check that ran then or later."
				appendLine(got.logPath, "\n"+note)
				entry["exit"] = got.code
				entry["timed_out"] = false
				entry["edited"], entry["reason"] = files, "files-changed"
				entry["tail"] = note
			} else if got.code != 0 {
				entry["exit"] = got.code
				entry["timed_out"] = got.timedOut
				entry["tail"] = logTail(got.logPath)
				if got.timedOut {
					entry["reason"] = "timed-out"
				} else if toolMissing(got.code, str(entry, "tail")) {
					entry["reason"] = "tool-missing"
				}
			}
			results[check.ID] = entry
		}
	}
	ordered := make([]M, 0, len(planned))
	for _, item := range planned {
		ordered = append(ordered, results[item.check.ID])
	}
	cached, failed, skipped := 0, 0, 0
	for _, row := range ordered {
		switch row["status"] {
		case "cached":
			cached++
		case "fail":
			failed++
		case "not-run":
			skipped++
		}
	}
	elapsed := round3(time.Since(started).Seconds())
	return M{"status": either(!setupOK || failed > 0, "fail", "pass"), "checks": ordered, "setup": setupReport,
		"seconds": elapsed,
		"counts":  ClassACounts{Total: len(ordered), Cached: cached, Ran: ran, Failed: failed, Skipped: skipped}}, nil
}
