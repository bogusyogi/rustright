package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// jointLint shares one Clippy command. A resolved GC-A18 group records diagnostics
// for the package Cargo named and blocks members whose outcome was never established.
// Legacy lints without a planned feature group retain their independent checks.
type jointLint struct {
	features cargoFeatures
	names    []string
	reads    map[string][]string
	flags    string // after the crates
	ran      bool
	expired  bool
	clean    map[string]bool
	exact    map[string]bool   // resolved beside the others as alone, so its error here is its own
	errors   map[string]string // of those
}

// A crate whose command names features is linted alone, for beside the others its features would be theirs.
var crateLint = regexp.MustCompile(`^cargo clippy -p ([\w-]+)( --all-targets --no-deps --locked --release -- -D warnings)$`)

// lintTogether gives the jobs whose crates one command can lint that command to share: of one folder, with the same setup and toolchain.
func (r *stageRun) lintTogether(to string, selected []*Workspace, jobs []M) {
	alike := map[string]*jointLint{}
	for i, ws := range selected {
		if len(ws.B) == 0 || len(ws.Inputs) > 0 {
			continue
		}
		features, _ := jobs[i]["cargo_features"].(cargoFeatures)
		m := crateLint.FindStringSubmatch(strings.Replace(ws.B[0].Cmd, " -p "+ws.ID+features[ws.ID]+" ", " -p "+ws.ID+" ", 1))
		if m == nil {
			continue
		}
		if plan, err := workspacePlan(r.repo, r.sha, r.cfg, ws, to, true); err != nil || (!plan[0].Run && jobs[i]["no_cache"] != true) {
			continue
		}
		key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[2], jobs[i]["lint_scope"]})
		if alike[key] == nil {
			alike[key] = &jointLint{features: features, flags: m[2], reads: map[string][]string{}, clean: map[string]bool{}, exact: map[string]bool{}, errors: map[string]string{}}
		}
		l := alike[key]
		l.names, l.reads[m[1]], jobs[i]["lint_with"] = append(l.names, m[1]), ws.Reads, l
		l.exact[m[1]] = jobs[i]["exact"] == true
	}
}

// command lints these crates.
func (l *jointLint) command(names []string) string {
	return "cargo clippy" + l.features.selection(names) + strings.Replace(l.flags, " -- ", " --keep-going --message-format=json -- ", 1)
}

// One caller runs the group. The rest consume its individual results.
func (l *jointLint) run(cmd, cwd string, env Env, logPath string, limit float64) (code int, seconds float64, timedOut, handled bool) {
	if l == nil {
		return
	}
	for _, name := range l.names {
		if feat := l.features[name]; feat != "" {
			cmd = strings.Replace(cmd, " -p "+name+feat+" ", " -p "+name+" ", 1)
		}
	}
	m := crateLint.FindStringSubmatch(cmd)
	if m == nil {
		return 0, 0, false, false
	}
	first := !l.ran
	l.ran = true
	for names, round := l.names, 1; first && len(names) > 1; round++ {
		log := filepath.Join(filepath.Dir(logPath), fmt.Sprintf("lints-%d.log", round))
		code, took, late := runLogged(l.command(names), false, cwd, env, log, limit-seconds)
		if seconds += took; late {
			l.expired = l.features != nil
			_ = os.Rename(log, logPath)
			return code, seconds, true, true
		}
		if code == 0 {
			for _, name := range names {
				l.clean[name] = true
			}
			break
		}
		broken, folders := map[string]bool{}, []string{}
		made, _ := cargoMade(readText(log), cwd, false)
		for _, line := range splitLines(readText(log)) {
			var said cargoMessage
			if json.Unmarshal([]byte(line), &said) == nil && strings.HasPrefix(said.Message.Level, "error") {
				name, _ := packageOf(said.PackageID, said.ManifestPath)
				broken[name] = true
				if l.features != nil || l.exact[name] {
					l.errors[name] += cmp.Or(said.Message.Rendered, "compiler error in "+name) + "\n"
				}
				if dir, err := filepath.Rel(cwd, filepath.Dir(said.ManifestPath)); err == nil {
					folders = append(folders, filepath.ToSlash(dir))
				}
			}
		}
		// What Cargo made without an error is clean: asking again for it would only cost the time.
		rest := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
			l.clean[name] = l.clean[name] || len(broken) > 0 && made[name] && !broken[name] && l.exact[name]
			return broken[name] || l.clean[name]
		})
		if l.features != nil {
			// No retry or bisection. A dependency error can leave a member
			// unreached even under --keep-going. Lack of a diagnostic is no pass.
			cause := strings.Join(slices.Sorted(maps.Keys(broken)), ", ")
			for _, name := range names {
				if !l.clean[name] && l.errors[name] == "" {
					l.errors[name] = "blocked: no verified Clippy result for " + name + " after errors in " + cmp.Or(cause, "joint command") + " (" + log + ")" + "\n"
				}
			}
			break
		}
		if len(rest) == len(names) {
			rest = slices.DeleteFunc(rest, func(name string) bool {
				return slices.ContainsFunc(l.reads[name], func(read string) bool {
					return read == "." || slices.ContainsFunc(folders, func(dir string) bool { return read == dir || strings.HasPrefix(read, dir+"/") })
				})
			})
		}
		if len(rest) == len(names) {
			break
		}
		names = rest
	}
	if l.expired {
		return 1, seconds, true, true
	}
	if said := l.errors[m[1]]; said != "" {
		_ = os.WriteFile(logPath, []byte("$ "+cmd+"\nlinted with "+strings.Join(l.names, ", ")+"\n"+said), 0o644)
		return 101, seconds, false, true
	}
	if !l.clean[m[1]] {
		return 0, seconds, false, false
	}
	_ = os.WriteFile(logPath, []byte("$ "+cmd+"\nlinted with "+strings.Join(l.names, ", ")+"\n"), 0o644)
	return 0, seconds, false, true
}
