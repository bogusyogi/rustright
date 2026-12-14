// Parallel compile-free checks on a selected commit, cached by input.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	slotMu     sync.Mutex
	slotActive int
)

// takeSlot is one shared limit for every Class A check of every request: as
// many checks at once as the core budget. It is a count of its own, beside the
// broker's count of compiles, so for the length of a Class A run checks and
// compiles can together pass the budget. Checks are short and come before a
// request's builds; the overlap is with other requests' builds. The wait ends at
// the request's deadline (G16, reviewer O24): false, and no slot, if it came first.
func takeSlot(deadline float64) bool {
	for now() < deadline {
		slotMu.Lock()
		if slotActive < budgetNow() {
			slotActive++
			slotMu.Unlock()
			return true
		}
		slotMu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func giveSlot() {
	slotMu.Lock()
	slotActive--
	slotMu.Unlock()
}

var fnCache sync.Map

// fnmatch matches a shell pattern the way Python's fnmatchcase does: `*`
// matches anything, including "/".
func fnmatch(name, pattern string) bool {
	cached, ok := fnCache.Load(pattern)
	if !ok {
		var b strings.Builder
		b.WriteString("(?s)^")
		pat := []rune(pattern)
		for i := 0; i < len(pat); {
			c := pat[i]
			i++
			switch c {
			case '*':
				b.WriteString(".*")
			case '?':
				b.WriteString(".")
			case '[':
				j := i
				if j < len(pat) && pat[j] == '!' {
					j++
				}
				if j < len(pat) && pat[j] == ']' {
					j++
				}
				for j < len(pat) && pat[j] != ']' {
					j++
				}
				if j >= len(pat) {
					b.WriteString(`\[`)
					break
				}
				stuff := strings.ReplaceAll(string(pat[i:j]), `\`, `\\`)
				i = j + 1
				if strings.HasPrefix(stuff, "!") {
					stuff = "^" + stuff[1:]
				} else if strings.HasPrefix(stuff, "^") {
					stuff = `\` + stuff
				}
				b.WriteString("[" + stuff + "]")
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		b.WriteString("$")
		re, err := regexp.Compile(b.String())
		if err != nil {
			re = regexp.MustCompile("^" + regexp.QuoteMeta(pattern) + "$")
		}
		cached, _ = fnCache.LoadOrStore(pattern, re)
	}
	return cached.(*regexp.Regexp).MatchString(name)
}

func matchesAny(path string, patterns []string) bool {
	name := path[strings.LastIndex(path, "/")+1:]
	for _, pat := range patterns {
		if fnmatch(path, pat) || fnmatch(name, pat) {
			return true
		}
	}
	return false
}

// planItem is what one Class A check needs at a commit: nothing (a pass is
// stored), a whole run, or a run on some files.
type planItem struct {
	check *Check
	extra Extra
	mode  string // "whole" or "files"
	hit   bool
	// whole
	key    string
	inputs [][2]string
	// files
	slot   string
	listed [][2]string // the matched files: (path, blob)
	others [][2]string // every other file under `reads`
	todo   []string
}

// Per-file passes: for each path, the versions (blob ids) that have passed
// under this slot. Several are kept, so a job queued for one commit is not
// refused because another commit was checked in the meantime.
type fileRecord struct {
	Passed map[string][]string `json:"passed"`
}

const versionsKept = 32

func filesPath(slot string) string { return p("cache", "files", slot+".json") }

func (r *fileRecord) has(path, blob string) bool { return slices.Contains(r.Passed[path], blob) }

func (r *fileRecord) add(path, blob string) {
	if r.has(path, blob) {
		return
	}
	r.Passed[path] = lastN(append(r.Passed[path], blob), versionsKept)
}

func readFileRecord(slot string) (*fileRecord, bool) {
	rec := &fileRecord{}
	found := readJSONInto(filesPath(slot), rec) && used(filesPath(slot)) // read is used: gate trim goes by the last use
	if rec.Passed == nil {
		rec.Passed = map[string][]string{}
	}
	return rec, found
}

// compact keeps a very long input list out of the "why" record.
func compact(inputs [][2]string) [][2]string {
	if len(inputs) <= 2000 {
		return inputs
	}
	return [][2]string{{"(the other files it reads)", digestOf(sortedPairs(inputs))}}
}

func planChecks(repo, sha string, cfg *Config) ([]*planItem, error) {
	if err := cfg.checkGoPins(); err != nil {
		return nil, err
	}
	setup, err := setupKeys(repo, sha, cfg.Setup, "checks", cfg.checkSetupContext())
	if err != nil {
		return nil, err
	}
	// One question to git for every whole check together, and one listing
	// per distinct `reads` for the per-file checks. A git process per check
	// is slow on a large step list, and slower on a busy machine.
	var union []string
	seenPath := map[string]bool{}
	for _, check := range cfg.Checks {
		if len(check.Files) > 0 {
			continue
		}
		for _, path := range check.Reads {
			if name := cleanOrDot(path); !seenPath[name] {
				seenPath[name] = true
				union = append(union, name)
			}
		}
	}
	ids := map[string]string{}
	pairs, err := objectIDs(repo, sha, union)
	if err != nil {
		return nil, err
	}
	for _, pair := range pairs {
		ids[pair[0]] = pair[1]
	}
	listings := map[string][][2]string{}
	var out []*planItem
	for i := range cfg.Checks {
		check := &cfg.Checks[i]
		item := &planItem{check: check,
			extra: Extra{Dir: cleanOrDot(check.Dir), Setup: setup, Context: cfg.contextOfCheck(check)}}
		if check.ReadsCommit {
			item.extra.Context.Fingerprints = append([][2]string{{"selected-commit", sha}}, item.extra.Context.Fingerprints...)
		}
		if check.Standard {
			// RightKit also checks the source repository's identity. Never share admission by tree alone.
			origin, _ := gitLine(repo, "config", "--get", "remote.origin.url")
			branch, _ := gitLine(repo, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
			identity := digestOf([]string{realPath(repo), sha, origin, branch})
			item.extra = Extra{Dir: cleanOrDot(check.Dir), Context: Context{Fingerprints: [][2]string{{"floor", digestOf(check.Pins)}, {"source", identity}}}}
		}
		if len(check.Files) > 0 {
			listKey := strings.Join(check.Reads, "\x00")
			all, listed := listings[listKey]
			if !listed {
				if all, err = lsFiles(repo, sha, check.Reads); err != nil {
					return nil, err
				}
				listings[listKey] = all
			}
			for _, pair := range all {
				if matchesAny(pair[0], check.Files) {
					item.listed = append(item.listed, pair)
				} else {
					item.others = append(item.others, pair)
				}
			}
			item.mode = "files"
			item.slot = cacheKey("files", check.ID, check.Cmd, item.others, item.extra)
			done, _ := readFileRecord(item.slot)
			for _, pair := range item.listed {
				if !done.has(pair[0], pair[1]) {
					item.todo = append(item.todo, pair[0])
				}
			}
			item.hit = len(item.todo) == 0
		} else {
			var inputs [][2]string
			for _, path := range check.Reads {
				name := cleanOrDot(path)
				inputs = append(inputs, [2]string{name, ids[name]})
			}
			item.mode = "whole"
			item.inputs = inputs
			item.key = cacheKey("check", check.ID, strings.Join(append([]string{check.Cmd}, check.Pins...), "\x00"), inputs, item.extra)
			item.hit = cacheGet(item.key)
		}
		out = append(out, item)
	}
	if rkey, err := repoKey(repo); err != nil || !setupIntact(repo, sha, cfg.Setup, p("builds", rkey, "check-src"), p("builds", rkey, "check-setup"), "checks", cfg.checkSetupContext()) {
		for _, item := range out { // what the checks' setup left is not there to stand on
			if item.check.Standard { // which the standard check never stands on: it runs in a copy of its own
				continue
			}
			item.hit, item.todo = false, nil
			for _, pair := range item.listed {
				item.todo = append(item.todo, pair[0])
			}
		}
	}
	return out, nil
}

// classAPassed is true when every Class A check is satisfied for that
// commit. The runner asks this at the broker's door; it never runs a check
// itself.
// blueprintPlan is the key of the Blueprint row: the content of every file
// it must cover, the tool itself, and the step list's context.
type blueprintItem struct {
	key    string
	paths  []string
	inputs [][2]string
	extra  Extra
	hit    bool
}

func blueprintPlan(repo, sha string, cfg *Config) (*blueprintItem, error) {
	files, err := lsFiles(repo, sha, []string{"."})
	if err != nil {
		return nil, err
	}
	item := &blueprintItem{}
	for _, f := range files {
		for _, ext := range cfg.Blueprint.Extensions {
			if strings.HasSuffix(f[0], ext) {
				item.paths = append(item.paths, f[0])
				item.inputs = append(item.inputs, f)
				break
			}
		}
	}
	// A stored pass is for the whole commit, not only the files Blueprint
	// must cover: a changed tsconfig.json or lockfile changes its answer.
	tree, err := gitRun(repo, nil, "", "rev-parse", sha+"^{tree}")
	if err != nil {
		return nil, err
	}
	item.inputs = append(item.inputs, [2]string{"<the whole commit>", strings.TrimSpace(tree)})
	identity := toolIdentity(cfg.Blueprint.ToolFiles)
	if identity == "" {
		return nil, fmt.Errorf("Blueprint tool identity unavailable")
	}
	item.extra = Extra{Dir: identity, Setup: cfg.Blueprint.Extensions, Context: cfg.contextFor(".", "node")}
	item.key = cacheKey("blueprint", blueprintRow, strings.Join(cfg.Blueprint.Argv, " "), item.inputs, item.extra)
	item.hit = cacheGet(item.key)
	return item, nil
}

func classAPassed(repo, sha string, cfg *Config) bool {
	rkey, err := repoKey(repo)
	if err != nil {
		return false
	}
	tree, err := treeOf(repo, sha)
	if err != nil {
		return false
	}
	verdict := readJSON(p("verdicts", rkey, sha+".json"))
	if str(verdict, "schema") != "rightkit.class-a-verdict/1" || str(verdict, "commit") != sha || str(verdict, "tree") != tree || str(verdict, "repoKey") != rkey || str(verdict, "workspace") != "." || str(verdict, "status") != "pass" || str(verdict, "policyDigest") != cfg.digest() {
		return false
	}
	scans := objs(verdict["scans"])
	count, ok := num(verdict, "scanCount")
	if !ok || count != float64(len(scans)) || len(scans) == 0 {
		return false
	}
	ids := map[string]bool{}
	for _, row := range scans {
		id := str(row, "id")
		if id == "" || ids[id] || str(row, "status") != "pass" {
			return false
		}
		ids[id] = true
	}
	expected := len(cfg.Checks)
	if cfg.Blueprint != nil {
		expected++
		if !ids[blueprintRow] {
			return false
		}
	}
	if len(ids) != expected {
		return false
	}
	for _, check := range cfg.Checks {
		if !ids[check.ID] {
			return false
		}
	}
	planned, err := planChecks(repo, sha, cfg)
	if err != nil {
		return false
	}
	if cfg.Blueprint != nil {
		if item, err := blueprintPlan(repo, sha, cfg); err != nil || !item.hit {
			return false
		}
	}
	for _, item := range planned {
		if !item.hit {
			return false
		}
	}
	return true
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9@%+=:,./_-]+$`)

func shellQuote(path string) string {
	if exeSuffix != "" {
		return `"` + path + `"`
	}
	if shellSafe.MatchString(path) {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'"
}

// checkCommands: a whole check is one command. A per-file check is the
// command with the files to look at, split so no command line grows too long.
func checkCommands(check *Check, todo []string, perFile bool) []string {
	if !perFile {
		return []string{check.Cmd}
	}
	var batches [][]string
	var batch []string
	size := 0
	for _, path := range todo {
		quoted := shellQuote(path)
		if len(batch) > 0 && (len(batch) >= 100 || size+len(quoted) > 6000) {
			batches = append(batches, batch)
			batch, size = nil, 0
		}
		batch = append(batch, quoted)
		size += len(quoted) + 1
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	var out []string
	for _, b := range batches {
		files := strings.Join(b, " ")
		out = append(out, either(strings.Contains(check.Cmd, "{files}"), strings.ReplaceAll(check.Cmd, "{files}", files), check.Cmd+" "+files))
	}
	return out
}

type outcome struct {
	code     int
	seconds  float64
	timedOut bool
	logPath  string
}

// deadline is the request's (G16): a check is never given more time than is left of it.
func runCheck(src string, item *planItem, logDir string, env Env, deadline float64) outcome {
	check := item.check
	logPath := filepath.Join(logDir, check.ID+".log")
	remove(logPath)
	cwd := filepath.Join(src, filepath.FromSlash(check.Dir))
	if !isDir(cwd) {
		return outcome{127, 0, false, logPath}
	}
	perFile := item.mode == "files"
	todo := item.todo
	if dir := cleanOrDot(check.Dir); perFile && dir != "." {
		base := dir + "/"
		up, _ := filepath.Rel(cwd, src)
		adjusted := make([]string, len(todo))
		for i, path := range todo {
			if strings.HasPrefix(path, base) {
				adjusted[i] = filepath.FromSlash(path[len(base):])
			} else {
				adjusted[i] = filepath.Join(up, filepath.FromSlash(path))
			}
		}
		todo = adjusted
	}
	for i := 0; i+1 < len(check.Pins); i += 2 { // the standard check runs only as pinned
		raw, err := os.ReadFile(check.Pins[i])
		if got := sha256Hex(raw); err != nil || got != check.Pins[i+1] {
			_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
			_ = os.WriteFile(logPath, fmt.Appendf(nil, "%s is not the standard check floor.json pins (%v, sha256 %s)\n", check.Pins[i], err, got), 0o644)
			return outcome{126, 0, false, logPath}
		}
	}
	// A per-file check's batches run at once, each in a slot of its own (O5, 11 December: they ran one after
	// another in one slot while others stood free), each to a log of its own, put together in order after.
	cmds := checkCommands(check, todo, perFile)
	got := make([]outcome, len(cmds))
	var wg sync.WaitGroup
	for i, cmd := range cmds {
		wg.Add(1)
		go func(i int, cmd string) {
			defer wg.Done()
			log := either(len(cmds) == 1, logPath, fmt.Sprintf("%s.%d", logPath, i+1))
			// Work whose request is out of time is not started after waiting for a slot, and is never given time past
			// its deadline (G16, reviewer O24).
			if !takeSlot(deadline) {
				_ = os.WriteFile(log, []byte("not run: the request's deadline passed while it waited for a place\n"), 0o644)
				got[i] = outcome{124, 0, true, log}
				return
			}
			defer giveSlot()
			// The check's own lease, bound to its process tree once started: what Go's stand-in reads as Class A,
			// never the lane variable alone, and never a lease to compile, sign or link a test (Gate boss, 13 December).
			lease, held := randomHex(16), M{"job": "class-a", "stage": "check", "ops": []string{"check"}}
			_ = writeJSON(p("leases", lease), held)
			defer endLease(lease)
			limit := float64(either(check.TimeoutS > 0, check.TimeoutS, checkTimeoutS))
			code, seconds, timedOut := runLogged(cmd, check.Standard, cwd, env.with("GATE_LEASE", lease), log, min(limit, max(deadline-now(), 0.001)), func(pid int) {
				held["root"], held["root_started"] = pid, strconv.FormatInt(started(pid), 10)
				_ = writeJSON(p("leases", lease), held)
			})
			got[i] = outcome{code, seconds, timedOut, log}
		}(i, cmd)
	}
	wg.Wait()
	result := outcome{0, 0, false, logPath}
	var joined []byte
	for _, o := range got {
		result.seconds += o.seconds
		if result.code == 0 && o.code != 0 {
			result.code, result.timedOut = o.code, o.timedOut
		}
		if o.logPath != logPath {
			raw, _ := os.ReadFile(o.logPath)
			joined = append(joined, raw...)
			remove(o.logPath)
		}
	}
	if len(cmds) > 1 {
		_ = os.WriteFile(logPath, joined, 0o644)
	}
	return result
}

// restoreFiles puts tracked files of a gate-owned copy back as the commit
// has them.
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

// classARun runs every check that is not already satisfied, against the
// committed files.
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
	base := p("builds", rkey)
	// Admission's standard check has a copy of its own: sharing the checks' copy, it ran on what the app's setup
	// left there and, syncing a new commit, removed it.
	copyOf := either(cfg.copyOf == "", "check", cfg.copyOf)
	src := filepath.Join(base, copyOf+"-src")
	index := filepath.Join(base, copyOf+"-index")
	var env Env
	var bp *blueprintItem
	if cfg.Blueprint != nil {
		if bp, err = blueprintPlan(repo, sha, cfg); err != nil {
			return nil, err
		}
	}
	if len(todo) > 0 || (bp != nil && !bp.hit) {
		ctx := cfg.checkSetupContext()
		if _, _, err := syncCopy(repo, sha, src, index, setupKeep(repo, sha, cfg.Setup, filepath.Join(base, copyOf+"-setup"), ".", "checks")); err != nil {
			return nil, err
		}
		if moved := copyIdentity(sha, src); moved != "" {
			return nil, fmt.Errorf("Class A: %s", moved)
		}
		env = stepEnv(cfg.Env).with("GATE_COMMIT", sha, "GATE_HOME", home(), "GATE_LANE", "check").with(goEnv("1")...) // a check is one place
		if copyOf == "standard" {
			env["GATE_SOURCE_REPO"] = repo
		}
		// With the stand-in in place and no lease, a check that tries to
		// compile Rust is refused: Class A must compile nothing.
		if wrapper := standinPath(); wrapper != "" {
			env["RUSTC_WRAPPER"], env["RUSTDOC"] = wrapper, wrapper
		}
		setupReport, setupOK = setupRun(repo, sha, cfg.Setup, src, filepath.Join(base, copyOf+"-setup"),
			env.with("GATE_LANE", "setup"), logDir, func() float64 { return deadline - now() }, "checks", ctx, nil,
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
		// A setup step may not change the commit's files: the checks would
		// judge other files under the commit's name.
		outcomes := make([]outcome, len(todo))
		var wg sync.WaitGroup
		for i, item := range todo {
			wg.Add(1)
			go func(i int, item *planItem) {
				defer wg.Done()
				outcomes[i] = runCheck(src, item, logDir, env, deadline)
			}(i, item)
		}
		wg.Wait()
		if moved := copyIdentity(sha, src); moved != "" {
			return nil, fmt.Errorf("Class A: %s", moved)
		}
		// A check must leave the files it checks as they are. If one did
		// not, put the files back and fail every check that ran beside it:
		// each runs once (G2), so none is run again to find which.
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
			if item.mode == "files" {
				entry["files"] = fmt.Sprintf("%d of %d", len(item.todo), len(item.listed))
				done, known := readFileRecord(item.slot)
				if !known {
					entry["why"] = whyMissed("files", rkey+"/"+check.ID, check.Cmd, compact(item.others), item.extra)
				}
				if passed {
					for _, pair := range item.listed {
						done.add(pair[0], pair[1])
					}
					_ = writeJSON(filesPath(item.slot), done)
					cacheNote("files", rkey+"/"+check.ID, check.Cmd, compact(item.others), item.extra, got.seconds)
				}
			} else {
				pinned := strings.Join(append([]string{check.Cmd}, check.Pins...), "\x00") // a changed pin is a changed command
				entry["why"] = whyMissed("check", rkey+"/"+check.ID, pinned, item.inputs, item.extra)
				if passed {
					cachePut(item.key, "check", rkey+"/"+check.ID, sha, "", got.seconds, pinned, item.inputs, item.extra)
				}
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
	if bp != nil {
		row := M{"id": blueprintRow, "status": "cached"}
		if !bp.hit && !setupOK {
			row["status"] = "not-run"
		} else if !bp.hit {
			ran++
			began := time.Now()
			logPath := filepath.Join(logDir, "blueprint.log")
			why := blueprintRun(cfg.Blueprint, repo, sha, src, bp.paths, env.with("GATE_LANE", "check"), logPath)
			seconds := time.Since(began).Seconds()
			row = M{"id": blueprintRow, "status": "pass", "seconds": round3(seconds), "log": logPath}
			if why != "" {
				row["status"], row["tail"] = "fail", "Blueprint: "+why
			} else {
				cachePut(bp.key, "blueprint", blueprintRow, sha, "", seconds, strings.Join(cfg.Blueprint.Argv, " "), bp.inputs, bp.extra)
			}
		}
		ordered = append(ordered, row)
	}
	cached, failed, skipped := 0, 0, 0
	ruleIDs, slowest := make([]string, 0, len(ordered)), make([]SlowCheck, 0, len(ordered))
	for _, row := range ordered {
		if id := str(row, "id"); id != "" {
			ruleIDs = append(ruleIDs, id)
			if sec, ok := num(row, "seconds"); ok {
				slowest = append(slowest, SlowCheck{ID: id, Seconds: round3(sec)})
			}
		}
		switch row["status"] {
		case "cached":
			cached++
		case "fail":
			failed++
		case "not-run":
			skipped++
		}
	}
	slices.Sort(ruleIDs)
	slices.SortFunc(slowest, func(a, b SlowCheck) int {
		if a.Seconds != b.Seconds {
			return either(a.Seconds > b.Seconds, -1, 1)
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(slowest) > 3 {
		slowest = slowest[:3]
	}
	elapsed := round3(time.Since(started).Seconds())
	return M{"status": either(!setupOK || failed > 0, "fail", "pass"), "checks": ordered, "setup": setupReport,
		"seconds": elapsed, "budget_s": 180.0, "within_budget": elapsed <= 180.0, "slowest": slowest,
		"rule_ids": ruleIDs, "step_list_sha256": cfg.digest(),
		"counts": ClassACounts{Total: len(ordered), Cached: cached, Ran: ran, Failed: failed, Skipped: skipped}}, nil
}
