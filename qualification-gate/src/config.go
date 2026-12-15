// The step list of a repository (gate.json).
//
// Per Rev 5 G10, each repository owns its committed gate.json (no owner-held
// lists or build/CI signing). An optional unsigned override at
// <GATE_HOME>/owner/<repo>.json is also accepted when explicitly placed there.
// Every problem with a step list is reported together.
package main

import (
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
	"time"
)

const (
	configFile    = "gate.json"
	checkTimeoutS = 600
	stepTimeoutS  = 60 * 60 // G16: no step runs longer than 60 minutes; a list that asks for more is refused
)

var (
	stages  = []string{"check", "b", "build", "package"}
	classes = []string{"b", "build", "package", "test"}
)

func stageIndex(name string) int { return slices.Index(stages, name) }

type Step struct {
	Cmd     string   `json:"cmd"`
	Outputs []string `json:"outputs"`
	Reads   []string `json:"reads,omitempty"`
	// Signs pins, as path then SHA-256, every program a package step starts:
	// the sealed program, or an interpreter and its sealed script. Only the
	// program the gate starts may sign.
	Signs []string `json:"signs,omitempty"`
}

// WorkspaceInput is one stored output of another workspace: its id, and the output as that workspace declares it.
type WorkspaceInput struct {
	Workspace string `json:"workspace"`
	Output    string `json:"output"`
}

type Check struct {
	ReadsCommit bool     `json:"reads_commit,omitempty"`
	ID          string   `json:"id"`
	Cmd         string   `json:"cmd"`
	Dir         string   `json:"dir"`
	Kind        string   `json:"kind,omitempty"`
	Reads       []string `json:"reads"`
	Files       []string `json:"files"`
	TimeoutS    int      `json:"timeout_s"`
	// The standard check: its command, and the digests of its programs as
	// path then SHA-256, come from this machine's floor.json, not the list.
	Standard bool     `json:"standard,omitempty"`
	Pins     []string `json:"pins,omitempty"`
}

type Workspace struct {
	ID       string   `json:"id"`
	Dir      string   `json:"dir"`
	Reads    []string `json:"reads"`
	TimeoutS int      `json:"timeout_s"`
	OnePass  bool     `json:"one_pass"` // lint while compiling: Cargo's workspace wrapper is clippy's own compiler
	// Kind "node" grants no Rust or native compilation and inherits no Rust toolchain or Cargo identity.
	// An omitted kind or "cargo" remains compile-capable, including scripts that invoke Cargo indirectly.
	// Kind "go" is a Go module (agreed with RightKit, 13 December): its toolchain is pinned here, exactly, as
	// rust-toolchain.toml pins Rust's; its steps are built read-only from go.sum, with no network and no go.work.
	Kind      string `json:"kind,omitempty"`
	Toolchain string `json:"toolchain,omitempty"`
	// Inputs are other workspaces' stored outputs a Go workspace's steps use (test hosts, agreed with RightKit, 13
	// December): copied in verified before its steps, never named by a path the caller gives.
	Inputs  []WorkspaceInput `json:"inputs,omitempty"`
	Setup   []Step           `json:"setup"`
	B       []Step           `json:"b"`
	Build   []Step           `json:"build"`
	Package []Step           `json:"package"`
	Tests   []Step           `json:"tests"`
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
	Blueprint    *Blueprint  `json:"blueprint,omitempty"`
	Checks       []Check     `json:"checks"`
	Workspaces   []Workspace `json:"workspaces"`
	Setup        []Step      `json:"setup"`
	Fingerprints []string    `json:"fingerprints"`
	Env          []string    `json:"env"`
	repo, sha    string      // where the list came from; unset for a list that was only parsed
	copyOf       string      // the folder prefix Class A checks out into: "check", or "standard" for admission's own copy
	ctxMu        sync.Mutex
	ctxFor       map[string]Context
	probeOnly    bool              // preflight probes required tools but never installs workload toolchains
	deadline     float64           // this request's original time limit also bounds installation and its lock wait
	ctxErr       map[string]error  // a folder whose context could not be made: the request stops (checkContext)
	said         map[string]string // what each tool answered in this request, by command, folder and environment
}

// CI is the repository's workflow_dispatch workflow. `--to ci` requires local Class A, build and tests;
// `--to ci-only` requires local Class A and leaves all build and test work to that workflow.
// Each repository names its own in its committed gate.json; nothing on the machine names it.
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

// insideRepo refuses a setup output that, from the workspace's folder, leaves the repository.
func insideRepo(steps []Step, dir, where string, problems *[]string) []Step {
	for i, step := range steps {
		for _, out := range step.Outputs {
			if full := path.Clean(path.Join(filepath.ToSlash(dir), filepath.ToSlash(out))); full == ".." || strings.HasPrefix(full, "../") {
				*problems = append(*problems, fmt.Sprintf("%s[%d]: output %q is outside the repository", where, i, out))
			}
		}
	}
	return steps
}

// relativePath is a path that names no root or drive; it may climb with "..".
func relativePath(v any) bool {
	path, ok := v.(string)
	norm := strings.ReplaceAll(path, "\\", "/")
	return ok && path != "" && !strings.HasPrefix(norm, "/") && !(len(norm) > 1 && norm[1] == ':')
}

