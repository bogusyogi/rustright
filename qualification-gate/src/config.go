// G10. Repositories own their .gate.toml, and no owner file overrides it. Report all step-list problems together.
package main

import (
	"gate/internal/command"

	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	retiredConfig  = "gate.json"
	retiredMessage = "gate.json is retired; move overrides to .gate.toml"
	checkTimeoutS  = 600
	stepTimeoutS   = 60 * 60 // G16: no step runs longer than 60 minutes; a list that asks for more is refused
)

var (
	stages  = []string{"check", "b", "build", "package"}
	classes = []string{"b", "build", "test", "package"} // nothing is packed before the tests have passed
)

var words = command.Words

func stageIndex(name string) int { return slices.Index(stages, name) }

// Step is one command of a step list: a string, or {"cmd", "outputs", "reads", "systems"}.
type Step struct {
	Cmd     string   `json:"cmd"`
	Outputs []string `json:"outputs"`
	Reads   []string `json:"reads,omitempty"`
	Systems []string `json:"-"` // read, then used to leave the steps of other systems out
	Signs   any      `json:"-"` // a pin the gate no longer honours; its presence is refused
}

func (s *Step) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &s.Cmd); err == nil { // a plain string is a command
		return nil
	}
	var in struct {
		Cmd     string   `json:"cmd"`
		Outputs []string `json:"outputs"`
		Reads   []string `json:"reads"`
		Systems []string `json:"systems"`
		Signs   any      `json:"signs"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	*s = Step{in.Cmd, in.Outputs, in.Reads, in.Systems, in.Signs}
	return nil
}

// WorkspaceInput is one stored output of another workspace: its id, and the output as that workspace declares it.
type WorkspaceInput struct {
	Workspace string `json:"workspace"`
	Output    string `json:"output"`
}

func (w *WorkspaceInput) UnmarshalJSON(raw []byte) error {
	type plain WorkspaceInput
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(w))
}

type Check struct {
	ReadsCommit bool `json:"reads_commit,omitempty"`
	// Named: a check of the whole repository that is told which workspaces were asked for (GATE_WORKSPACES, ids by spaces, empty for all)
	// and checks only what they need. Adrian, 22 December 2026 (OD-31): "on the pre-flight also has to be named". Its pass holds for those names.
	Named     bool     `json:"named,omitempty"`
	ID        string   `json:"id"`
	Workspace string   `json:"workspace,omitempty"` // the workspace it is about, "" for the whole repository
	Cmd       string   `json:"cmd"`
	Dir       string   `json:"dir"`
	Kind      string   `json:"kind,omitempty"`
	Reads     []string `json:"reads"`
	Skips     []string `json:"skips,omitempty"` // "!path" of reads: files and folders inside what it reads that it does not
	TimeoutS  int      `json:"timeout_s"`
	Lint      bool     `json:"lint,omitempty"` // Class B: a build runs it before it joins the line, and preflight never does
	// The standard check: the gate's own rules (standard.go), run in-process over the commit.
	Standard bool     `json:"standard,omitempty"`
	Systems  []string `json:"systems,omitempty"` // read, then used to leave out the checks of other systems
	Files    []string `json:"files,omitempty"`   // per-file checks are gone: a list that asks for one is refused
}

type Workspace struct {
	ID       string   `json:"id"`
	Dir      string   `json:"dir"`
	Reads    []string `json:"reads"`
	TimeoutS int      `json:"timeout_s"`
	OnePass  bool     `json:"one_pass"` // lint while compiling: Cargo's workspace wrapper is clippy's own compiler
	// HostTarget: right-release builds apps and sidecars for the machine's triple (--target), so the gate's own Cargo steps do too. Without it
	// Cargo kept two layouts in the build folder: 956 of 957 crates were compiled for both (the Mac, 23 December 2026).
	HostTarget bool `json:"host_target,omitempty"`
	// Kind "node" grants no Rust or native compilation and inherits no Rust toolchain or Cargo identity. An omitted kind or "cargo" remains compile-capable, including
	// scripts that invoke Cargo indirectly. Go uses a pinned offline module, optional executable build and direct QA.
	Kind      string `json:"kind,omitempty"`
	Toolchain string `json:"toolchain,omitempty"`
	// Staged, verified host products consumed by Go QA.
	Inputs  []WorkspaceInput `json:"inputs,omitempty"`
	Setup   []Step           `json:"setup"`
	B       []Step           `json:"b"`
	Build   []Step           `json:"build"`
	Package []Step           `json:"package"`
	Tests   []Step           `json:"tests"`
	// DeclaredTests counts the tests listed for any system; Tests keeps only this system's.
	DeclaredTests int      `json:"-"`
	Systems       []string `json:"systems,omitempty"` // read, then used to leave out the workspaces of other systems
}

func (w *Workspace) steps(class string) []Step {
	switch class {
	case "setup":
		return w.Setup
	case "b":
		return w.B
	case "build":
		return w.Build
	case "package":
		return w.Package
	case "test":
		return w.Tests
	}
	return nil
}

type Config struct {
	CI           *CI         `json:"ci,omitempty"`
	Checks       []Check     `json:"checks"`
	Workspaces   []Workspace `json:"workspaces"`
	Setup        []Step      `json:"setup"`
	LintSetup    []Step      `json:"lint_setup,omitempty"` // what the lints need installed
	Fingerprints []string    `json:"fingerprints"`
	Env          []string    `json:"env"`
	// Parallel: this repository's tests may run beside those of its other workspaces.
	Parallel  bool   `json:"parallel_tests,omitempty"`
	repo, sha string // where the list came from; unset for a list that was only parsed
	ctxMu     sync.Mutex
	ctxFor    map[string]Context
	elsewhere int               // workspaces that only another system builds
	history   string            // historyOf this run's files when its checks were asked; "" asks anew
	carried   []string          // workspaces of an earlier request of the same files, whose stored checks stand
	probeOnly bool              // preflight probes required tools but never installs workload toolchains
	deadline  float64           // this request's original time limit also bounds installation and its lock wait
	ctxErr    map[string]error  // a folder whose context could not be made: the request stops (checkContext)
	said      map[string]string // what each tool answered in this request, by command, folder and environment
}

// CI names the committed workflow and ref used by ci and remote.
type CI struct {
	Workflow string `json:"workflow"`
	Ref      string `json:"ref"`
}

func (c *Config) workspace(id string) *Workspace {
	for i := range c.Workspaces {
		if c.Workspaces[i].ID == id {
			return &c.Workspaces[i]
		}
	}
	return nil
}

type ConfigError struct{ Problems []string }

func (e *ConfigError) Error() string { return strings.Join(e.Problems, "; ") }

// relativePath is a path that names no root or drive; it may climb with "..".
func relativePath(path string) bool {
	norm := strings.ReplaceAll(path, "\\", "/")
	return path != "" && !strings.HasPrefix(norm, "/") && !(len(norm) > 1 && norm[1] == ':')
}

// badPath is a path that is empty, names a root or a drive, or climbs out with "..".
func badPath(path string) bool {
	norm := strings.ReplaceAll(path, "\\", "/")
	return path == "" || strings.HasPrefix(norm, "/") || (len(norm) > 1 && norm[1] == ':') || slices.Contains(strings.Split(norm, "/"), "..")
}

// The producer's id names a folder of .gate-inputs: one plain name, never a path (reviewer O24, 13 December).
var (
	inputProducer = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	goPin         = regexp.MustCompile(`^go1\.\d+\.\d+$`)
)

// inputProblems holds each input to one output another workspace declares, of a step that stores outputs (b, build
// or package), where that workspace takes no inputs itself: no cycle, no chain.
func inputProblems(all []Workspace) (problems []string) {
	byID := map[string]*Workspace{}
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	for _, ws := range all {
		for _, in := range ws.Inputs {
			from, declared := byID[in.Workspace], 0
			if from != nil && from.ID != ws.ID && len(from.Inputs) == 0 {
				for _, class := range []string{"b", "build", "package"} {
					for _, step := range from.steps(class) {
						declared += either(slices.Contains(step.Outputs, in.Output), 1, 0)
					}
				}
			}
			if declared > 1 { // which step's file is the input would not be said (reviewer O24)
				problems = append(problems, fmt.Sprintf("workspace %s: input %s of %s is declared by %d of its steps: one only", ws.ID, in.Output, in.Workspace, declared))
			} else if declared == 0 {
				problems = append(problems, fmt.Sprintf("workspace %s: input %s of %s is not an output that workspace declares (a workspace with inputs of its own, or itself, is none)", ws.ID, in.Output, in.Workspace))
			}
		}
	}
	return problems
}

// executableOutput gives an explicit executable output ("name{exe}") its platform suffix. Data files keep their names.
func executableOutput(rel string) string {
	if stem, ok := strings.CutSuffix(rel, "{exe}"); ok {
		return stem + exeSuffix
	}
	return rel
}

// thisSystem is false for an item that names its systems ("windows", "macos", "linux") and not this one: it is then left out of the list.
func thisSystem(systems []string, where string, problems *[]string) bool {
	here, mine := strings.Replace(runtime.GOOS, "darwin", "macos", 1), systems == nil
	for _, name := range systems {
		mine = mine || name == here
		if name != "windows" && name != "macos" && name != "linux" {
			*problems = append(*problems, where+`: 'systems' is a non-empty list of "windows", "macos" and "linux"`)
			return false
		}
	}
	if systems != nil && len(systems) == 0 {
		*problems = append(*problems, where+`: 'systems' is a non-empty list of "windows", "macos" and "linux"`)
	}
	return mine
}

func listOf(raw any) []any {
	list, _ := raw.([]any)
	return list
}

func stringList(raw any) ([]string, bool) {
	if raw == nil {
		return []string{}, true
	}
	list, ok := raw.([]any)
	if !ok {
		return []string{}, false
	}
	out := []string{}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || s == "" {
			return []string{}, false
		}
		out = append(out, s)
	}
	return out, true
}

// reads is a list of paths inside the repository, sorted and without repeats; nil (not given) is the whole folder.
func reads(list []string, where string, problems *[]string) []string {
	if list == nil {
		return []string{"."}
	}
	if len(list) == 0 {
		*problems = append(*problems, where+": 'reads' must be a non-empty list of paths")
		return []string{"."}
	}
	for _, path := range list {
		if badPath(path) {
			*problems = append(*problems, fmt.Sprintf("%s: 'reads' path %q must be inside the repository", where, path))
		}
	}
	out := slices.Clone(list)
	slices.Sort(out)
	return slices.Compact(out)
}

// timeout is a step's or check's time cap in seconds; none given is def, and none may pass the 60 minutes of G16.
func timeout(n, def int, where string, problems *[]string) int {
	switch {
	case n == 0:
		return def
	case n < 0:
		*problems = append(*problems, where+": 'timeout_s' must be a positive number")
	case n > stepTimeoutS:
		*problems = append(*problems, fmt.Sprintf("%s: 'timeout_s' is over the %d seconds any step may run (G16)", where, stepTimeoutS))
	}
	return n
}

// publishing is what publishes or signs, read word by word (P179, 26 December 2026): signing and releases are @rightkit/release's, through right-release.
var publishing = regexp.MustCompile(strings.Join([]string{
	`\bgh\b(?:\s+-{1,2}[a-z][\w-]*(?:=\S+|\s+[^\s-]\S*)?)*\s+release\s+(?:create|upload|edit)(?:\s|$)`,
	`\b(?:npm|pnpm|yarn|cargo|right-release)\s+(?:\S+\s+)*?publish(?:\s|$)`,
	`\bcargo\s+(?:\+\S+\s+)?release\b(?:[^;&|]*\s)?(?:--execute|-x)(?:\s|$)`, // cargo-release publishes only with --execute or -x; without either it is a dry run (six, 26 December 2026)
	`\bright-release\s+(?:\S+\s+)*?sign-\S*(?:\s|$)`,
	`\bcodesign\b|\brcodesign\b|\bnotarytool\b`,
	`\bsigntool(?:\.exe)?\b`,
	`\bsecurity\s+import(?:\s|$)`,
	`\bdocker\s+(?:\S+\s+)*?push(?:\s|$)`,
	`\btwine\s+(?:\S+\s+)*?upload(?:\s|$)`,
}, "|"))

// publishes is what a step's or a check's command publishes or signs, or "": each part of a chain is read after shellRead. --dry-run,
// --help, codesign's verify and display, signtool verify and the release reads publish nothing.
func publishes(cmd string) string {
	for _, seg := range shellSegments.Split(shellRead(cmd), -1) {
		words := strings.Fields(seg)
		if slices.ContainsFunc(words, func(w string) bool { return w == "--dry-run" || w == "--help" }) || quietSigner(words) {
			continue
		}
		if m := publishing.FindString(seg); m != "" {
			return strings.TrimSpace(m)
		}
		if ghWritesRelease(words) {
			return "gh api"
		}
	}
	return ""
}

// quietSigner is a signing tool asked only to check: codesign's verify and display, rcodesign and signtool verify. A command that
// asks for a signature is never quiet, whatever else it checks (P179, 26 December 2026).
func quietSigner(words []string) bool {
	switch {
	case signs(words):
		return false
	case slices.Contains(words, "codesign"):
		return slices.ContainsFunc(words, func(w string) bool { return w == "--verify" || w == "-v" || w == "--display" || w == "-d" })
	case slices.Contains(words, "rcodesign"):
		return slices.Contains(words, "verify")
	}
	i := slices.Index(words, "signtool")
	return i >= 0 && i+1 < len(words) && words[i+1] == "verify"
}

// signs is whether a command's words ask for a signature: a sign word, or -s and --sign, alone or in a cluster such as -fs.
func signs(words []string) bool {
	for _, w := range words {
		if w == "sign" || w == "-s" || w == "--sign" || strings.HasPrefix(w, "--sign=") || (strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.Contains(w[1:], "s")) {
			return true
		}
	}
	return false
}

// ghWritesRelease is a gh api call that writes to a release: its method is not GET, and a field makes it a POST.
func ghWritesRelease(words []string) bool {
	if len(words) < 3 || words[0] != "gh" || words[1] != "api" {
		return false
	}
	method, release := "", false
	for i := 2; i < len(words); i++ {
		switch w := words[i]; {
		case (w == "-x" || w == "--method") && i+1 < len(words):
			method = words[i+1]
			i++
		case strings.HasPrefix(w, "--method="):
			method = strings.TrimPrefix(w, "--method=")
		case w == "-f" || w == "--field" || w == "--raw-field" || w == "--input":
			if method == "" {
				method = "post"
			}
		case strings.HasPrefix(w, "-"):
		default:
			release = release || strings.Contains(w, "releases")
		}
	}
	return release && method != "" && method != "get"
}

// steps checks a list of steps and keeps those of this system. A setup step's outputs are from its workspace's folder and may be above it (a Tauri app's frontend sits
// above src-tauri); a workspace's parse holds them inside the repository.
func steps(list []Step, where, dir string, problems *[]string) []Step {
	out := []Step{}
	setup, readsAll := strings.HasSuffix(where, ".setup"), strings.HasSuffix(where, "setup")
	for i, step := range list {
		at := fmt.Sprintf("%s[%d]", where, i)
		step.Cmd = strings.TrimSpace(step.Cmd)
		switch {
		case step.Cmd == "":
			*problems = append(*problems, at+" needs a 'cmd'")
			continue
		case step.Signs != nil: // the gate no longer pins a step's programs: say so, never ignore a pin
			*problems = append(*problems, at+": 'signs' is no longer supported: the gate does not pin the programs a step starts")
		case publishes(step.Cmd) != "":
			*problems = append(*problems, fmt.Sprintf("%s: %q publishes or signs: that is @rightkit/release's, through right-release, never a step's", at, publishes(step.Cmd)))
		}
		if !thisSystem(step.Systems, at, problems) {
			continue
		}
		step.Outputs = either(step.Outputs == nil, []string{}, step.Outputs)
		for j, o := range step.Outputs {
			if !setup {
				o = executableOutput(o)
				step.Outputs[j] = o
			}
			if bad := either(setup, !relativePath(o), badPath(o)); bad {
				*problems = append(*problems, at+": 'outputs' must be paths inside the target folder")
				break
			}
			if full := path.Clean(path.Join(filepath.ToSlash(dir), filepath.ToSlash(o))); setup && dir != "" && (full == ".." || strings.HasPrefix(full, "../")) {
				*problems = append(*problems, fmt.Sprintf("%s: output %q is outside the repository", at, o))
			}
		}
		if step.Reads != nil || readsAll { // else the workspace's
			step.Reads = reads(step.Reads, at, problems)
		}
		step.Systems = nil
		out = append(out, step)
	}
	return out
}

// parseConfig validates a step list and fills in defaults. The error holds every problem found, not just the first.
func parseConfig(text, name string) (*Config, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &top); err != nil || top == nil {
		return nil, &ConfigError{[]string{fmt.Sprintf("%s is not a valid JSON object: %v", name, either(err == nil, errors.New("null"), err))}}
	}
	cfg := &Config{Checks: []Check{}, Workspaces: []Workspace{}}
	if err := json.Unmarshal([]byte(text), cfg); err != nil {
		return nil, &ConfigError{[]string{fmt.Sprintf("%s has the wrong shape: %v", name, err)}}
	}
	var problems []string
	var unknown []string
	for key := range top {
		if !slices.Contains([]string{"checks", "workspaces", "setup", "lint_setup", "fingerprints", "env", "ci", "parallel_tests"}, key) {
			unknown = append(unknown, key)
		}
	}
	if sort.Strings(unknown); len(unknown) > 0 {
		problems = append(problems, "unknown top-level keys: "+strings.Join(unknown, ", "))
	}
	if cfg.CI != nil {
		dec := json.NewDecoder(strings.NewReader(string(top["ci"])))
		dec.DisallowUnknownFields()
		cfg.CI.Ref = either(cfg.CI.Ref == "", "main", cfg.CI.Ref)
		if dec.Decode(&CI{}) != nil || !validWorkflowName.MatchString(cfg.CI.Workflow) || !validRef.MatchString(cfg.CI.Ref) || strings.Contains(cfg.CI.Ref, "..") {
			problems = append(problems, "'ci' must be {\"workflow\": \"<file>.yml\", \"ref\": \"<branch>\"}")
		}
	}
	seen, kept := map[string]bool{}, cfg.Checks[:0]
	for i, check := range cfg.Checks {
		where := fmt.Sprintf("checks[%d]", i)
		if check.Standard {
			if check.ID == "" || check.Cmd != "" || check.Reads != nil || (check.Dir != "" && check.Dir != ".") {
				problems = append(problems, where+`: the standard check is {"id": ..., "standard": true}, with no 'cmd', 'dir' or 'reads': `+
					"the gate gives its command, and it reads the whole commit from its root")
				continue
			}
			check.Dir, check.Reads = ".", []string{"."}
		} else if check.ID == "" || check.Cmd == "" {
			problems = append(problems, where+" needs an 'id' and a 'cmd'")
			continue
		}
		if !thisSystem(check.Systems, where, &problems) {
			continue
		}
		if check.Files != nil {
			problems = append(problems, where+": 'files' is no longer supported: a check runs once, on the whole commit")
		}
		if seen[check.ID] {
			problems = append(problems, fmt.Sprintf("%s: id %q is used twice", where, check.ID))
		}
		seen[check.ID] = true
		if check.Standard && seen[floorKey] {
			problems = append(problems, where+": a step list has one standard check")
		}
		seen[floorKey] = seen[floorKey] || check.Standard
		check.Dir, check.Cmd = either(check.Dir == "", ".", check.Dir), strings.TrimSpace(check.Cmd)
		if why := publishes(check.Cmd); why != "" { // P179: a check is held to the rule a step is (a script that publishes cannot be seen here)
			problems = append(problems, fmt.Sprintf("%s: %q publishes or signs: that is @rightkit/release's, through right-release, never a check's", where, why))
		}
		if badPath(check.Dir) {
			problems = append(problems, where+": 'dir' must be inside the repository")
		}
		if check.Kind != "" && check.Kind != "cargo" && check.Kind != "go" && check.Kind != "node" {
			problems = append(problems, where+`: 'kind' is "cargo", "go" or "node"`)
		}
		if !check.Standard {
			// An entry is one exact file or folder. A pattern named no path, so its check never ran again after its first pass; and "!path" takes
			// a file or folder out of a folder the check reads (RightKit, 23 December 2026: a version raise reran its scripts' tests in every build).
			var skips []string
			check.Reads = slices.DeleteFunc(check.Reads, func(entry string) bool {
				path, skip := strings.CutPrefix(entry, "!")
				if strings.ContainsAny(path, "*?[") || skip && path == "" {
					problems = append(problems, fmt.Sprintf("%s: 'reads' entry %q names nothing: an entry is one exact file or folder, never a pattern", where, entry))
				} else if skip {
					skips = append(skips, path)
				}
				return skip
			})
			check.Reads = reads(check.Reads, where, &problems)
			for _, skip := range skips {
				if name := cleanOrDot(skip); badPath(skip) || !slices.ContainsFunc(check.Reads, func(read string) bool {
					folder := cleanOrDot(read)
					return folder == "." && name != "." || strings.HasPrefix(name, folder+"/")
				}) {
					problems = append(problems, fmt.Sprintf("%s: 'reads' exclusion %q lies in no folder this check reads", where, "!"+skip))
				} else {
					check.Skips = append(check.Skips, name)
				}
			}
			slices.Sort(check.Skips)
		}
		check.TimeoutS, check.Systems = timeout(check.TimeoutS, checkTimeoutS, where, &problems), nil
		kept = append(kept, check)
	}
	cfg.Checks = kept
	if len(cfg.Checks) == 0 {
		problems = append(problems, "the step list needs at least one Class A check; Class A is not optional")
	}
	seen, keptWS := map[string]bool{}, cfg.Workspaces[:0]
	for i, ws := range cfg.Workspaces {
		where := fmt.Sprintf("workspaces[%d]", i)
		if ws.ID == "" {
			problems = append(problems, where+" needs an 'id'")
			continue
		}
		if !thisSystem(ws.Systems, where, &problems) {
			cfg.elsewhere++
			continue
		}
		if seen[ws.ID] {
			problems = append(problems, fmt.Sprintf("%s: id %q is used twice", where, ws.ID))
		}
		seen[ws.ID] = true
		ws.Dir = either(ws.Dir == "", ".", ws.Dir)
		if badPath(ws.Dir) {
			problems = append(problems, where+": 'dir' must be inside the repository")
		}
		kind := ws.Kind
		if kind != "" && kind != "cargo" && kind != "go" && kind != "node" {
			problems = append(problems, where+`: 'kind' is "cargo", "go" or "node"`)
		}
		if kind != "go" && ws.Inputs != nil {
			problems = append(problems, where+": 'inputs' is a list of {workspace, output}, for a Go workspace")
		}
		for _, in := range ws.Inputs {
			if !inputProducer.MatchString(in.Workspace) || in.Output == "" || badPath(executableOutput(in.Output)) {
				problems = append(problems, fmt.Sprintf("%s: an input is {\"workspace\": id, \"output\": the output as that workspace declares it}: %v", where, in))
			}
		}
		for j := range ws.Inputs {
			ws.Inputs[j].Output = executableOutput(ws.Inputs[j].Output)
		}
		ws.DeclaredTests = len(ws.Tests)
		ws.Setup, ws.B, ws.Build = steps(ws.Setup, where+".setup", ws.Dir, &problems), steps(ws.B, where+".b", ws.Dir, &problems), steps(ws.Build, where+".build", ws.Dir, &problems)
		ws.Package, ws.Tests = steps(ws.Package, where+".package", ws.Dir, &problems), steps(ws.Tests, where+".tests", ws.Dir, &problems)
		if len(ws.B) == 0 && kind != "go" && kind != "node" {
			problems = append(problems, where+" needs at least one Class B step in 'b'; Class B is not optional")
		}
		switch {
		case kind == "go" && !goPin.MatchString(ws.Toolchain):
			problems = append(problems, where+": a Go workspace pins its toolchain exactly, as 'toolchain': \"go1.X.Y\"")
		case kind != "go" && ws.Toolchain != "":
			problems = append(problems, where+": 'toolchain' is for a Go workspace; Rust's is pinned by rust-toolchain.toml")
		case kind == "go" && (len(ws.Package) > 0 || len(ws.Setup) > 0):
			problems = append(problems, where+": a Go workspace declares b, build and tests, no package or setup")
		}
		if kind == "go" && ws.OnePass {
			problems = append(problems, where+": 'one_pass' is for a Cargo workspace")
		}
		if kind == "go" && len(ws.Tests) == 0 {
			problems = append(problems, where+": a Go workspace needs at least one test on this system")
		}
		if kind == "node" && len(ws.B)+len(ws.Build)+len(ws.Package)+len(ws.Tests) == 0 {
			problems = append(problems, where+": a Node workspace needs at least one declared build, package or test step")
		}
		ws.Reads, ws.TimeoutS, ws.Systems = reads(ws.Reads, where, &problems), timeout(ws.TimeoutS, stepTimeoutS, where, &problems), nil
		keptWS = append(keptWS, ws)
	}
	cfg.Workspaces = keptWS
	problems = append(problems, inputProblems(cfg.Workspaces)...)
	cfg.Setup, cfg.LintSetup = steps(cfg.Setup, "setup", "", &problems), steps(cfg.LintSetup, "lint_setup", "", &problems)
	if len(problems) > 0 {
		return nil, &ConfigError{problems}
	}
	return cfg, nil
}

func digestOf(v any) string {
	b, _ := json.Marshal(v)
	return sha256Hex(b)
}

// digest is one id for a whole step list. A queued job carries it, and the runner refuses the job if the list in force is no longer the same.
func (c *Config) digest() string { return digestOf(c) }

// Every key binds the repository, nearest toolchain file and actual compiler, plus declared versions and environment variables (D11).
type Context struct {
	Kind         string      `json:"kind,omitempty"`
	Fingerprints [][2]string `json:"fingerprints"`
	Env          [][]any     `json:"env"`
	Repo         string      `json:"repo,omitempty"`
	Toolchain    []string    `json:"toolchain,omitempty"`
	Cargo        string      `json:"cargo,omitempty"` // the machine's own Cargo configuration (machineCargo)
	Go           []string    `json:"go,omitempty"`    // a Go workspace: the go it runs, and Go's door (gate-gotool) by content
}

// Memoize tool answers per request under ctxMu. Long-lived services must see replacements (B11).
func (c *Config) fingerprint(cmd *exec.Cmd, where string, env []string) string {
	guarded := Env{}
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			guarded[name] = value
		}
	}
	guarded = guarded.with(goEnv("1")...).with("GATE_HOME", home(), "GATE_LANE", "fingerprint")
	guarded = tripwireEnv(guarded)
	// A fingerprint is a version question, never permission to compile while planning preflight.
	env = guarded.list()
	sorted := slices.Clone(env)
	slices.Sort(sorted)
	id := digestOf([]any{cmd.Args, where, sorted})
	if known, ok := c.said[id]; ok {
		return known
	}
	value := didNotRun
	cmd.Dir, cmd.Env = where, env
	if code, out, ok := capture(cmd, goAnswerS*time.Second); ok {
		value = fmt.Sprintf("%d:%s", code, strings.TrimSpace(out))
	}
	// An in-place replacement can report exactly the same rustc version.
	if cmd.Args[0] == "rustc" && strings.HasPrefix(value, "0:") {
		hash := fileDigest(cmd.Path)
		value = either(hash == "", "error:cannot hash rustc", value+"\nsha256:"+hash)
	}
	if c.said == nil {
		c.said = map[string]string{}
	}
	c.said[id] = value
	return value
}

// context is what can change a result of a step that runs in dir.
func (c *Config) context(dir string) Context {
	return c.contextFor(dir, "", true)
}

func contextKey(dir, kind string) string {
	return cleanOrDot(dir) + either(kind == "node" || kind == "go", "\x00"+kind, "")
}

// workspaceContext is Stage 2's: it asks the machine's compiler (rustc -vV, cargo -V, go version) what it is.
func (c *Config) workspaceContext(ws *Workspace) Context { return c.contextFor(ws.Dir, ws.Kind, true) }

// stageOneContext is Stage 1's: declared fingerprints and variables only. Stage 1 asks no compiler anything.
func (c *Config) stageOneContext(dir, kind string) Context { return c.contextFor(dir, kind, false) }

// Check setup has only the capabilities its declared checks need. The presence of an unrelated Rust
// workspace is not a request to install that workspace's compiler during preflight.
func (c *Config) checkSetupContext() Context {
	for _, check := range c.Checks {
		if !check.Standard && check.Kind != "node" && check.Kind != "go" {
			return c.stageOneContext(".", "")
		}
	}
	return c.stageOneContext(".", "node")
}

func (c *Config) contextFor(dir, kind string, tools bool) Context {
	c.ctxMu.Lock()
	defer c.ctxMu.Unlock()
	dir = cleanOrDot(dir)
	key := contextKey(dir, kind) + either(tools, "", "\x00stage1")
	if ctx, ok := c.ctxFor[key]; ok {
		return ctx
	}
	ctx := Context{Fingerprints: [][2]string{}, Env: [][]any{}}
	rust := kind != "node" && kind != "go" && tools
	if kind == "node" || kind == "go" {
		ctx.Kind = kind
	}
	where, env := "", stepEnv(c.Env).list()
	if c.repo != "" {
		pin := ""
		var err, keyErr error
		if rust {
			where, pin, err = c.toolchainDir(dir)
			if err == nil && pin != "" && !c.probeOnly {
				err = installPinned(where, env, c.deadline)
			}
		} else {
			where = home()
		}
		ctx.Repo, keyErr = repoKey(c.repo)
		if err = errors.Join(err, keyErr); err != nil { // keyed as no repository, or on the machine's default toolchain
			if c.ctxErr == nil {
				c.ctxErr = map[string]error{}
			}
			c.ctxErr[key] = err
		}
		// rustup is not to fetch a toolchain for a question: one that is not there says so, at once.
		if rust {
			quiet := append(slices.Clone(env), "RUSTUP_AUTO_INSTALL=0")
			ctx.Toolchain = []string{pin, c.fingerprint(exec.Command("rustc", "-vV"), where, quiet),
				c.fingerprint(exec.Command("cargo", "-V"), where, quiet)}
		}
	}
	for _, cmd := range c.Fingerprints {
		ctx.Fingerprints = append(ctx.Fingerprints, [2]string{cmd, c.fingerprint(shellCommand(cmd), where, env)})
	}
	if rust {
		ctx.Cargo = machineCargo()
	}
	for i := range c.Workspaces { // a Go workspace's pass holds for the go it ran with, never another
		if ws := &c.Workspaces[i]; tools && kind != "node" && ws.Kind == "go" && cleanOrDot(ws.Dir) == dir {
			if _, why := fetchGoBin(ws.Toolchain, stepEnv(c.Env), max(c.deadline, now()+15)); why != "" && !c.probeOnly {
				if c.ctxErr == nil {
					c.ctxErr = map[string]error{}
				}
				c.ctxErr[key] = errors.New(why)
			}
			ctx.Go = c.goIdentity(ws.Toolchain, where, env)
		}
	}
	if tools && kind == "go" && ctx.Go == nil {
		ctx.Go = c.goIdentity("", where, env)
	}
	for _, name := range c.Env {
		if value, set := os.LookupEnv(name); set {
			ctx.Env = append(ctx.Env, []any{name, value})
		} else {
			ctx.Env = append(ctx.Env, []any{name, nil})
		}
	}
	if c.ctxFor == nil {
		c.ctxFor = map[string]Context{}
	}
	c.ctxFor[key] = ctx
	return ctx
}

// goIdentity is the go a step runs (its pin, what it says it is, where it lives and `go version`): what a pass that
// ran Go holds for. The caller holds ctxMu.
func (c *Config) goIdentity(pin, where string, env []string) []string {
	bin := "go"
	if goBin, why := fetchGoBin(pin, stepEnv(c.Env), max(c.deadline, now()+15)); why == "" && goBin != "" {
		bin = goBin
	}
	local := append(slices.Clone(env), "GOTOOLCHAIN=local", "GOWORK=off")
	return []string{pin, c.fingerprint(exec.Command(bin, "env", "GOVERSION", "GOROOT"), where, local),
		c.fingerprint(exec.Command(bin, "version"), where, local)}
}

// contextOfCheck is a check's context (Stage 1: no compiler is asked). The standard check is keyed on its pins alone.
func (c *Config) contextOfCheck(check *Check) Context {
	if check.Standard {
		return Context{} // classAPlan binds this check to its exact source identity instead
	}
	ctx := c.stageOneContext(check.Dir, check.Kind)
	if strings.Contains(check.Cmd, "GATE_EXECUTABLE") {
		executable, _ := os.Executable()
		ctx.Fingerprints = append(slices.Clone(ctx.Fingerprints), [2]string{"gate-checker", fileDigest(executable)})
	}
	return ctx
}

// Check the same local Go fingerprint used for the cache key. A different version must fail before either running a check or reusing its pass.
// didNotRun stands for the answer of a tool that did not start or did not answer in time.
const didNotRun = "error:could not run"

func (c *Config) checkGoPins() error {
	for i := range c.Checks {
		check := &c.Checks[i]
		if check.Kind != "go" {
			continue
		}
		for _, ws := range c.Workspaces {
			if ws.Kind != "go" || cleanOrDot(ws.Dir) != cleanOrDot(check.Dir) {
				continue
			}
			identity := c.workspaceContext(&ws).Go
			var version string
			if len(identity) >= 2 {
				line, _, _ := strings.Cut(identity[1], "\n")
				version = strings.TrimSuffix(line, "\r")
			}
			if version == didNotRun {
				return fmt.Errorf("check %s: workspace %s: %s", check.ID, ws.ID, goSilent)
			}
			if version != "0:"+ws.Toolchain {
				return fmt.Errorf("check %s: workspace %s pins Go %s, local Go probe returned %q", check.ID, ws.ID, ws.Toolchain, version)
			}
		}
	}
	return nil
}

// Copy the nearest committed rustup pin once into a content-addressed folder.
// On copy failure, probing the default would silently key the wrong compiler.
func (c *Config) toolchainDir(dir string) (where, pin string, err error) {
	for d := dir; ; d = path.Dir(d) {
		for _, name := range []string{"rust-toolchain", "rust-toolchain.toml"} {
			if text, ok := readCommitFile(c.repo, c.sha, path.Join(d, name)); ok {
				root, why := rustupLocation(stepEnv(c.Env).list())
				if why != nil {
					return "", "", why
				}
				if _, why = sharedRoot(); why != nil {
					return "", "", why
				}
				where = sharedPath("toolchains", digestOf([]string{root, name, text})[:32])
				if readText(filepath.Join(where, name)) != text {
					err = writeBytes(filepath.Join(where, name), []byte(text))
				}
				return where, name + "\x00" + text, either(err == nil, nil, fmt.Errorf("the toolchain file %s could not be copied: %v", path.Join(d, name), err))
			}
		}
		if d == "." || d == "/" {
			where = p("state", "toolchains", "none")
			return where, "", os.MkdirAll(where, 0o755)
		}
	}
}

// Linkers and flags in Cargo home and ancestor configs affect every step key.
// Exclude the gate's own stand-in block, which leaves compiled bytes unchanged.
func machineCargo() string {
	var files []string
	cargoHome := realPath(filepath.Dir(cargoConfig())) // two spellings of one Cargo home are one machine
	files = append(files, filepath.Join(cargoHome, "config.toml"), filepath.Join(cargoHome, "config"))
	for d := realPath(home()); ; d = filepath.Dir(d) {
		files = append(files, filepath.Join(d, ".cargo", "config.toml"), filepath.Join(d, ".cargo", "config"))
		if filepath.Dir(d) == d {
			break
		}
	}
	var parts []string
	seen := map[string]bool{}
	for _, f := range files {
		if text := strings.TrimSpace(blockRe.ReplaceAllString(readText(f), "")); text != "" && !seen[f] {
			seen[f] = true
			parts = append(parts, f, text)
		}
	}
	return either(len(parts) == 0, "", digestOf(parts))
}

// Resolve rustup paths through existing parents so aliases share a lock even before installation.
func rustupLocation(env []string) (string, error) {
	values := Env{}
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			values[strings.ToUpper(name)] = value
		}
	}
	root, explicit := values["RUSTUP_HOME"]
	if !explicit {
		user := values[either(runtime.GOOS == "windows", "USERPROFILE", "HOME")]
		if user == "" {
			user, _ = os.UserHomeDir()
		}
		if filepath.IsAbs(user) {
			root = filepath.Join(user, ".rustup")
		}
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("toolchain installation needs an absolute RUSTUP_HOME or account home")
	}
	probe, suffix := filepath.Clean(root), []string{}
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			return realPath(filepath.Join(append([]string{resolved}, suffix...)...)), nil
		}
		if !os.IsNotExist(err) || filepath.Dir(probe) == probe {
			return "", fmt.Errorf("could not resolve Rust toolchain installation root %s: %w", root, err)
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = filepath.Dir(probe)
	}
}

// installCap is the longest a toolchain install may run: 30 minutes, or what is left of the request's time when that is less (16-C #135).
func installCap(left float64) time.Duration {
	return time.Duration(min(left, 30*60) * float64(time.Second))
}

// Install each pinned toolchain once under the machine lock. Concurrent rustup downloads race
// on rename, so steps run with automatic installation disabled (HeardRight, 11 December).
func installPinned(where string, env []string, deadline float64) error {
	root, err := rustupLocation(env)
	if err != nil {
		return err
	}
	if deadline <= 0 {
		deadline = now() + stepTimeoutS
	}
	done := filepath.Join(where, ".installed")
	pin := digestOf([]string{readText(filepath.Join(where, "rust-toolchain")), readText(filepath.Join(where, "rust-toolchain.toml"))})
	var allowed []string
	for _, kv := range env {
		if !strings.HasPrefix(strings.ToUpper(kv), "RUSTUP_AUTO_INSTALL=") && !strings.HasPrefix(strings.ToUpper(kv), "RUSTUP_HOME=") {
			allowed = append(allowed, kv)
		}
	}
	allowed = append(allowed, "RUSTUP_HOME="+root)
	// P049: a marker whose sysroot was known at install voids once that sysroot's rustc is gone (a stat, no process). A marker with no
	// known sysroot counts as before.
	installed := func() bool {
		record := readJSON(done)
		if str(record, "rustup_home") != root || str(record, "pin") != pin {
			return false
		}
		sysroot := str(record, "sysroot")
		return sysroot == "" || exists(filepath.Join(sysroot, "bin", "rustc"+exeSuffix))
	}
	if installed() {
		return nil
	}
	lock := &OsLock{path: filepath.Join(root, ".rustright-install.lock")}
	if why := takeJobLock(lock, M{"deadline": deadline}, "the Rust toolchain installation lock", 200*time.Millisecond); why != "" {
		return fmt.Errorf("toolchain installation: %s", why)
	}
	defer lock.release()
	if installed() {
		return nil
	}
	cmd := exec.Command("rustc", "-vV")
	cmd.Dir, cmd.Env = where, allowed
	var stderr diagnosticTail
	cmd.Stderr = &stderr
	left := deadline - now()
	if left <= 0 {
		return fmt.Errorf("over-deadline: the request's time ran out before installing its Rust toolchain")
	}
	code, out, ok := capture(cmd, installCap(left))
	if !ok || code != 0 {
		return fmt.Errorf("the toolchain the commit pins could not be installed: in %s, `rustc -vV` with rustup allowed to install exited %d (completed=%v); stdout=%q; stderr=%q; run `rustup toolchain install` there", where, code, ok, strings.TrimSpace(out), stderr.String())
	}
	// P049: the sysroot is rustup's folder for the pinned channel and the host that -vV just named: no second process, which would be
	// counted as a rustup call. It is unknown, and the marker counts as before, when that folder holds no rustc.
	known := ""
	if host := hostLine.FindStringSubmatch(out); host != nil {
		channel := pinChannel(where)
		if sysroot := filepath.Join(root, "toolchains", channel+"-"+host[1]); channel != "" && exists(filepath.Join(sysroot, "bin", "rustc"+exeSuffix)) {
			known = sysroot
		}
	}
	return writeJSON(done, M{"rustup_home": root, "pin": pin, "at": now(), "sysroot": known})
}

// hostLine is the host triple that rustc -vV names.
var hostLine = regexp.MustCompile(`(?m)^host: (\S+)`)

// pinChannel is the channel the folder holds a toolchain under: the channel of rust-toolchain.toml, else the text of rust-toolchain.
func pinChannel(where string) string {
	if m := regexp.MustCompile(`channel\s*=\s*"([^"]+)"`).FindStringSubmatch(readText(filepath.Join(where, "rust-toolchain.toml"))); m != nil {
		return m[1]
	}
	return strings.TrimSpace(readText(filepath.Join(where, "rust-toolchain")))
}

