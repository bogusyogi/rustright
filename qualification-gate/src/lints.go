package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// jointLint is one Clippy command for the crates of a build that are linted alike. Linted one by one, each crate chose the features of
// its libraries alone, and Cargo made 177 libraries 451 times in one build (23 December 2026). It answers for lints alone: each crate
// is still compiled by itself in the step after.
type jointLint struct {
	names  []string
	cmd    [2]string // before and after the crates it names
	code   int       // of the one run
	ran    bool
	errors map[string]string // what Clippy said of each crate that has an error
}

var crateLint = regexp.MustCompile(`^(cargo clippy) -p ([\w-]+)( --all-targets --no-deps --locked --release -- -D warnings)$`)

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
		key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[1], m[3]})
		if alike[key] == nil {
			alike[key] = &jointLint{cmd: [2]string{m[1], m[3]}}
		}
		alike[key].names, jobs[i]["lint_with"] = append(alike[key].names, m[2]), alike[key]
	}
}

// run lints them all for the first crate that asks, and answers each from that one run. It does not answer for a crate Clippy may not have
// reached, as when one it depends on has an error: that crate's own command does.
func (l *jointLint) run(cmd, cwd string, env Env, logPath string, limit float64) (code int, seconds float64, timedOut, handled bool) {
	m := crateLint.FindStringSubmatch(cmd)
	if l == nil || len(l.names) < 2 || m == nil {
		return 0, 0, false, false
	}
	if !l.ran {
		l.ran, l.errors = true, map[string]string{}
		log := filepath.Join(filepath.Dir(logPath), "lints.log")
		args := strings.Replace(l.cmd[1], " -- ", " --keep-going --message-format=json -- ", 1)
		if l.code, seconds, timedOut = runLogged(l.cmd[0]+" -p "+strings.Join(l.names, " -p ")+args, false, cwd, env, log, limit); timedOut {
			_ = os.Rename(log, logPath)
			return l.code, seconds, true, true
		}
		raw, _ := os.ReadFile(log)
		for _, line := range splitLines(string(raw)) {
			var said cargoMessage
			if json.Unmarshal([]byte(line), &said) == nil && strings.HasPrefix(said.Message.Level, "error") {
				name, _ := packageOf(said.PackageID, said.ManifestPath)
				l.errors[name] += said.Message.Rendered
			}
		}
	}
	text := l.errors[m[2]]
	if l.code != 0 && text == "" {
		return 0, seconds, false, false
	}
	_ = os.WriteFile(logPath, []byte("$ "+cmd+"\nlinted with "+strings.Join(l.names, ", ")+"\n"+text), 0o644)
	return either(text != "", l.code, 0), seconds, false, true
}
