package main

import (
	"fmt"
	"path"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Only a reviewed Gate revision can add a decision. No consumer configuration,
// command-line switches, local approval files or inherited baselines.
type rustTestDecision struct {
	Origin, Commit, Host, Finding, Decision, Test, Reason, Expires string
}

var rustTestDecisions = []rustTestDecision{}

func rustTestAllowed(origin, sha, finding string, now time.Time) bool {
	if origin == "" || sha == "" {
		return false
	}
	for _, d := range rustTestDecisions {
		until, err := time.Parse(time.RFC3339, d.Expires)
		if err == nil && now.Before(until) && d.Origin == origin && d.Commit == sha &&
			d.Host == runtime.GOOS+"/"+runtime.GOARCH && d.Finding == finding &&
			strings.TrimSpace(d.Decision) != "" && strings.TrimSpace(d.Test) != "" && strings.TrimSpace(d.Reason) != "" {
			return true
		}
	}
	return false
}

// Match invocations, never Rust source text or an unrelated workspace.
var rustTestCmd = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:cargo(?:\.exe)?\s+(?:(?:\+\S+|--\S+|-v+|-q)\s+)*(?:test|t|nextest|tarpaulin|bench)(?:\s|$|[;&|])|cargo-nextest\b|(?:rustc|rustdoc|cargo)(?:\.exe)?\s+[^;&|\n]*?--(?:tests?|all-targets|benches?)(?:[=\s;&|]|$))`)
var cleanRustCmd = strings.NewReplacer("\"", "", "'", "", "\\\n", " ", "\\", "/")

func (cfg *Config) admitCommand(where, dir, cmd string) error {
	clean := cleanRustCmd.Replace(cmd)
	_, cargoTest := parseCargoTest(cmd)
	if !cargoTest && !rustTestCmd.MatchString(clean) {
		// Inspect only scripts invoked by this step, from the same immutable commit.
		for _, word := range strings.Fields(clean) {
			file := path.Join(dir, strings.Trim(word, ";&|"))
			switch path.Ext(file) {
			case ".sh", ".ps1", ".cmd", ".bat", ".bash":
				if cfg.policyBlobs[file] == "" {
					continue
				}
				reader := &blobReader{repo: cfg.repo, blobs: cfg.policyBlobs}
				src := reader.read(file)
				reader.close()
				if reader.err != nil {
					return refusal{"cannot inspect selected script " + file}
				}
				for _, line := range strings.Split(cleanRustCmd.Replace(src), "\n") {
					if !strings.HasPrefix(strings.TrimSpace(line), "#") && rustTestCmd.MatchString(line) {
						return cfg.admitCommand(where+"/"+file, dir, line)
					}
				}
			}
		}
		return nil
	}
	finding := "Rust test command " + where + " " + digestOf(cmd)
	origin := ""
	if len(rustTestDecisions) > 0 {
		origin, _ = gitLine(cfg.repo, "remote", "get-url", "origin")
	}
	if rustTestAllowed(origin, cfg.sha, finding, time.Now()) {
		return nil
	}
	return refusal{finding + " requires exact owner approval. Use Go for tests. Rust coverage remains open."}
}

func (cfg *Config) admitWorkspaceTests(w *Workspace, to string, lintOnly bool) error {
	if w == nil {
		return refusal{"unknown workload"}
	}
	for _, class := range []string{"setup", "b", "build", "test", "package"} {
		if class != "setup" && class != "test" && stageIndex(class) > stageIndex(to) {
			continue
		}
		for i, step := range w.steps(class) {
			if lintOnly && class != "setup" && !isLint.MatchString(step.Cmd) {
				continue
			}
			if err := cfg.admitCommand(fmt.Sprintf("%s/%s/%d", w.ID, class, i+1), w.Dir, step.Cmd); err != nil {
				return err
			}
		}
	}
	return nil
}
