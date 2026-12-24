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
// crate that is clean: one with an error is judged by its own command, so what another crate's features do to it is never its error. Each
// crate is still compiled by itself in the step after. A lint that fails only without a feature another crate of the build turns on is missed.
type jointLint struct {
	names    []string
	features map[string]string // of a crate, as its own command names them
	reads    map[string][]string
	flags    string // after the crates and their features
	ran      bool
	clean    map[string]bool
}

// A feature of a dependency ("db/cipher") would be taken for one of the crates named, so a crate that has one is linted alone.
var crateLint = regexp.MustCompile(`^cargo clippy -p ([\w-]+)(?: --features ([\w,-]+))?( --all-targets --no-deps --locked --release -- -D warnings)$`)

// lintTogether gives the jobs whose crates one command can lint that command to share: of one folder, with the same setup and toolchain.
func (r *stageRun) lintTogether(to string, selected []*Workspace, jobs []M) {
	alike := map[string]*jointLint{}
	for i, ws := range selected {
		if len(ws.B) == 0 || len(ws.Inputs) > 0 {
			continue
		}
		m := crateLint.FindStringSubmatch(ws.B[0].Cmd)
		if m == nil {
			continue
		}
		if plan, err := workspacePlan(r.repo, r.sha, r.cfg, ws, to, true); err != nil || !plan[0].Run {
			continue
		}
		key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[3]})
		if alike[key] == nil {
			alike[key] = &jointLint{flags: m[3], features: map[string]string{}, reads: map[string][]string{}, clean: map[string]bool{}}
		}
		l := alike[key]
		l.names, l.features[m[1]], l.reads[m[1]], jobs[i]["lint_with"] = append(l.names, m[1]), m[2], ws.Reads, l
	}
}

// command lints these crates, each with the features its own command names.
func (l *jointLint) command(names []string) string {
	var features []string
	for _, name := range names {
		for _, feature := range strings.FieldsFunc(l.features[name], func(r rune) bool { return r == ',' }) {
			features = append(features, name+"/"+feature)
		}
	}
	return "cargo clippy -p " + strings.Join(names, " -p ") + either(len(features) > 0, " --features "+strings.Join(features, ","), "") +
		strings.Replace(l.flags, " -- ", " --keep-going --message-format=json -- ", 1)
}

// run lints them all for the first crate that asks, and answers for each that is clean. While some have errors it asks again for the others,
// for Clippy may not have reached them: first without the crates that have one, then, where one does not compile at all, without what reads it.
func (l *jointLint) run(cmd, cwd string, env Env, logPath string, limit float64) (code int, seconds float64, timedOut, handled bool) {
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
