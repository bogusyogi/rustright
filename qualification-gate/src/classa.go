// Parallel compile-free checks on a selected commit, cached by input.
package main

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// beforeCheck is the test seam of P248: nil in the gate, it is called at the start of each check's goroutine.
var beforeCheck func(item *planItem)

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
	cfg.ctxMu.Lock()
	history := cfg.history
	cfg.ctxMu.Unlock()
	historyKey := sync.OnceValues(func() (string, error) {
		if history != "" {
			return history, nil
		}
		return historyOf(repo, sha, trunkOf(repo))
	})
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
			gate, err := ownDigest()
			if err != nil { // P208 (26 December 2026): an unknown Gate is refused, never keyed on an empty digest
				return nil, err
			}
			item.extra = Extra{Dir: ".", Context: Context{Fingerprints: [][2]string{{"standard", standardRulesID}, {"gate", gate}}}}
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

// goCompiles is a command that compiles Go: go build, test, install, vet, run, or a compiler tool called by hand.
var goCompiles = regexp.MustCompile(`(^|[\s;&|("'/])go["']?\s+(-C\s+\S+\s+)?(build|test|install|vet|run|generate)\b|\bgo\s+list\s[^;&|]*-export\b|\bgo\s+tool\s+(compile|link|asm)\b`)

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

func classAPassed(repo, sha string, cfg *Config, named []string, lint bool) bool {
	planned, err := planChecks(repo, sha, cfg, named, lint)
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
	head, err := headOf(repo)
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
	panicked string // what a check panicked with: its fail, not the gate's end (P248)
}

// runCheck runs one check in its folder of the checkout. deadline is the request's (G16): a check is never given more time than is left of it.
func runCheck(repo string, item *planItem, logDir string, env Env, deadline float64) outcome {
	check := item.check
	logPath := filepath.Join(logDir, check.ID+".log")
	remove(logPath)
	cwd := filepath.Join(repo, filepath.FromSlash(check.Dir))
	if !isDir(cwd) {
		return outcome{127, 0, false, logPath, ""}
	}
	limit := float64(either(check.TimeoutS > 0, check.TimeoutS, checkTimeoutS))
	if check.Named {
		env = env.with("GATE_WORKSPACES", item.names)
	}
	code, seconds, timedOut := runLogged(check.Cmd, false, cwd, env, logPath, min(limit, max(deadline-now(), 0.001)))
	code = refusedExit(code, logPath) // P120: a compile refused inside the check is red whatever its shell returned (26 December 2026)
	return outcome{code, seconds, timedOut, logPath, ""}
}

// fmtCrate is the fmt check of one crate, `cargo fmt -p <crate> -- --check`: each crate keeps its own check and id.
var fmtCrate = regexp.MustCompile(`^cargo fmt -p ([\w-]+) -- --check$`)

// diffHeader is the header rustfmt gives each file it would change: `Diff in <path>:<line>:` (rustfmt 1.11) or `Diff in <path> at line <line>:`.
// The path is what comes before the last `:<digits>:`, so a Windows drive colon or a \\?\ prefix stays in it.
var diffHeader = regexp.MustCompile(`^Diff in (.+?)(?: at line \d+:|:\d+:)$`)

// fmtLine is the longest command line of a shared fmt run: Windows refuses more (error 206).
const fmtLine = 8000

