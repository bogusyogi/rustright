package main

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bogusyogi/rightkit/rundb"
)

var (
	colour     = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
	unitLine   = regexp.MustCompile(`^\s+(Compiling|Checking|Fresh|Dirty) ([\w-]+) v([^\s:]+)(?: \(([^)]*)\))?(?:: (.*))?$`)
	rustcLine  = regexp.MustCompile("^\\s+Running `(.*)`$")
	docTool    = regexp.MustCompile(`^\S*rustdoc(?:\.exe)? `)
	crateName  = regexp.MustCompile(`--crate-name (\w+)`)
	crateType  = regexp.MustCompile(`--crate-type ([\w-]+)`)
	feature    = regexp.MustCompile(`feature=\\?"([\w.+/:-]+)\\?"`)
	optLevel   = regexp.MustCompile(`-C opt-level=(\w+)`)
	packages   = regexp.MustCompile(` (?:-p|--package)[ =]([\w@.-]+)`)
	asksFor    = regexp.MustCompile(` (?:-F|--features)[ =]"?([\w,/.-]+)`)
	failedTest = regexp.MustCompile(`^test (\S+) \.\.\. FAILED$|^--- FAIL: (\S+)`)
	errorLine  = regexp.MustCompile(`^(?:error(?:\[E\d+\])?: |\s*FAIL\b|panic: |fatal: |vet: |[\w./\\-]+\.go:\d+:\d+: |The following build commands failed|thread '.*' .*panicked at |# .+ failed|.*: error TS\d+: )`)
	toolchain  = regexp.MustCompile(`[/\\\\]toolchains[/\\\\]([\w.-]+)[/\\\\]bin[/\\\\]`)
	exitCode   = regexp.MustCompile(`(?:exit (?:code|status)[: ]+|\(exit )(\d+)`)
)

type unit struct{ pkg, version, source, role, features, profile, state, reason string }

// step is what a step's log proves about it.
type step struct {
	tool, crate, features, profile string
	toolchain                      string
	compiled, dirty                []unit
	fresh                          []string
	signature, says, excerpt       string
	exit                           int
	joint                          bool
}

// parseStep reads a step's log. The log's first line is its command: of that only the tool, the crates, the features and the profile are kept.
func parseStep(raw []byte) step {
	s := step{exit: -1}
	var pending []unit // crates Cargo said it compiles, until the rustc line that does tells more
	var bad []string
	reasons := map[string]string{}
	for n, line := range strings.Split(colour.ReplaceAllString(string(bytes.ToValidUTF8(raw, []byte("?"))), ""), "\n") {
		line = strings.TrimRight(line, "\r")
		if n == 0 && strings.HasPrefix(line, "$ ") {
			s.command(line[2:])
			continue
		}
		if m := unitLine.FindStringSubmatch(line); m != nil {
			u := unit{pkg: m[2], version: m[3], source: sourceKind(m[4]), state: strings.ToLower(m[1]), reason: rundb.Redact(m[5])}
			switch m[1] {
			case "Fresh":
				s.fresh = append(s.fresh, u.pkg+" "+u.version)
			case "Dirty":
				reasons[u.pkg+" "+u.version] = u.reason
				s.dirty = append(s.dirty, u)
			default:
				pending = append(pending, u)
			}
			continue
		}
		if m := rustcLine.FindStringSubmatch(line); m != nil {
			s.rustc(m[1], pending, reasons)
			continue
		}
		if strings.HasPrefix(line, "linted with ") {
			s.joint = true
		}
		if m := failedTest.FindStringSubmatch(line); m != nil {
			bad = append(bad, "test "+m[1]+m[2]+" failed")
		} else if errorLine.MatchString(line) {
			bad = append(bad, line)
			if m := exitCode.FindStringSubmatch(line); m != nil {
				s.exit, _ = strconv.Atoi(m[1])
			}
		}
	}
	for _, u := range pending { // Cargo named it, and no rustc line of it is there
		if !slices.ContainsFunc(s.compiled, func(c unit) bool { return c.pkg == u.pkg && c.version == u.version }) {
			u.state, u.reason = "compiled", reasons[u.pkg+" "+u.version]
			s.compiled = append(s.compiled, u)
		}
	}
	if len(bad) > 0 {
		s.says = rundb.SignatureOf(bad[0])
		s.signature = rundb.Digest(s.says)[:12]
		s.excerpt = rundb.Excerpt(strings.Join(bad, "\n"))
	}
	slices.Sort(s.fresh)
	return s
}

