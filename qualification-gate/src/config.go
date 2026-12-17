// G10. Repositories own gate.json. An explicit unsigned <GATE_HOME>/owner/<repo>.json
// can override it. Report all step-list problems together.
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

var words = command.Words

var isSHA256 = regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString

func stageIndex(name string) int { return slices.Index(stages, name) }

type Step struct {
	Cmd     string   `json:"cmd"`
	Outputs []string `json:"outputs"`
	Reads   []string `json:"reads,omitempty"`
	// Signs pins the signing program or interpreter and script by path and SHA-256.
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
	// The standard check: the gate's own rules (standard.go), run in-process over the commit.
	Standard bool `json:"standard,omitempty"`
}

type Workspace struct {
	ID       string   `json:"id"`
	Dir      string   `json:"dir"`
	Reads    []string `json:"reads"`
	TimeoutS int      `json:"timeout_s"`
	OnePass  bool     `json:"one_pass"` // lint while compiling: Cargo's workspace wrapper is clippy's own compiler
	// Kind "node" grants no Rust or native compilation and inherits no Rust toolchain or Cargo identity.
	// An omitted kind or "cargo" remains compile-capable, including scripts that invoke Cargo indirectly.
	// Go uses a pinned offline module, optional executable build and direct G20 QA.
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
	DeclaredTests int `json:"-"`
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
	Fingerprints []string    `json:"fingerprints"`
	Env          []string    `json:"env"`
	repo, sha    string      // where the list came from; unset for a list that was only parsed
	ctxMu        sync.Mutex
	ctxFor       map[string]Context
	probeOnly    bool              // preflight probes required tools but never installs workload toolchains
	deadline     float64           // this request's original time limit also bounds installation and its lock wait
	ctxErr       map[string]error  // a folder whose context could not be made: the request stops (checkContext)
	said         map[string]string // what each tool answered in this request, by command, folder and environment
}

// CI names the committed workflow and ref used by ci and ci-only.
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
				if !strings.HasSuffix(where, ".package") || n > 1 || !filepath.IsAbs(program) || !isSHA256(sum) {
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
		case kind == "go" && (item["b"] != nil || item["package"] != nil || item["setup"] != nil):
			problems = append(problems, where+": a Go workspace accepts direct QA and an optional executable build, no b, package or setup")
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
		ws := &cfg.Workspaces[len(cfg.Workspaces)-1]
		ws.DeclaredTests = len(listOf(item["tests"]))
		if kind == "go" && len(ws.Build) > 0 {
			step := ws.Build[0]
			if len(ws.Build) != 1 || step.Cmd != "go build ." || len(step.Outputs) != 1 || !filepath.IsLocal(step.Outputs[0]) ||
				!regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`).MatchString(strings.TrimSuffix(step.Outputs[0], exeSuffix)) ||
				!strings.HasSuffix(step.Outputs[0], exeSuffix) || ws.OnePass || len(ws.Inputs) > 0 {
				problems = append(problems, where+": a Go product requires one 'go build .' and a single executable name, without one_pass or staged inputs")
			}
			ws.Build[0].Reads = []string{"."} // go:embed and local module replacements can read outside the package
		}
		if kind == "go" && !slices.ContainsFunc(ws.Tests, func(step Step) bool { return command.GoQA(step.Cmd) == "test" }) {
			problems = append(problems, where+": a Go workspace needs at least one test on this system (go test, not vet alone)")
		}
		if kind == "node" && len(ws.B)+len(ws.Build)+len(ws.Package)+len(ws.Tests) == 0 {
			problems = append(problems, where+": a Node workspace needs at least one declared build, package or test step")
		}
		for _, step := range ws.Tests { // Direct Go QA includes vet, which may compile on a cold cache.
			if kind == "go" && command.GoQA(step.Cmd) == "" {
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
	if ci, ok := raw["ci"].(map[string]any); raw["ci"] != nil {
		cfg.CI = &CI{Workflow: str(ci, "workflow"), Ref: either(str(ci, "ref") != "", str(ci, "ref"), "main")}
		delete(ci, "workflow") // what is left is a key the gate does not know
		delete(ci, "ref")
		if !ok || !validWorkflowName.MatchString(cfg.CI.Workflow) || !validRef.MatchString(cfg.CI.Ref) || strings.Contains(cfg.CI.Ref, "..") || len(ci) > 0 {
			problems = append(problems, "'ci' must be {\"workflow\": \"<file>.yml\", \"ref\": \"<branch>\"}")
		}
	}
	known := map[string]bool{"checks": true, "workspaces": true, "setup": true, "fingerprints": true, "env": true, "ci": true}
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

// Every key binds the repository, nearest toolchain file and actual compiler,
// plus declared versions and environment variables (D11).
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
	local := append(slices.Clone(env), "GOTOOLCHAIN=local", "GOWORK=off")
	return []string{pin, c.fingerprint(exec.Command("go", "env", "GOVERSION", "GOROOT"), where, local),
		c.fingerprint(exec.Command("go", "version"), where, local)}
}

// contextOfCheck is a check's context (Stage 1: no compiler is asked). The standard check is keyed on its pins alone.
func (c *Config) contextOfCheck(check *Check) Context {
	if check.Standard {
		return Context{} // classAPlan binds this check to the floor pins and exact source identity instead
	}
	ctx := c.stageOneContext(check.Dir, check.Kind)
	if strings.Contains(check.Cmd, "GATE_EXECUTABLE") {
		executable, _ := os.Executable()
		ctx.Fingerprints = append(slices.Clone(ctx.Fingerprints), [2]string{"gate-checker", fileDigest(executable)})
	}
	return ctx
}

// Check the same local Go fingerprint used for the cache key. A different
// version must fail before either running a check or reusing its pass.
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

// Linkers and flags in Cargo home and ancestor configs affect every step key.
// Exclude the gate's own stand-in block, which leaves compiled bytes unchanged.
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
			return filepath.Join(append([]string{resolved}, suffix...)...), nil
		}
		if !os.IsNotExist(err) || filepath.Dir(probe) == probe {
			return "", fmt.Errorf("could not resolve Rust toolchain installation root %s: %w", root, err)
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = filepath.Dir(probe)
	}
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

// resolveConfig resolves the commit's step list. Every list is held to the standard: one that names no standard
// check is given the row.
func resolveConfig(repo, sha string) (*Config, string, error) {
	text, label, ok := "", configFile, false
	// OD-03: a commit with .gate.toml, or with no gate.json, takes its step list from its native manifests. A commit
	// with gate.json and no .gate.toml runs that gate.json as it always did.
	if files, blobs, err := commitFiles(repo, sha); err == nil && (files[".gate.toml"] || !files[configFile]) {
		plan, source, found, err := discoverPlan(repo, files, blobs)
		if err != nil {
			return nil, "", &ConfigError{[]string{err.Error()}} // a bad .gate.toml is a bad step list, as a bad gate.json is
		}
		text, label, ok = plan, source, found
	} else {
		text, ok = readCommitFile(repo, sha, configFile)
	}
	if !ok {
		return nil, "", fmt.Errorf("no %s in the commit", configFile)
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