// runFmtTogether runs the fmt checks of one folder and toolchain as one `cargo fmt -p a -p b ... -- --check` per command line of at most
// fmtLine characters. Exit 0 passes them all. Otherwise a crate whose files the output names is red with its own lines, and a crate that
// cannot be told apart is left out, so runCheck asks it alone. It answers for the checks it settled, keyed by planItem, and sets their
// began and ended times (indexed like todo) for the check that finds edited files.
func runFmtTogether(repo string, todo []*planItem, logDir string, env Env, deadline float64, began, ended []time.Time) map[*planItem]outcome {
	out := map[*planItem]outcome{}
	groups, order := map[string][]int{}, []string{}
	for i, item := range todo {
		// a check with a time limit of its own is not shared: its limit is its own, as runCheck gives it
		if !strings.HasPrefix(item.check.ID, "fmt-") || item.check.Named || item.check.TimeoutS > 0 || !fmtCrate.MatchString(item.check.Cmd) {
			continue
		}
		key := digestOf([]any{item.check.Dir, item.extra.Context})
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	for _, key := range order {
		idx := groups[key]
		cwd := filepath.Join(repo, filepath.FromSlash(todo[idx[0]].check.Dir))
		if len(idx) < 2 || !isDir(cwd) {
			continue
		}
		for _, batch := range fmtBatches(todo, idx) {
			start := time.Now()
			for i, settled := range fmtBatch(cwd, todo, batch, logDir, env, deadline) {
				out[todo[i]] = settled
				began[i], ended[i] = start, time.Now()
			}
		}
	}
	return out
}

// fmtBatches cuts the checks of one folder into runs whose command line stays within fmtLine.
func fmtBatches(todo []*planItem, idx []int) [][]int {
	var out [][]int
	var cur []int
	base := len("cargo fmt -- --check")
	size := base
	for _, i := range idx {
		add := len(" -p ") + len(fmtCrate.FindStringSubmatch(todo[i].check.Cmd)[1])
		if len(cur) > 0 && size+add > fmtLine {
			out = append(out, cur)
			cur, size = nil, base
		}
		cur, size = append(cur, i), size+add
	}
	return append(out, cur)
}

// fmtBatch runs one shared command and answers for each of its checks it settles, keyed by index in todo. A run that times out settles nothing.
func fmtBatch(cwd string, todo []*planItem, batch []int, logDir string, env Env, deadline float64) map[int]outcome {
	out := map[int]outcome{}
	// cargo fmt goes edition by edition and may stop after the first red one, so a crate that no line names was not seen: after a red
	// run the named crates are red, and the others are asked again together, until a run ends 0 or names none of them.
	for rest := batch; len(rest) > 0; {
		cmd, crates := fmtCommand(todo, rest)
		logPath := filepath.Join(logDir, "fmt-"+todo[rest[0]].check.ID+".log")
		remove(logPath) // runLogged appends: a round reads its own output only
		code, seconds, timedOut := runLogged(cmd, false, cwd, env, logPath, min(float64(checkTimeoutS), max(deadline-now(), 0.001)))
		if timedOut {
			return out // the rest are asked alone
		}
		share := seconds / float64(len(rest))
		if code == 0 {
			for _, i := range rest {
				lp := filepath.Join(logDir, todo[i].check.ID+".log")
				_ = os.WriteFile(lp, []byte("$ "+todo[i].check.Cmd+"\nchecked with "+strings.Join(crates, ", ")+" in one run: "+cmd+"\n"), 0o644)
				out[i] = outcome{0, share, false, lp, ""}
			}
			return out
		}
		reads := make([][]string, len(rest))
		for k, i := range rest {
			reads[k] = todo[i].check.Reads
		}
		own, asked, all := fmtVerdicts(fmtOutput(readText(logPath), cmd), cwd, reads)
		if all {
			return out
		}
		var next []int
		named := false
		for k, i := range rest {
			lp := filepath.Join(logDir, todo[i].check.ID+".log")
			switch {
			case asked[k]: // a file of two crates: runCheck asks this one alone
			case len(own[k]) > 0:
				_ = os.WriteFile(lp, []byte("$ "+todo[i].check.Cmd+"\n"+strings.Join(own[k], "\n")+"\n"), 0o644)
				out[i] = outcome{code, share, false, lp, ""}
				named = true
			default:
				next = append(next, i)
			}
		}
		if !named {
			return out // the run named none of the rest: each is asked alone
		}
		rest = next
	}
	return out
}

// fmtOutput is what a run said: runLogged writes its command first, as "$ <cmd>", and that line is not output.
func fmtOutput(logText, cmd string) string {
	return strings.TrimPrefix(logText, "$ "+cmd+"\n")
}

// fmtCommand is the one cargo fmt that checks the crates of idx, and their names.
func fmtCommand(todo []*planItem, idx []int) (string, []string) {
	cmd, crates := "cargo fmt", make([]string, len(idx))
	for k, i := range idx {
		crates[k] = fmtCrate.FindStringSubmatch(todo[i].check.Cmd)[1]
		cmd += " -p " + crates[k]
	}
	return cmd + " -- --check", crates
}

// ownsFile is whether a file of the commit, by its path from the folder of the check, is one a check reads: a folder read, or the file itself.
func ownsFile(reads []string, rel string) bool {
	for _, read := range reads {
		if r := cleanOrDot(read); r == "." || rel == r || strings.HasPrefix(rel, r+"/") {
			return true
		}
	}
	return false
}

// fmtVerdicts reads the output of a failed shared fmt run. The lines of each diff go to the one crate whose reads name its file (reads is
// by position in the run). A diff that two crates read marks both as asked alone; a line outside the diffs, an error, or a file that no
// crate reads sets all, and every crate is asked alone.
func fmtVerdicts(said, cwd string, reads [][]string) (own map[int][]string, asked map[int]bool, all bool) {
	own, asked = map[int][]string{}, map[int]bool{}
	type diff struct {
		file  string
		lines []string
	}
	var diffs []diff
	for _, line := range splitLines(said) {
		if m := diffHeader.FindStringSubmatch(line); m != nil {
			diffs = append(diffs, diff{file: m[1], lines: []string{line}})
			continue
		}
		if len(diffs) == 0 || strings.HasPrefix(line, "error") {
			return own, asked, true
		}
		diffs[len(diffs)-1].lines = append(diffs[len(diffs)-1].lines, line)
	}
	for _, d := range diffs {
		rel := relToFolder(cwd, d.file)
		var owners []int
		for k, rs := range reads {
			if !strings.HasPrefix(rel, "../") && ownsFile(rs, rel) {
				owners = append(owners, k)
			}
		}
		switch len(owners) {
		case 0:
			return own, asked, true
		case 1:
			own[owners[0]] = append(own[owners[0]], d.lines...)
		default:
			for _, k := range owners {
				asked[k] = true
			}
		}
	}
	return own, asked, false
}

// relToFolder is the path of a file rustfmt names, from the folder of its check, with / for separators. A Windows path may carry a
// \\?\ prefix; a file outside the folder keeps a ../ path, which no crate owns.
func relToFolder(cwd, file string) string {
	file = strings.ReplaceAll(strings.TrimPrefix(file, `\\?\`), `\`, "/")
	if !strings.HasPrefix(file, "/") && !(len(file) > 2 && file[1] == ':' && file[2] == '/') {
		return file
	}
	bases := []string{strings.ReplaceAll(cwd, `\`, "/")}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		bases = append(bases, strings.ReplaceAll(real, `\`, "/"))
	}
	for _, base := range bases {
		if at := len(strings.TrimSuffix(base, "/")) + 1; len(file) > at && strings.EqualFold(file[:at], strings.TrimSuffix(base, "/")+"/") {
			return file[at:]
		}
	}
	return "../" + file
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

var ownDigest = sync.OnceValues(func() (string, error) {
	exe, err := os.Executable()
	return ownDigestOf(exe, err)
})

// ownDigestOf is the digest of the file at exe, or the reason it is unknown.
func ownDigestOf(exe string, err error) (string, error) {
	if err != nil {
		return "", fmt.Errorf("the gate's own file is unknown: %w", err)
	}
	digest := fileDigest(exe)
	if digest == "" {
		return "", fmt.Errorf("the gate's own file %s could not be read", exe)
	}
	return digest, nil
}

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
	for _, item := range planned { // P119: Stage 1 compiles nothing, so a Go compile is refused by name before any check starts
		if !item.check.Standard && goCompiles.MatchString(item.check.Cmd) {
			return nil, refusal{"gate: check " + item.check.ID + " compiles Go (" + item.check.Cmd + "): Stage 1 compiles nothing. Move the command to a workspace's build or test step."}
		}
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
		shared := runFmtTogether(repo, todo, logDir, env, deadline, began, ended)
		var wg sync.WaitGroup
		for i, item := range todo {
			wg.Add(1)
			go func(i int, item *planItem) {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				defer func() { // P248: a panic in one check is its own fail; the other checks and the gate go on
					if r := recover(); r != nil {
						logPath := filepath.Join(logDir, item.check.ID+".log")
						appendLine(logPath, fmt.Sprintf("gate: the check panicked: %v", r))
						outcomes[i] = outcome{code: 1, logPath: logPath, panicked: fmt.Sprint(r)}
					}
				}()
				if beforeCheck != nil {
					beforeCheck(item)
				}
				if item.check.Standard {
					outcomes[i] = standardRow(repo, sha, filepath.Join(logDir, item.check.ID+".log"), item.noCargo)
					return
				}
				if settled, ok := shared[item]; ok {
					outcomes[i] = settled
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
			entry := M{"id": check.ID, "cmd": check.Cmd, "seconds": round3(got.seconds), "log": got.logPath} // P180: a failed check's command is shown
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
				if got.panicked != "" {
					entry["reason"] = "panicked"
				} else if got.timedOut {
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
	// the three slowest checks that ran, slowest first (P030)
	slowest := []M{}
	for _, row := range ordered {
		if secs, ok := row["seconds"].(float64); ok {
			slowest = append(slowest, M{"id": row["id"], "seconds": secs})
		}
	}
	slices.SortStableFunc(slowest, func(a, b M) int {
		if a["seconds"].(float64) > b["seconds"].(float64) {
			return -1
		} else if a["seconds"].(float64) < b["seconds"].(float64) {
			return 1
		}
		return 0
	})
	if len(slowest) > 3 {
		slowest = slowest[:3]
	}
	return M{"status": either(!setupOK || failed > 0, "fail", "pass"), "checks": ordered, "setup": setupReport,
		"seconds": elapsed, "slowest": slowest,
		"counts": M{"total": len(ordered), "cached": cached, "ran": ran, "failed": failed, "skipped": skipped}}, nil
}
