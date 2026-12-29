package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// jointLint is one Clippy command for the crates of a build that are linted alike. Linted one by one, each crate chose the features of
// its libraries alone, and Cargo made 177 libraries 451 times in one build (23 December 2026). It answers for lints alone, and only for a
// crate that is clean: one with an error is judged by its own command, so what another crate's features do to it is never its error. Resolver 3
// batches share a qualified lint per cohort, and unbatched feature-free crates whose own features stay unchanged still share one clean lint pass.
type jointLint struct {
	features cargoFeatures
	names    []string
	reads    map[string][]string
	flags    string // after the crates
	ran      bool
	clean    map[string]bool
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
		if plan, err := workspacePlan(r.repo, r.sha, r.cfg, ws, to, true); err != nil || !plan[0].Run {
			continue
		}
		key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[2], jobs[i]["lint_scope"]})
		if alike[key] == nil {
			alike[key] = &jointLint{features: features, flags: m[2], reads: map[string][]string{}, clean: map[string]bool{}}
		}
		l := alike[key]
		l.names, l.reads[m[1]], jobs[i]["lint_with"] = append(l.names, m[1]), ws.Reads, l
	}
}

// command lints these crates.
func (l *jointLint) command(names []string) string {
	return "cargo clippy" + l.features.selection(names) + strings.Replace(l.flags, " -- ", " --keep-going --message-format=json -- ", 1)
}

// run lints them all for the first crate that asks, and answers for each that is clean. While some have errors it asks again for the others,
// for Clippy may not have reached them: first without the crates that have one, then, where one does not compile at all, without what reads it.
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
	if l == nil || m == nil {
		return 0, 0, false, false
	}
	first := !l.ran
	l.ran = true // also when it runs out of time: the crates after this one then run their own commands
	for names, round := l.names, 1; first && len(names) > 1; round++ {
		log := filepath.Join(filepath.Dir(logPath), fmt.Sprintf("lints-%d.log", round))
		code, took, late := runLogged(l.command(names), false, cwd, env, log, limit-seconds)
		if seconds += took; late {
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
		for _, line := range splitLines(readText(log)) {
			var said cargoMessage
			if json.Unmarshal([]byte(line), &said) == nil && strings.HasPrefix(said.Message.Level, "error") {
				name, _ := packageOf(said.PackageID, said.ManifestPath)
				broken[name] = true
				if dir, err := filepath.Rel(cwd, filepath.Dir(said.ManifestPath)); err == nil {
					folders = append(folders, filepath.ToSlash(dir))
				}
			}
		}
		rest := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return broken[name] })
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
	if !l.clean[m[1]] {
		return 0, seconds, false, false
	}
	_ = os.WriteFile(logPath, []byte("$ "+cmd+"\nlinted with "+strings.Join(l.names, ", ")+"\n"), 0o644)
	return 0, seconds, false, true
}