func badPath(v any) bool {
	path, ok := v.(string)
	if !ok || path == "" {
		return true
	}
	norm := strings.ReplaceAll(path, "\\", "/")
	return strings.HasPrefix(norm, "/") || (len(norm) > 1 && norm[1] == ':') ||
		slices.Contains(strings.Split(norm, "/"), "..")
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Only explicit executable outputs get a platform suffix. Data files keep their names.
var inputProducer = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// parseInputs reads a workspace's inputs: [{"workspace": id, "output": rel}], for a Go workspace only.
func parseInputs(raw any, kind, where string, problems *[]string) (out []WorkspaceInput) {
	if raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok || kind != "go" {
		*problems = append(*problems, where+": 'inputs' is a list of {workspace, output}, for a Go workspace")
		return nil
	}
	for _, item := range list {
		obj, _ := item.(map[string]any)
		ws, _ := obj["workspace"].(string)
		rel, _ := obj["output"].(string)
		// The producer's id names a folder of .gate-inputs: one plain name, never a path (reviewer O24, 13 December).
		if !inputProducer.MatchString(ws) || rel == "" || len(obj) != 2 || badPath(executableOutput(rel)) {
			*problems = append(*problems, fmt.Sprintf("%s: an input is {\"workspace\": id, \"output\": the output as that workspace declares it}: %v", where, item))
			continue
		}
		out = append(out, WorkspaceInput{ws, executableOutput(rel)})
	}
	return out
}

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

func executableOutput(rel string) string {
	if stem, ok := strings.CutSuffix(rel, "{exe}"); ok {
		return stem + exeSuffix
	}
	return rel
}

func parseReads(raw any, where string, problems *[]string) []string {
	if raw == nil {
		return []string{"."}
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		*problems = append(*problems, where+": 'reads' must be a non-empty list of paths")
		return []string{"."}
	}
	out := make([]string, 0, len(list))
	for _, path := range list {
		if badPath(path) {
			*problems = append(*problems, fmt.Sprintf("%s: 'reads' path %s must be inside the repository", where, show(path)))
		}
		s, ok := path.(string)
		if !ok {
			s = show(path)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func parseTimeout(raw any, def int, where string, problems *[]string) int {
	if raw == nil {
		return def
	}
	n, ok := raw.(float64)
	if !ok || n <= 0 {
		*problems = append(*problems, where+": 'timeout_s' must be a positive number")
		return def
	}
	if n > stepTimeoutS {
		*problems = append(*problems, fmt.Sprintf("%s: 'timeout_s' is over the %d seconds any step may run (G16)", where, stepTimeoutS))
	}
	return int(n)
}

func parseSteps(raw any, where string, problems *[]string) []Step {
	steps := []Step{}
	if raw == nil {
		return steps
	}
	list, ok := raw.([]any)
	if !ok {
		*problems = append(*problems, where+" must be a list")
		return steps
	}
	for i, item := range list {
		if s, ok := item.(string); ok {
			item = map[string]any{"cmd": s}
		}
		obj, ok := item.(map[string]any)
		cmd, isStr := obj["cmd"].(string)
		if !ok || !isStr || strings.TrimSpace(cmd) == "" {
			*problems = append(*problems, fmt.Sprintf("%s[%d] needs a 'cmd'", where, i))
			continue
		}
		if otherSystem(obj, fmt.Sprintf("%s[%d]", where, i), problems) {
			continue
		}
		outputs := []string{}
		if rawOut := obj["outputs"]; truthy(rawOut) {
			outList, valid := stringList(rawOut)
			// A workspace's setup outputs are from its folder, and may be above it: a Tauri app's frontend sits
			// above src-tauri (G2, 11 December); the workspace's parse holds them inside the repository.
			setup := strings.HasSuffix(where, ".setup")
			for i, o := range outList {
				if !setup {
					o = executableOutput(o)
					outList[i] = o
				}
				if badPath(o) && !(setup && relativePath(o)) {
					valid = false
				}
			}
			if !valid {
				*problems = append(*problems, fmt.Sprintf("%s[%d]: 'outputs' must be paths inside the target folder", where, i))
			} else {
				outputs = outList
			}
		}
		step := Step{Cmd: strings.TrimSpace(cmd), Outputs: outputs}
		// 'signs' pins every program the step starts: the sealed program, or an
		// interpreter and then the sealed script it runs, each by its digest.
		if raw, given := obj["signs"]; given {
			pins, _ := raw.([]any)
			if one, ok := raw.(map[string]any); ok {
				pins = []any{one}
			}
			w := words(step.Cmd)
			for n, pin := range pins {
				m, _ := pin.(map[string]any)
				program, _ := m["program"].(string)
				sum, _ := m["sha256"].(string)
				if !strings.HasSuffix(where, ".package") || n > 1 || !filepath.IsAbs(program) || len(sum) != 64 || !isLeaseName(sum[:32]) || !isLeaseName(sum[32:]) {
					*problems = append(*problems, fmt.Sprintf("%s[%d]: 'signs' is a package step's {\"program\": absolute path, \"sha256\": its digest}, or two: an interpreter, then its script", where, i))
				} else if w == nil || len(w) <= n || w[n] != program {
					*problems = append(*problems, fmt.Sprintf("%s[%d]: a step that signs is run without a shell: plain words, \"double quotes\" around a word with spaces, and the programs 'signs' pins as its first words, in order", where, i))
				}
				step.Signs = append(step.Signs, program, sum)
			}
			if len(pins) == 0 {
				*problems = append(*problems, fmt.Sprintf("%s[%d]: 'signs' pins no program", where, i))
			}
		}
		if reads, given := obj["reads"]; given || strings.HasSuffix(where, "setup") { // else the workspace's
			step.Reads = parseReads(reads, fmt.Sprintf("%s[%d]", where, i), problems)
		}
		steps = append(steps, step)
	}
	return steps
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

// otherSystem is true when a check, workspace or step names its systems
// ("windows", "macos", "linux") and this is not one; it is then left out here.
func otherSystem(item map[string]any, where string, problems *[]string) bool {
	raw, given := item["systems"]
	names, ok := stringList(raw)
	here, mine := strings.Replace(runtime.GOOS, "darwin", "macos", 1), !given
	for _, name := range names {
		mine = mine || name == here
		ok = ok && (name == "windows" || name == "macos" || name == "linux")
	}
	if given && (!ok || len(names) == 0) {
		*problems = append(*problems, where+`: 'systems' is a non-empty list of "windows", "macos" and "linux"`)
	}
	return !mine
}

func listOf(raw any) []any {
	list, _ := raw.([]any)
	return list
}

// idAndDir notes an id that is used twice and reads 'dir', which has to be
// inside the repository.
func idAndDir(item map[string]any, id, where string, seen map[string]bool, problems *[]string) string {
	if seen[id] {
		*problems = append(*problems, fmt.Sprintf("%s: id %s is used twice", where, show(id)))
	}
	seen[id] = true
	var cwd any = "."
	if d, has := item["dir"]; has {
		cwd = d
	}
	if badPath(cwd) {
		*problems = append(*problems, where+": 'dir' must be inside the repository")
	}
	dir, _ := cwd.(string)
	return dir
}

// parseConfig validates a step list and fills in defaults. The error holds
// every problem found, not just the first.
func parseConfig(text, name string) (*Config, error) {
	var top any
	if err := json.Unmarshal([]byte(text), &top); err != nil {
		return nil, &ConfigError{[]string{fmt.Sprintf("%s is not valid JSON: %v", name, err)}}
	}
	raw, ok := top.(map[string]any)
	if !ok {
		return nil, &ConfigError{[]string{name + " must be a JSON object"}}
	}
	var problems []string
	cfg := &Config{Checks: []Check{}, Workspaces: []Workspace{}}
	seen := map[string]bool{}
	for i, v := range listOf(raw["checks"]) {
		where := fmt.Sprintf("checks[%d]", i)
		item, ok := v.(map[string]any)
		id, hasID := item["id"].(string)
		cmd, hasCmd := item["cmd"].(string)
		if ok && item["standard"] != nil {
			_, files := item["files"]
			_, reads := item["reads"]
			if dir, given := item["dir"]; item["standard"] != true || !hasID || hasCmd || files || reads || given && dir != "." {
				problems = append(problems, where+`: the standard check is {"id": ..., "standard": true}, with no 'cmd', 'dir', 'reads' or 'files': `+
					"the gate gives its command, and it reads the whole commit from its root")
				continue
			}
			if !otherSystem(item, where, &problems) {
				idAndDir(item, id, where, seen, &problems)
				if seen[floorKey] {
					problems = append(problems, where+": a step list has one standard check")
				}
				seen[floorKey] = true
				cfg.Checks = append(cfg.Checks, Check{ID: id, Dir: ".", Reads: []string{"."}, Standard: true,
					TimeoutS: parseTimeout(item["timeout_s"], checkTimeoutS, where, &problems)})
			}
			continue
		}
		if !ok || !hasID || !hasCmd {
			problems = append(problems, where+" needs an 'id' and a 'cmd'")
			continue
		}
		if otherSystem(item, where, &problems) {
			continue
		}
		dir := idAndDir(item, id, where, seen, &problems)
		var files []string
		if rawFiles, has := item["files"]; has && rawFiles != nil {
			list, ok := stringList(rawFiles)
			if !ok || len(list) == 0 {
				problems = append(problems, where+`: 'files' must be a non-empty list of patterns such as "*.rs"`)
			} else {
				files = list
			}
		}
		readsCommit, isBool := item["reads_commit"].(bool)
		if _, set := item["reads_commit"]; set && !isBool {
			problems = append(problems, where+": reads_commit must be a boolean")
		}
		cfg.Checks = append(cfg.Checks, Check{ReadsCommit: readsCommit,
			ID: id, Cmd: strings.TrimSpace(cmd), Dir: dir, Kind: parseKind(item["kind"], where, &problems),
			Reads:    parseReads(item["reads"], where, &problems),
			Files:    files,
			TimeoutS: parseTimeout(item["timeout_s"], checkTimeoutS, where, &problems)})
	}
	seen = map[string]bool{}
	for i, v := range listOf(raw["workspaces"]) {
		where := fmt.Sprintf("workspaces[%d]", i)
		item, ok := v.(map[string]any)
		id, hasID := item["id"].(string)
		if !ok || !hasID {
			problems = append(problems, where+" needs an 'id'")
			continue
		}
		if otherSystem(item, where, &problems) {
			continue
		}
		dir := idAndDir(item, id, where, seen, &problems)
		b := parseSteps(item["b"], where+".b", &problems)
		if len(b) == 0 && item["kind"] != "go" && item["kind"] != "node" {
			problems = append(problems, where+" needs at least one Class B step in 'b'; Class B is not optional")
		}
		if _, isBool := item["one_pass"].(bool); item["one_pass"] != nil && !isBool {
			problems = append(problems, where+": 'one_pass' must be true or false")
		}
		kind := parseKind(item["kind"], where, &problems)
		toolchain, _ := item["toolchain"].(string)
		switch {
		case kind == "go" && !regexp.MustCompile(`^go1\.\d+\.\d+$`).MatchString(toolchain):
			problems = append(problems, where+": a Go workspace pins its toolchain exactly, as 'toolchain': \"go1.X.Y\"")
		case kind != "go" && item["toolchain"] != nil:
			problems = append(problems, where+": 'toolchain' is for a Go workspace; Rust's is pinned by rust-toolchain.toml")
		case kind == "go" && (item["b"] != nil || item["build"] != nil || item["package"] != nil || item["setup"] != nil):
			// G20: Go QA is its tests alone, run by go test after Class A; go test builds what it tests.
			problems = append(problems, where+": a Go workspace has only 'tests' (go test ...): no b, build, package or setup")
		}
		cfg.Workspaces = append(cfg.Workspaces, Workspace{
			ID: id, Dir: dir, OnePass: item["one_pass"] == true, Kind: kind, Toolchain: toolchain, Inputs: parseInputs(item["inputs"], kind, where, &problems),
			Reads:    parseReads(item["reads"], where, &problems),
			TimeoutS: parseTimeout(item["timeout_s"], stepTimeoutS, where, &problems),
			Setup:    insideRepo(parseSteps(item["setup"], where+".setup", &problems), dir, where+".setup", &problems),
			B:        b,
			Build:    parseSteps(item["build"], where+".build", &problems),
			Package:  parseSteps(item["package"], where+".package", &problems),
			Tests:    parseSteps(item["tests"], where+".tests", &problems)})
		if kind == "go" && len(cfg.Workspaces[len(cfg.Workspaces)-1].Tests) == 0 {
			problems = append(problems, where+": a Go workspace needs at least one test on this system")
		}
		if ws := cfg.Workspaces[len(cfg.Workspaces)-1]; kind == "node" && len(ws.B)+len(ws.Build)+len(ws.Package)+len(ws.Tests) == 0 {
			problems = append(problems, where+": a Node workspace needs at least one declared build, package or test step")
		}
		for _, step := range cfg.Workspaces[len(cfg.Workspaces)-1].Tests { // Direct Go QA includes vet, which may compile on a cold cache.
			if w := words(step.Cmd); kind == "go" && (len(w) < 2 || w[0] != "go" || (w[1] != "test" && w[1] != "vet") || slices.ContainsFunc(w, func(a string) bool {
				flag, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
				return strings.HasPrefix(a, "-") && (flag == "c" || flag == "o" || flag == "exec" || flag == "toolexec" || flag == "vettool")
			})) {
				problems = append(problems, fmt.Sprintf("%s: a Go workspace's QA is plain go test or go vet, no -c, -o, -exec, -toolexec or -vettool: %q", where, step.Cmd))
			}
		}
	}
	problems = append(problems, inputProblems(cfg.Workspaces)...)
	cfg.Setup = parseSteps(raw["setup"], "setup", &problems)
	if len(cfg.Checks) == 0 {
		problems = append(problems, "the step list needs at least one Class A check; Class A is not optional")
	}
	if cfg.Fingerprints, ok = stringList(raw["fingerprints"]); !ok {
		problems = append(problems, "'fingerprints' must be a list of strings")
	}
	if cfg.Env, ok = stringList(raw["env"]); !ok {
		problems = append(problems, "'env' must be a list of strings")
	}
	cfg.Blueprint = parseBlueprint(raw["blueprint"], &problems)
	for _, check := range cfg.Checks { // a check runs Go programs; it builds and tests nothing of the product
		if why, _ := checkGoPolicy(check.Cmd); why != "" {
			problems = append(problems, fmt.Sprintf("check %q: %s: %q", check.ID, why, check.Cmd))
		}
	}
	for _, ws := range append(cfg.Workspaces, Workspace{ID: "(setup)", Setup: cfg.Setup}) {
		for _, class := range []string{"setup", "b", "build", "package", "test"} {
			for _, step := range ws.steps(class) {
				if why := cargoPolicy(step.Cmd); why != "" {
					problems = append(problems, fmt.Sprintf("workspace %q: %s: %q", ws.ID, why, step.Cmd))
				}
			}
		}
	}
	if ci, ok := raw["ci"].(map[string]any); raw["ci"] != nil {
		cfg.CI = &CI{Workflow: str(ci, "workflow"), Ref: either(str(ci, "ref") != "", str(ci, "ref"), "main")}
		delete(ci, "workflow") // what is left is a key the gate does not know
		delete(ci, "ref")
		if !ok || !validWorkflowName.MatchString(cfg.CI.Workflow) || !validRef.MatchString(cfg.CI.Ref) || strings.Contains(cfg.CI.Ref, "..") || len(ci) > 0 {
			problems = append(problems, "'ci' must be {\"workflow\": \"<file>.yml\", \"ref\": \"<branch>\"}")
		}
	}
	known := map[string]bool{"checks": true, "workspaces": true, "setup": true, "fingerprints": true, "env": true, "blueprint": true, "ci": true}
	var unknown []string
	for key := range raw {
		if !known[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		problems = append(problems, "unknown top-level keys: "+strings.Join(unknown, ", "))
	}
	if len(problems) > 0 {
		return nil, &ConfigError{problems}
	}
	return cfg, nil
}

func parseKind(raw any, where string, problems *[]string) string {
	kind, _ := raw.(string)
	if raw != nil && kind != "cargo" && kind != "go" && kind != "node" {
		*problems = append(*problems, where+`: 'kind' is "cargo", "go" or "node"`)
	}
	return kind
}

func digestOf(v any) string {
	b, _ := json.Marshal(v)
	return sha256Hex(b)
}

// digest is one id for a whole step list. A queued job carries it, and the
// runner refuses the job if the list in force is no longer the same.
func (c *Config) digest() string { return digestOf(c) }

// Context is what can change a result from outside the files a step reads.
// It goes into every key of that step list. A result is one repository's
// (D11: no two repositories share one, however alike their files) on one
// toolchain: the commit's toolchain file nearest the step's folder, and what
// the compiler a step there is given says of itself, whether or not a step
// reads that file or the list names the compiler. Then what the list
// declares: tool versions and named environment variables.
type Context struct {
	Kind         string      `json:"kind,omitempty"`
	Fingerprints [][2]string `json:"fingerprints"`
	Env          [][]any     `json:"env"`
	Repo         string      `json:"repo,omitempty"`
	Toolchain    []string    `json:"toolchain,omitempty"`
	Cargo        string      `json:"cargo,omitempty"` // the machine's own Cargo configuration (machineCargo)
	Go           []string    `json:"go,omitempty"`    // a Go workspace: the go it runs, and Go's door (gate-gotool) by content
}

// fingerprint is what a command such as `rustc --version` prints, run in
// folder where with env, as a step there would run it. Asked once a request
// (the caller holds ctxMu), so a tool changed between two requests is seen by
// the second: the service lives for days (rustright#15, the B11 review).
func (c *Config) fingerprint(cmd *exec.Cmd, where string, env []string) string {
	guarded := Env{}
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			guarded[name] = value
		}
	}
	guarded = guarded.with(goEnv("1")...).with("GATE_HOME", home(), "GATE_LANE", "fingerprint", "RUSTC_WRAPPER", standinInstalled(), "RUSTDOC", standinInstalled())
	// A fingerprint is a version question, never permission to compile while planning preflight.
	// Preserve a refusal even when a shell script ignores its child's failure.
	guarded, witness, err := refusalWitness(guarded)
	if err != nil {
		return "error:" + err.Error()
	}
	defer remove(witness)
	env = guarded.list()
	sorted := slices.Clone(env)
	// The per-command refusal file is transient and not part of this request's fingerprint memo key.
	sorted = slices.DeleteFunc(sorted, func(kv string) bool { return strings.HasPrefix(kv, "GATE_REFUSAL_WITNESS=") })
	slices.Sort(sorted)
	id := digestOf([]any{cmd.Args, where, sorted})
	if known, ok := c.said[id]; ok {
		return known
	}
	value := "error:could not run"
	cmd.Dir, cmd.Env = where, env
	if code, out, ok := capture(cmd, 30*time.Second); ok {
		value = fmt.Sprintf("%d:%s", code, strings.TrimSpace(out))
	}
	if why := refusalProblem(witness); why != "" {
		value = "error:" + why
	}
	if c.said == nil {
		c.said = map[string]string{}
	}
	c.said[id] = value
	return value
}

// context is what can change a result of a step that runs in dir.
func (c *Config) context(dir string) Context {
	return c.contextFor(dir, "")
}

func contextKey(dir, kind string) string {
	return cleanOrDot(dir) + either(kind == "node" || kind == "go", "\x00"+kind, "")
}

func (c *Config) workspaceContext(ws *Workspace) Context { return c.contextFor(ws.Dir, ws.Kind) }

// Check setup has only the capabilities its declared checks need. The presence of an unrelated Rust
// workspace is not a request to install that workspace's compiler during preflight.
func (c *Config) checkSetupContext() Context {
	for _, check := range c.Checks {
		if !check.Standard && check.Kind != "node" && check.Kind != "go" {
			return c.context(".")
		}
	}
	return c.contextFor(".", "node")
}

func (c *Config) contextFor(dir, kind string) Context {
	c.ctxMu.Lock()
	defer c.ctxMu.Unlock()
	dir = cleanOrDot(dir)
	key := contextKey(dir, kind)
	if ctx, ok := c.ctxFor[key]; ok {
		return ctx
	}
	ctx := Context{Fingerprints: [][2]string{}, Env: [][]any{}}
	rust := kind != "node" && kind != "go"
	if !rust {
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
			ctx.Toolchain = []string{pin, c.fingerprint(exec.Command("rustc", "-vV"), where, append(env, "RUSTUP_AUTO_INSTALL=0"))}
		}
	}
	for _, cmd := range c.Fingerprints {
		ctx.Fingerprints = append(ctx.Fingerprints, [2]string{cmd, c.fingerprint(shellCommand(cmd), where, env)})
	}
	if rust {
		ctx.Cargo = machineCargo()
	}
	for i := range c.Workspaces { // a Go workspace's pass holds for the go and the stand-in it ran with, never another
		if ws := &c.Workspaces[i]; kind != "node" && ws.Kind == "go" && cleanOrDot(ws.Dir) == dir {
			ctx.Go = c.goIdentity(ws.Toolchain, where, env)
		}
	}
	if kind == "go" && ctx.Go == nil {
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

// goIdentity is the go a step runs (its pin, what it says it is and where it lives) and Go's door, gate-gotool,
// by content: what a pass that ran Go holds for. The caller holds ctxMu.
func (c *Config) goIdentity(pin, where string, env []string) []string {
	return []string{pin, c.fingerprint(exec.Command("go", "env", "GOVERSION", "GOROOT"), where,
		append(slices.Clone(env), "GOTOOLCHAIN=local", "GOWORK=off")), fileDigest(gotoolInstalled())}
}

// contextOfCheck is a check's context: a check that runs go or gofmt holds for that go and Go's door too, as a Go
// workspace does, whatever folder it runs in (the Oracle on c3f1a492). The standard check is keyed on its pins alone.
func (c *Config) contextOfCheck(check *Check) Context {
	if check.Standard {
		return Context{} // classAPlan binds this check to the floor pins and exact source identity instead
	}
	ctx := c.contextFor(check.Dir, check.Kind)
	if strings.Contains(check.Cmd, "GATE_EXECUTABLE") {
		executable, _ := os.Executable()
		ctx.Fingerprints = append(slices.Clone(ctx.Fingerprints), [2]string{"gate-checker", fileDigest(executable)})
	}
	if _, runsGo := checkGoPolicy(check.Cmd); runsGo && ctx.Go == nil {
		c.ctxMu.Lock()
		ctx.Go = c.goIdentity("", home(), stepEnv(c.Env).list())
		c.ctxMu.Unlock()
	}
	return ctx
}

// Check the same local Go fingerprint used for the cache key. A different
// version must fail before either running a check or reusing its pass.
func (c *Config) checkGoPins() error {
	for i := range c.Checks {
		check := &c.Checks[i]
		if _, runsGo := checkGoPolicy(check.Cmd); !runsGo && check.Kind != "go" {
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
			if version != "0:"+ws.Toolchain {
				return fmt.Errorf("check %s: workspace %s pins Go %s, local Go probe returned %q", check.ID, ws.ID, ws.Toolchain, version)
			}
		}
	}
	return nil
}

// toolchainDir is a folder of the gate's own that holds the commit's rustup
// toolchain file nearest to dir, looking from dir up to the root as rustup
// does, and that file's text: a tool started there is the one a step in dir
// is given. With no such file it is an empty folder and the machine's default.
// The copy is written once (the folder is named by its content), and a copy that cannot be made is an error:
// rustc asked elsewhere would answer for the machine's default toolchain under the commit's pin.
func (c *Config) toolchainDir(dir string) (where, pin string, err error) {
	for d := dir; ; d = path.Dir(d) {
		for _, name := range []string{"rust-toolchain", "rust-toolchain.toml"} {
			if text, ok := readCommitFile(c.repo, c.sha, path.Join(d, name)); ok {
				root, why := rustupLocation(stepEnv(c.Env).list())
				if why != nil {
					return "", "", why
				}
				if _, why = sharedCacheRoot(); why != nil {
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

// machineCargo is what the machine's own Cargo configuration says, for every step's key: a linker or flags set
// there change what is compiled (the Dell, 11 December: turning lld-link on kept old results; the tests then found
// everything stale, tried to compile and were refused). Cargo reads the file in its home and one in every folder
// above the one it runs in, here the gate's home and its parents. The gate's own block (`gate standin block`) is
// left out: it changes nothing that is compiled.
func machineCargo() string {
	var files []string
	cargoHome := filepath.Dir(cargoConfig())
	files = append(files, filepath.Join(cargoHome, "config.toml"), filepath.Join(cargoHome, "config"))
	for d := home(); ; d = filepath.Dir(d) {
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

// Resolve the installation root from the environment rustup will actually
// receive. A missing leaf is resolved through its nearest existing parent,
// so two symlink spellings cannot create two locks for one installation.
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
			return filepath.Join(append([]string{resolved}, suffix...)...), nil
		}
		if !os.IsNotExist(err) || filepath.Dir(probe) == probe {
			return "", fmt.Errorf("could not resolve Rust toolchain installation root %s: %w", root, err)
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = filepath.Dir(probe)
	}
}

// installPinned makes sure the toolchain a commit pins, with the components and targets its file names, is on
// the machine, once for each file and machine. Steps run with RUSTUP_AUTO_INSTALL=0 (stepEnv): two Class A checks
// under a pin not yet installed each had rustup download it at once, and one failed ("could not rename
// downloaded file": HeardRight, 11 December). Here rustup is asked once, under one lock for the machine, as a step
// would ask it, and the answer is kept.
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
	installed := func() bool {
		record := readJSON(done)
		return str(record, "rustup_home") == root && str(record, "pin") == pin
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
	var allowed []string
	for _, kv := range env {
		if !strings.HasPrefix(strings.ToUpper(kv), "RUSTUP_AUTO_INSTALL=") && !strings.HasPrefix(strings.ToUpper(kv), "RUSTUP_HOME=") {
			allowed = append(allowed, kv)
		}
	}
	allowed = append(allowed, "RUSTUP_HOME="+root)
	cmd := exec.Command("rustc", "-vV")
	cmd.Dir, cmd.Env = where, allowed
	var stderr diagnosticTail
	cmd.Stderr = &stderr
	left := deadline - now()
	if left <= 0 {
		return fmt.Errorf("over-deadline: the request's time ran out before installing its Rust toolchain")
	}
	if code, out, ok := capture(cmd, time.Duration(min(left, 30*60)*float64(time.Second))); !ok || code != 0 {
		return fmt.Errorf("the toolchain the commit pins could not be installed: in %s, `rustc -vV` with rustup allowed to install exited %d (completed=%v); stdout=%q; stderr=%q; run `rustup toolchain install` there", where, code, ok, strings.TrimSpace(out), stderr.String())
	}
	return writeJSON(done, M{"rustup_home": root, "pin": pin, "at": now()})
}

// checkContext stops a request whose context could not be made, or whose declared fingerprints fail, for the
// repository's root or for any folder a check or workspace runs in: each may pin its own toolchain (B11 review).
func (c *Config) checkContext(to string, only []string) error {
	type scope struct{ dir, kind string }
	var scopes []scope
	for _, check := range c.Checks {
		if !check.Standard {
			scopes = append(scopes, scope{check.Dir, check.Kind})
		}
	}
	if to != "check" {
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
		ctx := c.contextFor(dir, item.kind)
		c.ctxMu.Lock()
		err := c.ctxErr[contextKey(dir, item.kind)]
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

// cargoPolicy is the owner's rule that only the release profile is ever
// built, in the gate's own target folder, with the gate's share of the
// cores. It reads a step that calls cargo directly; a step that calls
// cargo through a script is the owner's to keep to the rule. (From GPT's
// RustRight 0.8.0, which rewrites the command; this refuses it instead,
// so the step list says what runs.) Every command a step's shell line
// chains (&&, ||, ;, |, &, a new line) is held to the rule, not only the first.
func cargoPolicy(cmd string) string {
	for _, sep := range []string{"&&", "||", ";", "|", "&", "\n"} {
		cmd = strings.ReplaceAll(cmd, sep, "\x00")
	}
	for _, part := range strings.Split(cmd, "\x00") {
		if why := cargoCommand(part); why != "" {
			return why
		}
	}
	return ""
}

func cargoCommand(cmd string) string {
	words := strings.Fields(strings.NewReplacer(`"`, " ", "'", " ").Replace(cmd)) // quotes split a shell line too
	// A command run through a wrapper is the command it runs (reviewer 7655098027): env and its options, cmd /c,
	// and a shell or PowerShell given a command string, which is read again as a step's shell line.
	for len(words) > 0 {
		first := strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe")
		switch {
		case first == "env":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				if words[0] == "-u" && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
			continue
		case first == "cmd" && len(words) > 1 && strings.EqualFold(words[1], "/c"):
			words = words[2:]
			continue
		case (first == "sh" || first == "bash" || first == "pwsh" || first == "powershell") && len(words) > 2 &&
			(words[1] == "-c" || strings.EqualFold(words[1], "-command")):
			return cargoPolicy(strings.Trim(strings.Join(words[2:], " "), `"'`))
		}
		break
	}
	for len(words) > 0 && strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
		name := strings.ToUpper(words[0][:strings.Index(words[0], "=")]) // NAME=value before the command
		for _, own := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_", "CARGO_PROFILE", "CARGO_HOME", "RUSTUP_TOOLCHAIN",
			"GOCACHE", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN", "GOENV"} {
			if strings.HasPrefix(name, own) {
				return "a step must not set its own target folder, profile or toolchain (" + name + ")"
			}
		}
		words = words[1:]
	}
	if len(words) >= 2 && strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe") == "go" {
		return goCommand(words[1:])
	}
	if len(words) < 2 || strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe") != "cargo" {
		return ""
	}
	if strings.HasPrefix(words[1], "+") {
		return "a step must not pick its own toolchain"
	} else if strings.HasPrefix(words[1], "-") {
		return "Cargo's options go after its subcommand, where the gate reads them (" + words[1] + ")"
	} else if words[1] == "clean" {
		return "a step must not clean: Cargo's build folder is the machine's, shared by every workspace (RR-02)"
	}
	for _, w := range words[2:] {
		if w == "--" {
			break
		} else if strings.HasPrefix(w, "-Z") {
			return "a step must not use Cargo's unstable options (" + w + ")"
		}
	}
	compiles := map[string]bool{"build": true, "check": true, "clippy": true, "test": true, "bench": true,
		"doc": true, "rustc": true, "run": true, "install": true}
	if !compiles[words[1]] {
		return ""
	}
	release := false
	args := words[2:]
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		w := args[i]
		switch {
		case w == "--release" || w == "-r" || w == "--profile=release":
			release = true
		case w == "--profile" && i+1 < len(args) && args[i+1] == "release":
			release = true
			i++
		case w == "--profile" || strings.HasPrefix(w, "--profile="):
			return "only the release profile is built"
		case w == "--target-dir" || strings.HasPrefix(w, "--target-dir=") || w == "--jobs" || strings.HasPrefix(w, "--jobs=") ||
			(strings.HasPrefix(w, "-j") && !strings.HasPrefix(w, "--")) || w == "--config" || strings.HasPrefix(w, "--config="):
			return "a step must not set its own target folder, job count or Cargo config (" + w + ")"
		}
	}
	if !release {
		return "only the release profile is built: add --release"
	}
	return ""
}

// resolveConfig is the step list in force for that repository and commit, and where it came from: the commit's own
// gate.json (Rev 5: each repository owns its committed list; nothing on the machine overrides it), held to this
// machine's standard check, with every declared tool command answering.
func resolveConfig(repo, sha string) (*Config, string, error) {
	text, ok := readCommitFile(repo, sha, configFile)
	if !ok {
		return nil, "", fmt.Errorf("no %s in the commit", configFile)
	}
	cfg, err := parseConfig(text, configFile)
	if err == nil {
		err = applyFloor(cfg)
	}
	if err == nil {
		err = cargoOverrides(repo, sha)
	}
	if err == nil {
		err = goModules(repo, sha, cfg)
	}
	if err != nil {
		return nil, "", err
	}
	cfg.repo, cfg.sha, cfg.deadline = repo, sha, now()+stepTimeoutS
	return cfg, "commit: " + configFile, nil
}

// cargoOverrides refuses a commit whose Cargo configuration chooses Cargo's folders, job count or toolchain: the
// gate alone derives them (owner, 12 December: apps never declare or choose the build folder; Revision 3 §3). It
// reads every committed .cargo/config(.toml), before anything is scheduled; Class A is not where this is caught.
func cargoOverrides(repo, sha string) error {
	names, err := gitRun(repo, nil, "", "ls-tree", "-r", "--name-only", sha)
	if err != nil {
		return fmt.Errorf("could not list the commit's files: %v", err)
	}
	var found []string
	for _, name := range strings.Split(names, "\n") {
		if base := path.Base(name); path.Base(path.Dir(name)) != ".cargo" || (base != "config.toml" && base != "config") {
			continue
		}
		text, ok := readCommitFile(repo, sha, name)
		if !ok {
			return fmt.Errorf("%s could not be read from the commit, so what it sets cannot be known: nothing was scheduled", name)
		}
		for _, full := range cargoKeys(text) {
			key := strings.TrimPrefix(full, "env.")
			switch {
			case full == "?":
				found = append(found, name+": a multi-line string, which the gate does not read")
			case full == "build.target-dir" || full == "build.build-dir" || full == "build.jobs" || full == "build.rustc-wrapper":
				found = append(found, name+": "+full)
			case key != full && (strings.HasPrefix(key, "CARGO_TARGET_DIR") || strings.HasPrefix(key, "CARGO_BUILD_") ||
				key == "CARGO_HOME" || key == "RUSTUP_TOOLCHAIN" || key == "RUSTC_WRAPPER"):
				found = append(found, name+": [env] "+key)
			}
		}
	}
	if len(found) > 0 {
		return fmt.Errorf("an app must not choose Cargo's folders, jobs or compiler: the gate sets them (%s); nothing was scheduled", strings.Join(found, "; "))
	}
	return nil
}

// goModules holds a commit's Go workspaces to what the gate builds them from: each has its go.mod and, when it
// requires any module that is not a folder of the same commit (goLocalOnly), its go.sum (dependencies are read,
// never resolved); no go.work anywhere, which would let
// the commit choose the modules a build sees (RightKit, 13 December: apps never choose it).
func goModules(repo, sha string, cfg *Config) error {
	names, err := gitRun(repo, nil, "", "ls-tree", "-r", "--name-only", sha)
	if err != nil {
		return fmt.Errorf("could not list the commit's files: %v", err)
	}
	var problems []string
	for _, name := range strings.Split(names, "\n") {
		if path.Base(name) == "go.work" || path.Base(name) == "go.work.sum" {
			problems = append(problems, name+": a commit does not choose the modules a Go build sees")
		}
	}
	for _, ws := range cfg.Workspaces {
		if ws.Kind != "go" {
			continue
		}
		mod, ok := readCommitFile(repo, sha, path.Join(ws.Dir, "go.mod"))
		if !ok {
			problems = append(problems, "workspace "+ws.ID+": no go.mod in "+ws.Dir)
		} else if why := goLocalOnly(repo, sha, ws.Dir, mod); why != "" {
			problems = append(problems, "workspace "+ws.ID+": "+why)
		}
	}
	if len(problems) > 0 {
		return &ConfigError{problems}
	}
	return nil
}

// goDirectives are a go.mod's require or replace entries, in a block or one to a line, each split into its words.
func goDirectives(mod, verb string) [][]string {
	var out [][]string
	block := false
	for _, line := range strings.Split(mod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(line)) // Go reads require( as require (
		switch {
		case block && len(f) == 1 && f[0] == ")":
			block = false
		case block && len(f) > 0:
			out = append(out, f)
		case len(f) == 2 && f[0] == verb && f[1] == "(":
			block = true
		case len(f) > 1 && f[0] == verb:
			out = append(out, f[1:])
		}
	}
	return out
}

// goLocalOnly says why a Go workspace's modules are not what the gate builds from, or "". A replacement by a path is
// a folder of the same commit holding a go.mod, never one outside it. With a go.sum the modules it requires are
// verified by it; without one, every module the workspace needs, its replacements' own included, must be such a
// folder of the commit (Gate boss, 13 December: RightKit's journeys-go needs only qa/go, which needs nothing), for
// Go has nothing to check anything else by. Nothing is resolved.
func goLocalOnly(repo, sha, dir, mod string) string {
	for _, line := range strings.Split(mod, "\n") { // a quoted, spaced or backslashed path: never read one way only
		code, _, _ := strings.Cut(line, "//")
		if strings.ContainsAny(code, "\"`\\") {
			return "go.mod has a quote or a backslash: a module path or replacement is plain words with forward slashes"
		}
		f := strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(code))
		if slices.Contains(f, "(") && (len(f) != 2 || f[1] != "(") || slices.Contains(f, ")") && len(f) != 1 {
			return "go.mod opens or closes a block with more on its line: " + strings.TrimSpace(code)
		}
	}
	local, replaced := map[string]string{}, map[string]bool{} // module to the commit's folder that replaces it
	for _, r := range goDirectives(mod, "replace") {
		at := slices.Index(r, "=>")
		if at < 1 || at > 2 || len(r) < at+2 || len(r) > at+3 || replaced[r[0]] {
			return "go.mod has a replace not read one way only (one per module): " + strings.Join(r, " ")
		}
		replaced[r[0]] = true
		to := r[at+1]
		if !strings.HasPrefix(to, "./") && !strings.HasPrefix(to, "../") && !filepath.IsAbs(to) && !strings.HasPrefix(to, "/") && !strings.Contains(to, ":") {
			continue // by another module's version: verified by go.sum like any other
		} else if at == 2 || len(r) == at+3 {
			return "go.mod replaces one version of " + r[0] + " by a folder: only the module as a whole, by one folder"
		}
		folder := path.Clean(path.Join(dir, to))
		if filepath.IsAbs(to) || strings.HasPrefix(to, "/") || strings.Contains(to, ":") || folder == ".." || strings.HasPrefix(folder, "../") {
			return "go.mod replaces " + r[0] + " with " + to + ", outside the commit: a build sees only the commit"
		} else if _, ok := readCommitFile(repo, sha, path.Join(folder, "go.mod")); !ok {
			return "go.mod replaces " + r[0] + " with " + to + ", and the commit has no go.mod there"
		}
		local[r[0]] = folder
	}
	if _, sum := readCommitFile(repo, sha, path.Join(dir, "go.sum")); sum {
		return ""
	}
	seen, todo := map[string]bool{}, []string{mod}
	for len(todo) > 0 {
		next := todo[0]
		todo = todo[1:]
		for _, r := range goDirectives(next, "require") {
			folder, ok := local[r[0]]
			if !ok {
				return "go.mod needs " + r[0] + ", not a folder of the commit, and there is no go.sum: dependencies are verified, never resolved"
			} else if !seen[folder] {
				seen[folder] = true
				text, _ := readCommitFile(repo, sha, path.Join(folder, "go.mod"))
				todo = append(todo, text)
			}
		}
	}
	return ""
}

// tomlCode says, for each byte of a TOML line, whether it is outside a string: a basic string with its escapes, or
// a literal one. The quotes themselves are inside.
func tomlCode(line string) []bool {
	code, quote := make([]bool, len(line)), byte(0)
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == '"' && c == '\\':
			i++
		case quote != 0 && c == quote:
			quote = 0
		default:
			code[i] = quote == 0
		}
	}
	return code
}

// checkGoPolicy is the Go rule for a Class A check (reviewer 7661585533): Go's step rule, and no go build, go test or
// go install, since what the product builds and tests is built in 'b' under a lease. go run and go vet stay.
// runsGo: the line runs go or gofmt itself (a script that runs it inside is the owner's to declare as Go).
func checkGoPolicy(cmd string) (why string, runsGo bool) {
	for _, sep := range []string{"&&", "||", ";", "|", "&", "\n"} {
		cmd = strings.ReplaceAll(cmd, sep, "\x00")
	}
	for _, part := range strings.Split(cmd, "\x00") {
		words := strings.Fields(strings.NewReplacer(`"`, " ", "'", " ").Replace(part))
		for len(words) > 0 && strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
			words = words[1:]
		}
		base := ""
		if len(words) > 0 {
			base = strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe")
		}
		runsGo = runsGo || base == "go" || base == "gofmt"
		if len(words) < 2 || base != "go" {
			continue
		}
		args := words[1:]
		for len(args) > 1 && (args[0] == "-C" || strings.HasPrefix(args[0], "-C=")) {
			args = args[either(args[0] == "-C", 2, 1):]
		}
		if why := goCommand(words[1:]); why != "" {
			return why, true
		} else if len(args) > 0 && (args[0] == "build" || args[0] == "test" || args[0] == "install") {
			return "a Class A check does not go " + args[0] + ": the product is built and tested in 'b' and 'tests'", true
		}
	}
	return "", runsGo
}

// goCommand is the Go rule beside Cargo's: the caches are the machine's, so a step does not clean them; Go's
// settings are the gate's, so a step does not write them (go env -w) or take its own share or tool wrapper.
func goCommand(args []string) string {
	// Go's one option before its subcommand, -C dir (or -C=dir), changes folder first (reviewer 7659011894).
	for len(args) > 0 && (args[0] == "-C" || args[0] == "--C" || strings.HasPrefix(args[0], "-C=") || strings.HasPrefix(args[0], "--C=")) {
		args = args[min(len(args), either(strings.Contains(args[0], "="), 1, 2)):]
	}
	if len(args) == 0 {
		return ""
	}
	for _, w := range args[1:] {
		flag, _, _ := strings.Cut(strings.TrimPrefix(w, "-"), "=")
		switch {
		case w == "--":
			return ""
		case args[0] == "clean" && (flag == "cache" || flag == "modcache" || flag == "testcache" || flag == "fuzzcache"):
			return "a step must not clean Go's caches: they are the machine's, shared by every repository (" + w + ")"
		case args[0] == "env" && (flag == "w" || flag == "u"):
			return "a step must not change Go's settings: the gate sets them (" + w + ")"
		case strings.HasPrefix(w, "-") && (flag == "p" || flag == "parallel" || flag == "toolexec"):
			return "a step must not take its own share of the machine or wrap Go's tools (" + w + "): the gate sets them"
		}
	}
	return ""
}

// cargoKeys is every key a Cargo configuration sets, each as its whole dotted name, however TOML writes it: in
// a [table], as a dotted key ("build.target-dir"), quoted, spaced around its dots, or inside an inline table
// (build = { target-dir = "x" }, env = { CARGO_HOME = "x" }), to any depth (reviewer O24, 13 December).
func cargoKeys(text string) []string {
	name := func(raw string) string {
		var parts []string
		for _, part := range strings.Split(raw, ".") {
			parts = append(parts, strings.Trim(strings.TrimSpace(part), `"'`))
		}
		return strings.Join(parts, ".")
	}
	var keys []string
	var assign func(prefix, line string)
	assign = func(prefix, line string) {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return
		}
		full := strings.TrimPrefix(prefix+"."+name(key), ".")
		keys = append(keys, full)
		if value = strings.TrimSpace(value); strings.HasPrefix(value, "{") {
			depth, start, inner := 0, 0, strings.TrimSuffix(strings.TrimPrefix(value, "{"), "}")+","
			code := tomlCode(inner) // what is inside a string is never punctuation (reviewer 7659011894)
			for n := 0; n < len(inner); n++ {
				switch c := inner[n]; {
				case !code[n]:
				case c == '{' || c == '[':
					depth++
				case c == '}' || c == ']':
					depth--
				case c == ',' && depth == 0:
					assign(full, inner[start:n])
					start = n + 1
				}
			}
		}
	}
	if strings.Contains(text, `"""`) || strings.Contains(text, "'''") {
		return []string{"?"} // a multi-line string: where its lines end is not read here, so the file is refused
	}
	section := ""
	for _, line := range strings.Split(text, "\n") {
		code := tomlCode(line)
		for n := range line {
			if code[n] && line[n] == '#' {
				line = line[:n]
				break
			}
		}
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "[") {
			section = name(strings.Trim(line, "[] "))
			continue
		}
		assign(section, line)
	}
	return keys
}

