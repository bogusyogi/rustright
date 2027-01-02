package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Pin preparation is an authoring step. Never write a checkout after it
// enters qualification, or substitute a newer tree for a requested commit.
func liveBuild(a *parsed) bool {
	return !a.flag["release"] && a.one("to", "build") == "build" && (a.one("commit", "") == "" || pinned) &&
		!pinCI()
}

func pinCI() bool {
	for _, k := range []string{"GITHUB_ACTIONS", "CI"} {
		if !slices.Contains([]string{"", "false", "no", "0"}, strings.ToLower(strings.TrimSpace(os.Getenv(k)))) {
			return true
		}
	}
	return false
}

// A repair proposal can describe changes to the exact head. It never
// applies them, admits a build, or grants manual upgrade privileges.
func repairProposal(a *parsed) bool {
	return a.flag["rightkit"] && a.flag["dry-run"] && a.flag["json"] && a.one("repair-plan", "") != ""
}
func mechanicalBuild(a *parsed) bool { return repairProposal(a) || liveBuild(a) && !a.flag["rightkit"] }

func lockRightKit(a *parsed, seconds int) int {
	if pinCI() && !a.flag["dry-run"] {
		return refused(a, refusal{"CI requires committed dependencies"})
	}
	if a.flag["offline"] || len(a.val["workspace"]) != 0 {
		return refused(a, refusal{"gate lock --rightkit checks one entire consumer online, including its shared locks"})
	}
	if repairProposal(a) {
		a.val["commit"] = []string{a.one("repair-plan", "")}
	}
	r, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err = notBuiltHere(r.repo); err != nil {
		return refused(a, err)
	}
	if repairProposal(a) {
		head, e := gitLine(r.repo, "rev-parse", "HEAD")
		if e != nil || head != r.sha || r.sha != a.one("repair-plan", "") || folderProblem(r.repo, r.sha) != "" {
			return refused(a, refusal{"repair plan requires the exact clean checked-out commit"})
		}
	}
	next, code := r.preparePins(a, seconds)
	if code != exitOK {
		return code
	}
	if repairProposal(a) {
		if folderProblem(r.repo, r.sha) != "" {
			return refused(a, refusal{"checkout changed during planning"})
		}
		printJSON(M{"schema": "gate.repair/1", "commit": r.sha, "tree": r.tree, "files": next.repairFiles, "status": "proposed"})
		return exitOK
	}
	if a.flag["dry-run"] {
		a.show(M{"status": "pass", "commit": r.sha, "tree": r.tree, "pins": r.pins, "dry_run": true, "would_update": next.updated}, func(M) {
			if len(next.updated) == 0 {
				eprint("No RightKit updates needed.")
			} else {
				eprint("Would update: " + strings.Join(next.updated, ", "))
			}
		})
		return exitOK
	}
	if !next.admitPins() {
		return next.reportPreflight(a)
	}
	a.show(M{"status": "pass", "commit": next.sha, "tree": next.tree, "pins": next.pins, "updated": next.updated}, func(M) {
		if len(next.updated) == 0 {
			eprint("No RightKit updates needed.")
		}
	})
	return exitOK
}

func (r *stageRun) preparePins(a *parsed, seconds int) (*stageRun, int) {
	started := time.Now()
	deadline := now() + float64(seconds)
	mechanical := mechanicalBuild(a) && r.hasMechanical()
	verdict := "failed"
	var next *stageRun
	defer func() {
		if next == nil {
			next = r
		}
		if verdict == "failed" && history != nil {
			history.mu.Lock()
			history.repairFailed = true
			history.mu.Unlock()
			recordPinRows(r, "refused")
		}
		history.interval("repair", "development", started, time.Now(), M{"status": verdict, "input_count": len(next.updated)})
	}()
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		r.pins = observePins(r.repo, r.sha)
		if !mechanical && r.pins["status"] == "current" && len(objs(r.pins["age_updates"])) == 0 {
			verdict = "current"
			return r, exitOK
		}
		next, err = r.refreshPins(a, deadline)
		if !errors.Is(err, releaseMoved) || now() >= deadline || stopping.Load() {
			break
		}
	}
	if err != nil {
		r.preflight = M{"status": "fail", "repo": r.repo, "tree": r.tree, "commit": r.sha, "error": "Development repair: " + err.Error()}
		if lines := pinLines(r.pins); len(lines) > 0 {
			eprint(strings.Join(lines, "\n"))
		}
		return r, r.reportPreflight(a)
	}
	verdict = "current"
	if len(next.updated) > 0 {
		verdict = "refreshed"
	}
	if !a.flag["dry-run"] && len(next.updated) > 0 {
		eprint("Gate repaired before qualification: " + strings.Join(next.updated, ", "))
	}
	return next, exitOK
}