// checkContext stops a request whose context could not be made, or whose declared fingerprints fail, for the
// repository's root or for any folder a check or workspace runs in: each may pin its own toolchain (B11 review).
func (c *Config) checkContext(stage2 bool, to string, only []string) error {
	type scope struct{ dir, kind string }
	var scopes []scope
	for _, check := range c.Checks {
		if !check.Standard {
			scopes = append(scopes, scope{check.Dir, check.Kind})
		}
	}
	if stage2 && to != "check" {
		wanted := setOf(only)
		for _, ws := range c.Workspaces {
			if len(wanted) == 0 || wanted[ws.ID] {
				scopes = append(scopes, scope{ws.Dir, ws.Kind})
			}
		}
	}
	if len(scopes) == 0 && len(c.Fingerprints) > 0 {
		scopes = append(scopes, scope{".", "node"}) // explicit global fingerprints still apply to preflight
	}
	for _, item := range scopes {
		dir := cleanOrDot(item.dir)
		ctx := c.contextFor(dir, item.kind, stage2)
		c.ctxMu.Lock()
		err := c.ctxErr[contextKey(dir, item.kind)+either(stage2, "", "\x00stage1")]
		c.ctxMu.Unlock()
		if err != nil {
			return fmt.Errorf("%s: %v", dir, err)
		}
		for _, pair := range ctx.Fingerprints {
			if !strings.HasPrefix(pair[1], "0:") {
				return fmt.Errorf("fingerprint %q failed in %s", pair[0], dir)
			}
		}
	}
	return c.checkGoPins()
}