// floorKey marks the standard check among the ids seen; no id has a NUL.
const floorKey = "\x00standard"

// applyFloor holds a step list to this machine's standard check (Rev 5, F3): <GATE_HOME>/floor.json,
// {"cmd": [words], "sha256": [digests]}, pins the shared Class A check every list must run, the words it runs
// with, and the SHA-256 of its first programs, which must be absolute paths. A list that leaves it out is refused
// before anything runs; the list cannot change its command, flags or scope. With no floor.json, nothing is
// required, and gate doctor says so.
func applyFloor(cfg *Config) error {
	var std *Check
	for i := range cfg.Checks {
		if cfg.Checks[i].Standard {
			std = &cfg.Checks[i]
		}
	}
	raw, err := os.ReadFile(p("floor.json"))
	if os.IsNotExist(err) { // fail closed (mandate §6): with no floor pinned, nothing is admitted, marker or not
		return &ConfigError{[]string{"this machine pins no standard check in " + p("floor.json") + ": nothing is admitted until the gate is installed with its floor"}}
	}
	var pin struct {
		Cmd    []string `json:"cmd"`
		Sha256 []string `json:"sha256"`
		// Files are what the program reads beyond the words it is run by (a generator's import closure, its
		// policy): each is held to its digest on every request, as the pinned words are.
		Files map[string]string `json:"files"`
	}
	var quoted []string
	if err == nil && json.Unmarshal(raw, &pin) == nil {
		for _, w := range pin.Cmd {
			quoted = append(quoted, either(strings.Contains(w, " "), `"`+w+`"`, w))
		}
	}
	cmd := strings.Join(quoted, " ")
	if err != nil || len(pin.Sha256) == 0 || len(pin.Sha256) > len(pin.Cmd) || !slices.Equal(words(cmd), pin.Cmd) {
		return fmt.Errorf("%s must be {\"cmd\": [the standard check's words], \"sha256\": [the digest of each program it names first]} (%v)", p("floor.json"), err)
	}
	for i, sum := range pin.Sha256 {
		if !filepath.IsAbs(pin.Cmd[i]) || len(sum) != 64 || !isLeaseName(sum[:32]) || !isLeaseName(sum[32:]) {
			return fmt.Errorf("%s: each pinned program is an absolute path with its SHA-256", p("floor.json"))
		}
	}
	for path, sum := range pin.Files {
		if !filepath.IsAbs(path) || len(sum) != 64 || !isLeaseName(sum[:32]) || !isLeaseName(sum[32:]) {
			return fmt.Errorf("%s: each pinned file is an absolute path with its SHA-256", p("floor.json"))
		}
	}
	if std == nil {
		return &ConfigError{[]string{`the step list has no standard check: add {"id": "standard", "standard": true} to 'checks'. ` +
			"This machine holds every list to the shared Class A check in " + p("floor.json")}}
	}
	std.Cmd = cmd
	for i, sum := range pin.Sha256 {
		std.Pins = append(std.Pins, pin.Cmd[i], sum)
	}
	var files []string // one order, so the cache key is the same for the same floor
	for path := range pin.Files {
		files = append(files, path)
	}
	sort.Strings(files)
	for _, path := range files {
		std.Pins = append(std.Pins, path, pin.Files[path])
	}
	return nil
}