var releaseMoved = errors.New("a newer RightKit release landed during resolution")

// All dependencies are resolved against the same set of requested versions.
// An incompatible transitive requirement must stop the whole update.
type pinPlan struct {
	run           *stageRun
	deadline      float64
	files         map[string]bool
	before, after map[string]string
	locks         map[string]bool
	rows          map[string][]M
}

func (r *stageRun) refreshPins(a *parsed, deadline float64) (*stageRun, error) {
	if why := str(r.pins, "reason"); why != "" {
		return nil, fmt.Errorf("%s", why)
	}
	lock := &OsLock{path: p("builds", r.rkey, "lock.lock")}
	if !acquireSoon(lock) {
		return nil, fmt.Errorf("another dependency refresh is active in this repository")
	}
	defer lock.release()

	if why := folderProblem(r.repo, r.sha); why != "" {
		return nil, fmt.Errorf("%s", why)
	}
	files, _, err := commitFiles(r.repo, r.sha, deadline)
	if err != nil {
		return nil, err
	}
	plan := pinPlan{r, deadline, files, map[string]string{}, map[string]string{}, map[string]bool{}, map[string][]M{}}
	for _, row := range objs(r.pins["pins"]) {
		switch str(row, "status") {
		case "current":
			continue
		case "retired":
			return nil, fmt.Errorf("%s: %s: %s", str(row, "lock"), str(row, "name"), str(row, "reason"))
		case "local-drift":
			plan.locks[str(row, "lock")] = true
			continue
		case "behind", "withdrawn":
			if (!a.flag["rightkit"] || repairProposal(a)) && (row["kind"] == "crate" || row["kind"] == "npm") {
				old, v := str(row, "locked"), str(row, "latest")
				if !sameLine(old, v) || verOrder(v, old) <= 0 || strings.Contains(strings.SplitN(v, "+", 2)[0], "-") {
					return nil, fmt.Errorf("%s: %s %s -> %s needs an explicit compatible dependency decision (%s)", str(row, "lock"), str(row, "name"), old, v, str(row, "status"))
				}
			}
			if str(row, "latest") != "" {
				file := str(row, "lock")
				plan.rows[file] = append(plan.rows[file], row)
				if path.Base(file) == "pnpm-lock.yaml" {
					// The package may be a transitive dependency. Its age
					// selector belongs to the workspace that owns this lock.
					workspace := path.Join(path.Dir(file), "pnpm-workspace.yaml")
					if files[workspace] {
						plan.rows[workspace] = append(plan.rows[workspace], row)
					}
				}
				continue
			}
		}
		return nil, fmt.Errorf("%s in %s cannot be safely advanced (%s). Check its release, source & registry access", str(row, "name"), str(row, "lock"), str(row, "status"))
	}
	for _, file := range slices.Sorted(maps.Keys(plan.rows)) {
		if err := plan.prepare(file); err != nil {
			return nil, err
		}
	}
	// A lock already at latest can still lack the precise age entry needed
	// by the frozen install. Repair it without asking pnpm to rewrite a lock.
	for _, item := range objs(r.pins["age_updates"]) {
		file := str(item, "file")
		text, err := plan.disk(file)
		if err != nil {
			return nil, err
		}
		if edited, ok := plan.after[file]; ok {
			text = edited
		}
		plan.after[file] = refreshNPMAges(text, map[string]string{str(item, "name"): str(item, "version")})
	}
	if err := plan.resolve(!a.flag["dry-run"]); err != nil {
		return nil, err
	}
	if mechanicalBuild(a) && r.hasMechanical() {
		if err := plan.mechanical(); err != nil {
			return nil, err
		}
		if len(plan.after) == 0 && r.pins["status"] == "current" {
			return r, nil
		}
	}
	if now() >= deadline || stopping.Load() {
		return nil, fmt.Errorf("stopped before the checkout changed")
	}
	if proof := checkPins(r.repo, r.sha, plan.after); proof["status"] != "current" {
		for _, row := range objs(proof["pins"]) {
			if row["status"] != "behind" {
				continue
			}
			for _, old := range objs(r.pins["pins"]) {
				if old["lock"] == row["lock"] && old["kind"] == row["kind"] && old["name"] == row["name"] &&
					old["latest"] == row["locked"] && row["latest"] != old["latest"] {
					return nil, fmt.Errorf("%w: %s now needs %s", releaseMoved, str(row, "name"), str(row, "latest"))
				}
			}
		}
		return nil, fmt.Errorf("resolved inputs are still stale or unverified. Check the dependency requiring the older release.\n%s", strings.Join(pinLines(proof), "\n"))
	}
	if a.flag["dry-run"] {
		if why := folderProblem(r.repo, r.sha); why != "" {
			return nil, fmt.Errorf("%s", why)
		}
		r.updated = slices.Sorted(maps.Keys(plan.after))
		if repairProposal(a) {
			size := 0
			for _, file := range r.updated {
				raw := []byte(plan.after[file])
				size += len(raw)
				if !files[file] || len(r.updated) > 64 || size > 4<<20 {
					return nil, fmt.Errorf("repair outside existing-file or size limit: %s", file)
				}
				reason := repairReason(file)
				if reason == "" {
					reason = "dependency_refresh"
				}
				r.repairFiles = append(r.repairFiles, M{"path": file, "reason": reason, "before": sha256Hex([]byte(plan.before[file])), "after": sha256Hex(raw), "contents": base64.StdEncoding.EncodeToString(raw)})
			}
		}
		return r, nil
	}
	return plan.apply(a)
}

