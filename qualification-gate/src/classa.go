// Parallel compile-free checks on a selected commit, cached by input.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// planItem is what one Class A check needs at a commit: nothing (a pass is stored) or a run.
type planItem struct {
	check  *Check
	extra  Extra
	hit    bool
	key    string
	inputs [][2]string
}

func planChecks(repo, sha string, cfg *Config) ([]*planItem, error) {
	if err := cfg.checkGoPins(); err != nil {
		return nil, err
	}
	setup, err := setupKeys(repo, sha, cfg.Setup, "checks", cfg.checkSetupContext())
	if err != nil {
		return nil, err
	}
	// One Git query names the blob of everything the checks read.
	var union []string
	for _, check := range cfg.Checks {
		for _, path := range check.Reads {
			if name := cleanOrDot(path); !slices.Contains(union, name) {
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
		item := &planItem{check: check,
			extra: Extra{Dir: cleanOrDot(check.Dir), Setup: setup, Context: cfg.contextOfCheck(check)}}
		if check.ReadsCommit {
			item.extra.Context.Fingerprints = append([][2]string{{"selected-commit", sha}}, item.extra.Context.Fingerprints...)
		}
		if check.Standard {
			// The gate's own rules over the commit: no tool, setup or toolchain is part of its answer.
			item.extra = Extra{Dir: ".", Context: Context{Fingerprints: [][2]string{{"standard", standardRulesID}}}}
		}
		for _, path := range check.Reads {
			name := cleanOrDot(path)
			item.inputs = append(item.inputs, [2]string{name, ids[name]})
		}
		item.key = cacheKey("check", check.ID, check.Cmd, item.inputs, item.extra)
		item.hit = cacheGet(item.key)
		out = append(out, item)
	}
	rkey, err := repoKey(repo)
	copies, _ := filepath.Glob(p("builds", rkey, "check*-src"))
	if err != nil || len(cfg.Setup) > 0 && !slices.ContainsFunc(copies, func(src string) bool {
		return setupIntact(repo, sha, cfg.Setup, src, strings.TrimSuffix(src, "-src")+"-setup", "checks", cfg.checkSetupContext())
	}) {
		for _, item := range out { // what the checks' setup left is not there to stand on
			if item.check.Standard { // which the standard check never stands on: it reads the commit
				continue
			}
			item.hit = false
		}
	}
	return out, nil
}

func classAPassed(repo, sha string, cfg *Config) bool {
	planned, err := planChecks(repo, sha, cfg)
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

// runCheck runs one check in its folder of the check copy. deadline is the request's (G16): a check is never given more time than is left of it.
func runCheck(src string, item *planItem, logDir string, env Env, deadline float64) outcome {
	check := item.check
	logPath := filepath.Join(logDir, check.ID+".log")
	remove(logPath)
	cwd := filepath.Join(src, filepath.FromSlash(check.Dir))
	if !isDir(cwd) {
		return outcome{127, 0, false, logPath}
	}
	limit := float64(either(check.TimeoutS > 0, check.TimeoutS, checkTimeoutS))
	code, seconds, timedOut := runLogged(check.Cmd, false, cwd, env, logPath, min(limit, max(deadline-now(), 0.001)))
	return outcome{code, seconds, timedOut, logPath}
}

// restoreFiles puts tracked files of a gate-owned copy back as the commit has them.
func restoreFiles(repo, dest, indexFile string, files []string) {
	env, err := copyEnv(repo, dest, indexFile)
	if err != nil || len(files) == 0 {
		return
	}
	_, _ = gitRun(dest, env, strings.Join(files, "\x00")+"\x00", "checkout-index", "-f", "-z", "--stdin")
}

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[name] = true
	}
	return out
}

// checkCopy takes a copy of the commit nobody checks in: any number of preflights run at once, each in its own. Four stay
// for the next ones, with what their setup made. Call done at the end.
func checkCopy(rkey string) (copyOf string, done func()) {
	for n := 1; ; n++ {
		copyOf = either(n == 1, "check", fmt.Sprintf("check-%d", n))
		at := p("builds", rkey, copyOf)
		if lock := (&OsLock{path: at + ".lock"}); lock.acquire() {
			return copyOf, func() {
				if n > 4 {
					_ = os.RemoveAll(at + "-src")
					_ = os.RemoveAll(at + "-setup")
				}
				lock.release()
			}
		}
	}
}

// classARun runs every check that is not already satisfied, against the committed files.
func classARun(repo, sha string, cfg *Config, rkey, logDir string, deadline float64) (M, error) {
	started := time.Now()
	planned, err := planChecks(repo, sha, cfg)
	if err != nil {
		return nil, err
	}
	results := map[string]M{}
	var todo []*planItem
	for _, item := range planned {
		if item.hit {
			results[item.check.ID] = M{"id": item.check.ID, "status": "cached"}
		} else {
			todo = append(todo, item)
		}
	}
	setupReport, ran, setupOK := []M{}, 0, true
	base, copyOf := p("builds", rkey), "check"
	if len(todo) > 0 {
		taken, done := checkCopy(rkey)
		defer done()
		copyOf = taken
	}
	src := filepath.Join(base, copyOf+"-src")
	index := filepath.Join(base, copyOf+"-index")
	var env Env
	if len(todo) > 0 {
		ctx := cfg.checkSetupContext()
		if _, _, err := syncCopy(repo, sha, src, index, setupKeep(repo, sha, cfg.Setup, filepath.Join(base, copyOf+"-setup"), ".", "checks")); err != nil {
			return nil, err
		}
		if moved := copyIdentity(sha, src); moved != "" {
			return nil, fmt.Errorf("Class A: %s", moved)
		}
		env = stepEnv(cfg.Env).with("GATE_COMMIT", sha, "GATE_HOME", home(), "GATE_LANE", "check").with(goEnv("1")...) // a check is one place
		env = tripwireEnv(env)                                                                                         // a check that tries to compile Rust is refused: Stage 1 compiles nothing
		setupReport, setupOK = setupRun(repo, sha, cfg.Setup, src, filepath.Join(base, copyOf+"-setup"),
			env.with("GATE_LANE", "setup"), logDir, func() float64 { return deadline - now() }, "checks", ctx,
			func() string { return setupCopyProblem(repo, sha, src, index) })
	}
	differs := func() []string {
		files, known := copyDiffers(repo, sha, src, index, true)
		if !known {
			return []string{"<unverifiable checkout>"}
		}
		return files
	}
	if len(todo) > 0 && !setupOK {
		for _, item := range todo {
			results[item.check.ID] = M{"id": item.check.ID, "status": "not-run"}
		}
	} else if len(todo) > 0 {
		// A setup step may not change the commit's files: the checks would judge other files under the commit's name.
		outcomes, slots := make([]outcome, len(todo)), make(chan struct{}, budgetNow()) // the checks share the machine's cores
		var wg sync.WaitGroup
		for i, item := range todo {
			wg.Add(1)
			go func(i int, item *planItem) {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				if item.check.Standard {
					outcomes[i] = standardRow(repo, sha, filepath.Join(logDir, item.check.ID+".log"))
					return
				}
				outcomes[i] = runCheck(src, item, logDir, env, deadline)
			}(i, item)
		}
		wg.Wait()
		if moved := copyIdentity(sha, src); moved != "" {
			return nil, fmt.Errorf("Class A: %s", moved)
		}
		// G2. Restore modified inputs and fail the concurrent batch. Checking again would run a check twice.
		edited := map[string][]string{}
		if changed := differs(); len(changed) > 0 {
			if setOf(changed)["<unverifiable checkout>"] {
				return nil, fmt.Errorf("Class A checkout cannot be verified after checks")
			}
			restoreFiles(repo, src, index, changed)
			for _, item := range todo {
				edited[item.check.ID] = changed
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
				note := "tracked files changed while the checks of this request ran: " + strings.Join(files, ", ") +
					"\nA Class A check must leave tracked files as they are. No pass was stored for any of them."
				appendLine(got.logPath, "\n"+note)
				entry["exit"] = got.code
				entry["timed_out"] = false
				entry["edited"] = files
				entry["tail"] = note
			} else if got.code != 0 {
				entry["exit"] = got.code
				entry["timed_out"] = got.timedOut
				entry["tail"] = logTail(got.logPath)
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
