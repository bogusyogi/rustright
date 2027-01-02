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

type planItem struct {
	cacheReason string
	noCargo     bool // the standard row of a build that names no Cargo workspace: what it says of Cargo.lock is not asked
	check       *Check
	extra       Extra
	hit         bool
	key         string
	inputs      [][2]string
	names       string // of a named check: the workspaces asked for, by spaces; "" for all
}

// Of the checks that are about one workspace, only those of the workspaces named (nil: all) are asked. One changed crate of RightKit had
// all 259 checked (Adrian, 22 December 2026: only the crates named, never the whole repository).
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
	var selected []*Check
	var union []string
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
		if named != nil && check.ofOnePackage() && !cfg.asksPackage(check, named) {
			continue
		}
		if err := cfg.admitCommand("check/"+check.ID, check.Dir, check.Cmd); err != nil {
			return nil, err
		}
		selected = append(selected, check)
		union = append(union, check.Reads...)
	}
	if slices.ContainsFunc(selected, func(c *Check) bool { return !c.needsNoSetup() }) {
		setup, owner := cfg.setupOfChecks(lint, selected)
		for i, s := range setup {
			if err := cfg.admitCommand(fmt.Sprintf("%s/setup/%d", owner, i+1), ".", s.Cmd); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(union)
	pairs, err := objectIDs(repo, sha, slices.Compact(union))
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, pair := range pairs {
		ids[pair[0]] = pair[1]
	}
	var out []*planItem
	cfg.ctxMu.Lock()
	history := cfg.history
	cfg.ctxMu.Unlock()
	historyKey := sync.OnceValues(func() (string, error) {
		if history != "" {
			return history, nil
		}
		return historyOf(repo, sha, trunkOf(repo))
	})
	for _, check := range selected {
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
		if check.ReadsCommit && !check.Standard {
			history, err := historyKey()
			if err != nil {
				return nil, fmt.Errorf("cannot resolve the history baseline for check %s: %w", check.ID, err)
			}
			item.extra.Context.Fingerprints = append([][2]string{{"selected-commit", history}}, item.extra.Context.Fingerprints...)
		}
		if check.Standard {
			item.extra = Extra{Dir: ".", Context: Context{Fingerprints: [][2]string{{"standard", standardRulesID}, {"gate", ownDigest()}, {"history", standardHistory(repo, sha)}}}}
			if item.noCargo = named != nil && !slices.ContainsFunc(cfg.Workspaces, func(ws Workspace) bool {
				return slices.Contains(named, ws.ID) && ws.Kind != "go" && ws.Kind != "node"
			}); item.noCargo {
				item.extra.Context.Fingerprints = append(item.extra.Context.Fingerprints, [2]string{"cargo-locks", "not asked"})
			}
		}
		for _, read := range check.Reads {
			name := cleanOrDot(read)
			id, inside := ids[name], func(path, folder string) bool {
				if parent, leaf, wildcard := strings.Cut(folder, "/*/"); wildcard {
					tail, under := strings.CutPrefix(path, parent+"/")
					_, rest, child := strings.Cut(tail, "/")
					return under && child && strings.HasPrefix(rest, leaf+"/")
				}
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
				id = digestOf(files)
			}
			item.inputs = append(item.inputs, [2]string{name, id})
		}
		item.key = cacheKey("check", check.ID, check.Cmd, item.inputs, item.extra)
		item.cacheReason = cacheRecordDecision(readJSON(cachePath(item.key)), item.key)
		item.hit = item.cacheReason == "hit"
		out = append(out, item)
	}
	return out, nil
}

func (c *Check) ofTheMachine() bool { return c.Workspace != "" && strings.HasPrefix(c.ID, "release-") }

// asksPackage is whether a build of the named workspaces asks the lint and types of the web package in dir: when one of them reads the package,
// its package.json or a file in it. Every crate of a Cargo workspace at the root has the root as its folder, and none is asked all 21 of
// RightKit's for that. A package that no workspace reads is asked of every one that touches it, or nobody would ever ask it. So is the
// suite's shared lint, which reads the whole repository from the one package it is run in.
func (c *Config) asksPackage(check *Check, named []string) bool {
	of := func(does func(*Workspace, string) bool, any bool) bool {
		return slices.ContainsFunc(c.Workspaces, func(ws Workspace) bool { return (any || slices.Contains(named, ws.ID)) && does(&ws, check.Dir) })
	}
	if !strings.HasPrefix(check.ID, "lint-rightkit") && of((*Workspace).readsPackage, true) {
		return of((*Workspace).readsPackage, false)
	}
	return of((*Workspace).touches, false)
}

func (w *Workspace) readsPackage(dir string) bool {
	dir = cleanOrDot(dir)
	return slices.ContainsFunc(w.Reads, func(read string) bool {
		read = cleanOrDot(read)
		return read == "." || read == dir || read == path.Join(dir, "package.json") || strings.HasPrefix(dir, read+"/") || dir != "." && strings.HasPrefix(read, dir+"/")
	})
}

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

// setupOfChecks is what these checks of preflight, or these lints, need made first, and whose it is. A lint needs only the lockfiles at or above
// its package: that of a package beside it, out of date, refused every build of the repository. One above counts too: RightPass's web and
// extension check files that lie outside their folders.
func (c *Config) setupOfChecks(lint bool, asked []*Check) ([]Step, string) {
	if !lint {
		return c.Setup, "checks"
	}
	steps := slices.DeleteFunc(slices.Clone(c.LintSetup), func(step Step) bool {
		return len(step.Reads) > 0 && !slices.ContainsFunc(asked, func(check *Check) bool {
			at, dir := path.Dir(cleanOrDot(step.Reads[0])), cleanOrDot(check.Dir) // the folder of the package.json beside the lockfile
			return !check.ofOnePackage() || at == "." || at == dir || strings.HasPrefix(dir, at+"/")
		})
	})
	owner := "lints"
	if len(steps) != len(c.LintSetup) {
		owner += "-" + digestOf(steps)
	}
	return append(steps, c.Setup...), owner
}

// needsNoSetup is whether a check is one Gate writes that runs only Cargo over committed files, or its own rules.
func (c *Check) needsNoSetup() bool {
	return c.Standard || strings.HasPrefix(c.ID, "fmt-") || strings.HasPrefix(c.ID, "lock-")
}

func preflightScopeCovers(group, named []string) bool {
	return len(named) > 0 && !slices.ContainsFunc(named, func(id string) bool { return !slices.Contains(group, id) })
}

func classAKeysPassed(repo, sha string, cfg *Config, named []string, lint bool) bool {
	planned, err := planChecks(repo, sha, cfg, named, lint)
	return err == nil && len(planned) > 0 && !slices.ContainsFunc(planned, func(item *planItem) bool { return !item.hit })
}

// Share raw findings only within one reply for a fixed commit & unchanged trunk.
// Cargo filtering still belongs to each workspace.
func storedStandardCheck(repo, sha string, read func(string, string) ([]string, error)) func(bool) bool {
	var key string
	var findings []string
	return func(noCargo bool) bool {
		fixed := isFixedObjectID(repo, sha) && commitExists(repo, sha)
		before := standardProcessKey(repo, sha)
		if !fixed || key != before {
			lines, err := read(repo, sha)
			if err != nil || before != standardProcessKey(repo, sha) {
				key = ""
				return false
			}
			findings, key = lines, either(fixed, before, "")
		}
		return !slices.ContainsFunc(findings, func(line string) bool {
			return !noCargo || !strings.Contains(line, "remains in Cargo.lock")
		})
	}
}

// L36 permits a read-only standard check after an upgrade only when every other key hits.
func storedClassAAfterUpgrade(repo, sha string, cfg *Config, named []string, standard func(bool) bool) bool {
	planned, err := planChecks(repo, sha, cfg, named, false)
	return err == nil && len(planned) > 0 &&
		!slices.ContainsFunc(planned, func(i *planItem) bool { return !i.check.Standard && !i.hit }) &&
		!slices.ContainsFunc(planned, func(i *planItem) bool { return i.check.Standard && !i.hit && !standard(i.noCargo) })
}

func classAPassed(repo, sha string, cfg *Config, named []string, lint bool) bool {
	if classAKeysPassed(repo, sha, cfg, named, lint) {
		return true
	}
	if lint || len(named) == 0 {
		return false
	}
	tree, err := treeOf(repo, sha)
	if err != nil {
		return false
	}
	key, err := repoKey(repo)
	if err != nil {
		return false
	}
	doc := readJSON(resultFile(key, tree, "preflight"))
	if str(doc, "schema") != "rustright.preflight/1" || str(doc, "tree") != tree || str(doc, "status") != "pass" {
		return false
	}
	for _, scope := range objs(doc["scopes"]) {
		group := strs(scope["named"])
		if preflightScopeCovers(group, named) && classAKeysPassed(repo, sha, cfg, group, false) {
			return true
		}
	}
	return false
}

func trunkOf(repo string) string {
	trunk, _ := gitLine(repo, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}")
	return trunk
}

// historyOf names what a check that reads history was asked about: the files, the trunk they were compared with, and for files that are no
// commit the one they lie on. A run asks once and keeps it: a fetch, or a commit of the same files, had refused every build that was waiting.
func historyOf(repo, sha, trunk string) (string, error) {
	if commitExists(repo, sha) {
		return sha + ":" + trunk, nil
	}
	head, err := headOf(repo, 0)
	return sha + ":" + trunk + ":" + head, err
}

// readsHistory is whether a check of this step list reads the repository's history.
func (c *Config) readsHistory() bool {
	return slices.ContainsFunc(c.Checks, func(check Check) bool { return check.ReadsCommit && !check.Standard })
}

type outcome struct {
	code     int
	seconds  float64
	timedOut bool
	logPath  string
}

// runCheck runs one check in its folder of the checkout. deadline is the request's (G16): a check is never given more time than is left of it.
func runCheck(repo string, item *planItem, logDir string, env Env, deadline float64) outcome {
	if now() >= deadline {
		return outcome{124, 0, true, ""}
	}
	check := item.check
	logPath := filepath.Join(logDir, check.ID+".log")
	remove(logPath)
	cwd := filepath.Join(repo, filepath.FromSlash(check.Dir))
	if !isDir(cwd) {
		return outcome{127, 0, false, logPath}
	}
	if check.Named {
		env = env.with("GATE_WORKSPACES", item.names)
	}
	limit := min(float64(either(check.TimeoutS > 0, check.TimeoutS, checkTimeoutS)), deadline-now())
	if limit <= 0 {
		return outcome{124, 0, true, ""}
	}
	code, seconds, timedOut := runLogged(check.Cmd, false, cwd, env, logPath, limit)
	return outcome{code, seconds, timedOut, logPath}
}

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

func classARun(repo, sha string, cfg *Config, named []string, lint bool, rkey, logDir string, deadline float64) (M, error) {
	started := time.Now()
	planned, err := planChecks(repo, sha, cfg, named, lint)
	if err != nil {
		return nil, err
	}
	results := map[string]M{}
	var todo []*planItem
	for _, item := range planned {
		reuse := item.hit && !item.check.ofTheMachine()
		if history != nil {
			reason := item.cacheReason
			if item.hit && !reuse {
				reason = "machine_revalidation"
			}
			history.emit("gate.input.observed", time.Now(), M{"input_kind": "preflight_cache", "step_key": item.key, "planned_cache_hit": reuse, "reason": reason}, "")
		}
		if reuse {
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
		batches := map[int][]int{}
		member := map[int]bool{}
		if !lint && slices.ContainsFunc(todo, func(item *planItem) bool { return fmtPackage(item) != "" }) {
			for _, group := range fmtBatches(repo, sha, todo) {
				batches[group[0]] = group
				for _, i := range group {
					member[i] = true
				}
			}
		}
		for i, item := range todo {
			group := batches[i]
			if member[i] && len(group) == 0 {
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				if len(group) > 0 {
					start := time.Now()
					got := runFmtBatch(repo, todo, group, logDir, env, deadline)
					for j, index := range group {
						began[index], ended[index], outcomes[index] = start, time.Now(), got[j]
					}
					return
				}
				switch {
				case now() >= deadline:
					outcomes[i] = outcome{124, 0, true, ""}
				case item.check.Standard:
					outcomes[i] = standardRow(repo, sha, filepath.Join(logDir, item.check.ID+".log"), item.noCargo)
				default:
					began[i] = time.Now()
					outcomes[i] = runCheck(repo, item, logDir, env, deadline)
					ended[i] = time.Now()
				}
			})
		}
		wg.Wait()
		// A check may not change the commit's files, and nobody may while the checks read them: no pass is stored then.
		edited, suspects := map[string][]string{}, []string{}
		if onDisk {
			tree, _ := treeOf(repo, sha)
			changed, err := folderDiffers(repo, tree, 0)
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
			ran += either(got.logPath != "", 1, 0)
			passed := got.code == 0 && edited[check.ID] == nil
			entry := M{"id": check.ID, "seconds": round3(got.seconds), "log": got.logPath, "status": either(passed, "pass", "fail")}
			if files := edited[check.ID]; files != nil && got.logPath != "" {
				note := "files changed while the checks of this request ran: " + someOf(files) + "\n" +
					either(len(suspects) > 0, "Running at that moment: "+strings.Join(suspects, ", ")+".\n", "") +
					"A check must leave the folder as the commit has it. No pass was stored for a check that ran then or later."
				appendLine(got.logPath, "\n"+note)
				entry["exit"] = got.code
				entry["timed_out"] = false
				entry["edited"], entry["reason"] = files, "files-changed"
				entry["tail"] = note
			} else if got.code != 0 {
				stepFailure(entry, got.code, got.timedOut)
				entry["tail"] = either(got.logPath == "", "the request deadline expired before the check could start", logTail(got.logPath))
				if got.timedOut {
					entry["reason"] = "timed-out"
				} else if str(entry, "reason") == "" && toolMissing(got.code, str(entry, "tail")) {
					entry["reason"] = "tool-missing"
				}
			}
			if passed {
				cachePut(item.key, "check", rkey+"/"+check.ID, sha, "", got.seconds, "")
			} else if check.ofTheMachine() && item.hit && got.code != 0 && got.logPath != "" && !stopping.Load() && str(entry, "reason") == "" && !remove(cachePath(item.key)) && cacheGet(item.key) {
				entry["reason"], entry["tail"] = "machine-cache-retire-failed", "could not retire the old machine verdict: "+str(entry, "tail")
			}
			results[check.ID] = entry
		}
	}
	ordered, byStatus := make([]M, 0, len(planned)), map[string]int{}
	for _, item := range planned {
		row := results[item.check.ID]
		ordered = append(ordered, row)
		byStatus[str(row, "status")]++
	}
	elapsed := round3(time.Since(started).Seconds())
	return M{"status": either(!setupOK || byStatus["fail"] > 0, "fail", "pass"), "checks": ordered, "setup": setupReport,
		"seconds": elapsed,
		"counts":  M{"total": len(ordered), "cached": byStatus["cached"], "ran": ran, "failed": byStatus["fail"], "skipped": byStatus["not-run"]}}, nil
}