func (u *pinPlan) disk(file string) (string, error) {
	if saved, ok := u.before[file]; ok {
		return saved, nil
	}
	if !filepath.IsLocal(file) || filepath.ToSlash(filepath.Clean(file)) != file {
		return "", fmt.Errorf("invalid dependency path %q", file)
	}
	loc := filepath.Join(u.run.repo, filepath.FromSlash(file))
	for at := filepath.Dir(loc); at != u.run.repo; at = filepath.Dir(at) {
		info, err := os.Lstat(at)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || at == filepath.Dir(at) {
			return "", fmt.Errorf("%s has a non-directory or linked parent", file)
		}
	}
	info, err := os.Lstat(loc)
	if !u.files[file] && os.IsNotExist(err) {
		return "", nil
	}
	if !u.files[file] || err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("cannot edit a missing, linked or ignored dependency file %s", file)
	}
	raw, err := os.ReadFile(loc)
	if err != nil {
		return "", err
	}
	u.before[file] = string(raw)
	return string(raw), nil
}

func (u *pinPlan) prepare(file string) error {
	text, err := u.disk(file)
	if err != nil {
		return err
	}
	latest := map[string]string{}
	for _, row := range u.rows[file] {
		name, v := str(row, "name"), str(row, "latest")
		if old, ok := latest[name]; ok && old != v {
			return fmt.Errorf("conflicting %s releases in %s", name, file)
		}
		latest[name] = v
	}
	lock, changed := "", text
	switch path.Base(file) {
	case "Cargo.toml":
		changed, err = refreshCargoDeclarations(file, text, latest)
		lock = "Cargo.lock"
	case "package.json", "pnpm-workspace.yaml":
		changed, err = refreshNPMDeclarations(file, text, latest)
		lock = "pnpm-lock.yaml"
	case "Cargo.lock", "pnpm-lock.yaml":
		u.locks[file] = true
	case "go.mod", ".gate.toml":
		changed, err = refreshGoDeclarations(file, text, latest)
		if path.Base(file) == "go.mod" {
			u.locks[file] = true
		}
	case "Package.swift", "project.yml", "project.yaml", "project.pbxproj":
		changed, err = refreshSwiftDeclarations(file, text, latest)
	case "Package.resolved":
		changed, err = refreshSwiftLock(text, u.rows[file])
	default:
		return fmt.Errorf("%s has no supported update path", file)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if changed != text {
		u.after[file] = changed
	}
	if lock != "" {
		for dir := path.Dir(file); ; dir = path.Dir(dir) {
			if f := path.Join(dir, lock); u.files[f] {
				u.locks[f] = true
				break
			}
			if dir == "." {
				return fmt.Errorf("%s has no %s to refresh", file, lock)
			}
		}
	}
	return nil
}

func normalLF(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// Recheck changed files before replacement. On failure roll back only bytes
// this transaction wrote. A concurrent editor's work is never a rollback target.
func (u *pinPlan) apply(a *parsed) (next *stageRun, err error) {
	r := u.run
	changed := slices.Sorted(maps.Keys(u.after))
	if len(changed) == 0 {
		return nil, fmt.Errorf("no safe edit resolves these pins")
	}
	if why := folderProblem(r.repo, r.sha); why != "" {
		return nil, fmt.Errorf("%s", why)
	}
	if runs, _ := runsIn(r.repo); len(runs) != 0 {
		return nil, fmt.Errorf("a build started while dependencies were resolving")
	}
	var applied []string
	defer func() {
		if err == nil {
			return
		}
		for i := len(applied) - 1; i >= 0; i-- {
			file := applied[i]
			loc := filepath.Join(r.repo, filepath.FromSlash(file))
			current := fileDigest(loc)
			if u.files[file] && current == sha256Hex([]byte(u.before[file])) || !u.files[file] && !exists(loc) {
				continue
			}
			if current != sha256Hex([]byte(u.after[file])) {
				err = fmt.Errorf("%w; %s changed during rollback, left untouched", err, file)
				continue
			}
			var e error
			if u.files[file] {
				e = writeBytes(loc, []byte(u.before[file]), fileDigest)
			} else {
				e = os.Remove(loc)
			}
			if e != nil {
				err = fmt.Errorf("%w; rollback failed for %s: %v", err, file, e)
			}
		}
	}()
	for _, file := range changed {
		if now() >= u.deadline || stopping.Load() {
			return nil, fmt.Errorf("refresh interrupted")
		}
		loc := filepath.Join(r.repo, filepath.FromSlash(file))
		if u.files[file] {
			if fileDigest(loc) != sha256Hex([]byte(u.before[file])) {
				return nil, fmt.Errorf("%s changed during refresh", file)
			}
		} else if _, e := os.Lstat(loc); !os.IsNotExist(e) {
			return nil, fmt.Errorf("%s already exists", file)
		}
		applied = append(applied, file) // replacement can succeed before readback fails
		if e := writeBytes(loc, []byte(u.after[file]), fileDigest); e != nil {
			return nil, e
		}
	}
	args := *a
	args.val = maps.Clone(a.val)
	delete(args.val, "commit") // only Gate's implicit detached snapshot can reach here
	next, err = openRun(&args)
	if err != nil {
		return nil, err
	}
	next.pins = observePins(next.repo, next.sha)
	if next.pins["status"] != "current" {
		return nil, fmt.Errorf("could not confirm current pins in the updated tree: %s", strings.Join(pinLines(next.pins), "\n"))
	}
	next.updated = changed
	u.recordRefresh(changed)
	return next, nil
}