// stepList is the step list of a build's crates, read when the first of them starts: RightKit's 133 workspaces take 2 s, and each crate read
// them again. It is not preflight's own, which installs no toolchain.
type stepList func() (*Config, string, error)

func readOnce(repo, sha string) stepList {
	var cfg *Config
	source, err := "", error(nil)
	read := sync.OnceFunc(func() { cfg, source, err = resolveConfig(repo, sha) })
	return func() (*Config, string, error) { read(); return cfg, source, err }
}

// resolveConfig resolves the commit's step list. Every list is held to the standard: one that names no standard check is given the row.
// configResolvesA counts the reads of a commit's step list in this process: one per stage run, which the stage keeps (P010, 26 December 2026).
var configResolvesA atomic.Int64

func resolveConfig(repo, sha string) (*Config, string, error) {
	configResolvesA.Add(1)
	files, blobs, err := commitFiles(repo, sha)
	if err != nil {
		return nil, "", fmt.Errorf("could not list the commit's files: %v", err)
	}
	if files[retiredConfig] {
		return nil, "", &ConfigError{[]string{retiredMessage}}
	}
	text, label, found, err := discoverPlan(repo, files, blobs)
	if err != nil {
		return nil, "", &ConfigError{[]string{err.Error()}}
	}
	if !found {
		return nil, "", fmt.Errorf("no step list in the commit: it has no native manifest and no .gate.toml")
	}
	cfg, err := parseConfig(text, label)
	if err == nil && cfg.standardCheck() == nil {
		id := "standard"
		for slices.ContainsFunc(cfg.Checks, func(c Check) bool { return c.ID == id }) {
			id = "gate-" + id
		}
		cfg.Checks = append([]Check{{ID: id, Dir: ".", Reads: []string{"."}, Standard: true, TimeoutS: checkTimeoutS}}, cfg.Checks...)
	}
	if err != nil {
		return nil, "", err
	}
	cfg.repo, cfg.sha, cfg.deadline = repo, sha, now()+stepTimeoutS
	return cfg, "commit: " + label, nil
}

// floorKey marks the standard check among the ids seen; no id has a NUL.
const floorKey = "\x00standard"

func (cfg *Config) standardCheck() (std *Check) {
	for i := range cfg.Checks {
		if cfg.Checks[i].Standard {
			std = &cfg.Checks[i]
		}
	}
	return std
}
