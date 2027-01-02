package main

import (
	"fmt"
	"path"
	"regexp"
	"runtime"
	"slices"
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

var (
	rustTestCmd      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:cargo(?:\.exe)?(?:\s+[^\s;&|]+)*?\s+(?:test|t|nextest|tarpaulin)\b|cargo-nextest\b|(?:rustc|rustdoc)(?:\.exe)?\s+[^;&|]*--test\b|rustup\s+run\s+\S+\s+cargo\s+test\b)`)
	rustTestAttr     = regexp.MustCompile(`(?s)#\s*!?\s*\[\s*(?:(?:[\w]+\s*::\s*)*(?:test|rstest|test_case|test_matrix|quickcheck|wasm_bindgen_test|test_suite|test_group|parameterized|test_runner|reexport_test_harness_main)\b|cfg_attr\s*\([^\]]*,\s*(?:\w+\s*::\s*)*(?:test|rstest|test_case|quickcheck)\b)|\b(?:proptest|quickcheck|test_case|test_suite|test_cases)\s*!`)
	rustManifestTest = regexp.MustCompile(`(?m)^\s*\[\[\s*["']?test["']?\s*\]\]|^\s*(?:doctest|test)\s*=\s*true\b`)
	rustFence        = regexp.MustCompile("^(?:///|//!|/\\*\\*|/\\*!|\\*)\\s*(```|~~~)(.*)$")
)

func hasRustDocTest(src string) bool {
	fence := ""
	for line := range strings.SplitSeq(src, "\n") {
		m := rustFence.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		if fence != "" {
			if m[1] == fence {
				fence = ""
			}
			continue
		}
		fence = m[1]
		info := strings.TrimSpace(m[2])
		if info == "" {
			return true
		}
		for _, field := range strings.FieldsFunc(info, func(c rune) bool { return c == ',' || c == ' ' || c == '\t' }) {
			switch field {
			case "rust", "no_run", "compile_fail", "should_panic", "edition2015", "edition2018", "edition2021", "edition2024", "ignore":
				return true
			}
		}
	}
	return false
}

// Blank comments and string literals without changing byte offsets. Preserve
// apostrophes on Rust lifetimes. Handle nested block comments & raw strings.
func rustPolicyCode(src string) string {
	b := []byte(src)
	for i := 0; i < len(src); {
		start := i
		switch {
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.HasPrefix(src[i:], "/*"):
			i += 2
			for depth := 1; i < len(src) && depth > 0; {
				switch {
				case strings.HasPrefix(src[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(src[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
		case src[i] == 'r' && i+1 < len(src) && (src[i+1] == '#' || src[i+1] == '"'):
			j := i + 1
			for j < len(src) && src[j] == '#' {
				j++
			}
			if j == len(src) || src[j] != '"' {
				i++
				continue
			}
			end := "\"" + src[i+1:j]
			at := strings.Index(src[j+1:], end)
			if at < 0 {
				i++
				continue
			}
			i = j + 1 + at + len(end)
		case src[i] == '"':
			i++
			for i < len(src) {
				c := src[i]
				i++
				if c == '\\' && i < len(src) {
					i++
				} else if c == '"' {
					break
				}
			}
		case src[i] == '\'' && i+2 < len(src) && src[i+2] == '\'':
			i += 3
		default:
			i++
			continue
		}
		for k := start; k < i; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
	}
	return string(b)
}

func (cfg *Config) rustTestPolicy() error {
	origin := ""
	if len(rustTestDecisions) > 0 {
		origin, _ = gitLine(cfg.repo, "remote", "get-url", "origin")
	}
	now := time.Now()
	var issues []string
	add := func(where, kind string) {
		finding := kind + " " + where
		if !rustTestAllowed(origin, cfg.sha, finding, now) {
			issues = append(issues, finding)
		}
	}
	normalize := strings.NewReplacer("\"", "", "'", "", "\t", " ", "\\\n", " ")
	cmds := func(where, cmd string) {
		clean := normalize.Replace(cmd)
		if rustTestCmd.MatchString(clean) {
			add(where, "Rust test command")
		}
	}
	for _, c := range cfg.Checks {
		cmds("check/"+c.ID, c.Cmd)
	}
	steps := func(where string, list []Step) {
		for i, s := range list {
			cmds(fmt.Sprintf("%s/%d", where, i+1), s.Cmd)
		}
	}
	steps("setup", cfg.Setup)
	steps("lint_setup", cfg.LintSetup)
	for i := range cfg.Workspaces {
		w := &cfg.Workspaces[i]
		for _, k := range []string{"setup", "b", "build", "package", "test"} {
			steps(w.ID+"/"+k, w.steps(k))
		}
	}
	reader := &blobReader{repo: cfg.repo, blobs: cfg.policyBlobs}
	for file := range cfg.committed {
		switch {
		case strings.HasSuffix(file, ".rs"):
			if reader.blobs[file] == "" {
				return refusal{"Rust test policy cannot read " + file}
			}
			if strings.Contains("/"+file, "/tests/") {
				add(file, "Rust integration source")
			}
			src := reader.read(file)
			for _, m := range rustTestAttr.FindAllStringIndex(rustPolicyCode(src), -1) {
				add(fmt.Sprintf("%s@%d", file, m[0]), "Rust test definition")
			}
			if hasRustDocTest(src) {
				add(file, "Rust documentation test")
			}
		case path.Base(file) == "Cargo.toml":
			if rustManifestTest.MatchString(reader.read(file)) {
				add(file, "Rust test target")
			}
		case strings.HasSuffix("/"+file, "/.cargo/config") || strings.HasSuffix("/"+file, "/.cargo/config.toml") || path.Base(file) == ".gate.toml" || path.Base(file) == "Makefile" || path.Base(file) == "justfile" || path.Base(file) == "package.json" || strings.HasPrefix(file, ".github/workflows/") || strings.HasSuffix(file, ".sh") || strings.HasSuffix(file, ".ps1") || strings.HasSuffix(file, ".cmd") || strings.HasSuffix(file, ".bat"):
			for n, line := range strings.Split(reader.read(file), "\n") {
				if !strings.HasPrefix(strings.TrimSpace(line), "#") {
					cmds(fmt.Sprintf("%s:%d", file, n+1), line)
				}
			}
		}
		if reader.err != nil {
			break
		}
	}
	reader.close()
	if reader.err != nil {
		return refusal{"Rust test policy cannot inspect source: " + reader.err.Error()}
	}
	if len(issues) == 0 {
		return nil
	}
	slices.Sort(issues)
	return refusal{fmt.Sprintf("Rust tests require Adrian's recorded approval (including existing tests). %d unapproved findings at %s. Use Go against the real product. Do not skip or delete coverage. See docs/rust-test-policy.md. First %d:\n  %s", len(issues), cfg.sha, min(8, len(issues)), strings.Join(issues[:min(8, len(issues))], "\n  "))}
}