func (s *step) command(cmd string) {
	s.tool = rundb.CommandName(strings.Fields(cmd))
	named := packages.FindAllStringSubmatch(cmd, -1)
	if len(named) == 1 {
		s.crate = named[0][1]
	}
	s.joint = len(named) > 1
	if m := asksFor.FindStringSubmatch(cmd); m != nil {
		s.features = m[1]
	}
	if strings.HasPrefix(s.tool, "cargo ") {
		s.profile = map[bool]string{true: "release", false: "dev"}[strings.Contains(cmd+" ", " --release ")]
	}
}

func (s *step) rustc(cmd string, pending []unit, reasons map[string]string) {
	name := crateName.FindStringSubmatch(cmd)
	if name == nil || docTool.MatchString(cmd) {
		return // a build script or a test that runs; rustdoc runs the tests in the documentation and makes no unit
	}
	if m := toolchain.FindStringSubmatch(cmd); m != nil {
		s.toolchain = m[1]
	}
	u := unit{pkg: name[1], state: "compiled", role: "lib"}
	for i := len(pending) - 1; i >= 0; i-- {
		if strings.ReplaceAll(pending[i].pkg, "-", "_") == name[1] {
			u.pkg, u.version, u.source = pending[i].pkg, pending[i].version, pending[i].source
			break
		}
	}
	switch kind := crateType.FindStringSubmatch(cmd); {
	case name[1] == "build_script_build":
		u.role = "build script"
	case strings.Contains(cmd+" ", " --test "):
		u.role = "test"
	case kind != nil:
		u.role = kind[1]
	}
	if strings.Contains(cmd, "clippy-driver") || strings.Contains(cmd, "--emit=dep-info,metadata ") {
		u.role += " (lint)"
	}
	var all []string
	for _, m := range feature.FindAllStringSubmatch(cmd, -1) {
		all = append(all, m[1])
	}
	slices.Sort(all)
	u.features = strings.Join(slices.Compact(all), ",")
	if m := optLevel.FindStringSubmatch(cmd); m != nil {
		u.profile = "opt-level=" + m[1]
	}
	u.reason = reasons[u.pkg+" "+u.version]
	s.compiled = append(s.compiled, u)
}

func sourceKind(at string) string {
	switch {
	case at == "":
		return "registry"
	case strings.Contains(at, "://"):
		return "git"
	case at == "proc-macro":
		return at
	}
	return "path"
}

// phaseOf names a step's phase from its log's name and its tool. Linking is part of a compile: Gate's logs do not tell it apart.
func phaseOf(file string, raw []byte) string {
	first, _, _ := bytes.Cut(raw, []byte("\n"))
	switch {
	case strings.HasPrefix(file, "setup"):
		return "setup"
	case strings.HasPrefix(file, "lints") || bytes.Contains(first, []byte("cargo clippy")):
		return "lint"
	case bytes.Contains(first, []byte("cargo test")) && bytes.Contains(first, []byte("--doc")):
		return "doctest"
	case bytes.Contains(first, []byte("cargo test")) && bytes.Contains(first, []byte("--no-run")):
		return "test compile"
	case strings.Contains(file, "-build-"):
		return "app build"
	case strings.Contains(file, "-package-"):
		return "package"
	case strings.Contains(file, "-test-"):
		return "test run"
	}
	return "other"
}
