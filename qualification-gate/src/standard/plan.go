package main

// Compile plans describe a committed gate.json for the current native system.
// The checker reads Git blobs and its own identity. It never starts an app tool.
import (
	"gate/internal/command"
	"gate/internal/discover"

	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
)

var commit string // RightKit sets this alongside the gate's linker stamp.
var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var planName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type sourceRevision struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

type standardPin struct {
	Identity string `json:"identity"`
	Revision string `json:"revision"`
}

type compilePlan struct {
	Schema   string         `json:"schema"`
	Source   sourceRevision `json:"source"`
	Standard standardPin    `json:"standard"`
	System   string         `json:"system"`
	Nodes    []planNode     `json:"nodes"`
}

type planNode struct {
	ID            string            `json:"id"`
	Adapter       string            `json:"adapter"`
	Root          string            `json:"root"`
	Prerequisites []string          `json:"prerequisites"`
	Inputs        []string          `json:"input_closure"`
	Outputs       []string          `json:"expected_outputs"`
	Required      []string          `json:"required_outcomes"`
	Effect        string            `json:"effect_class"`
	Commands      []string          `json:"commands"`
	Env           map[string]string `json:"env"`
}

type finding struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func issue(code, detail string) *finding { return &finding{Code: code, Detail: detail} }

func pinnedStandard() (standardPin, error) {
	revision := commit
	if revision == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, item := range info.Settings {
				if item.Key == "vcs.revision" {
					revision = item.Value
				}
				if item.Key == "vcs.modified" && item.Value == "true" {
					return standardPin{}, fmt.Errorf("checker built from an uncommitted revision")
				}
			}
		}
	}
	if !revisionPattern.MatchString(revision) || revision == strings.Repeat("0", 40) {
		return standardPin{}, fmt.Errorf("checker lacks a pinned Git revision")
	}
	program, err := os.Executable()
	if err != nil {
		return standardPin{}, err
	}
	raw, err := os.ReadFile(program)
	if err != nil {
		return standardPin{}, err
	}
	return standardPin{Identity: fmt.Sprintf("%x", sha256.Sum256(raw)), Revision: revision}, nil
}

type sourceFiles struct {
	repo, sha string
	blobs     map[string]string
}

func (src sourceFiles) git(args ...string) (string, error) {
	command := quiet(exec.Command("git", append([]string{"-C", src.repo}, args...)...))
	command.Env = append(os.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	bytes, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("could not read committed source using git %s: %w", args[0], err)
	}
	return string(bytes), nil
}

func (src sourceFiles) read(name string) string {
	if id, ok := src.blobs[name]; ok {
		raw, _ := src.git("cat-file", "blob", id)
		return raw
	}
	return ""
}

func systemName() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

type nativeStep struct {
	Cmd     string   `json:"cmd"`
	Reads   []string `json:"reads"`
	Outputs []string `json:"outputs"`
	Systems []string `json:"systems"`
}

type nativeWorkspace struct {
	ID        string            `json:"id"`
	Dir       string            `json:"dir"`
	Kind      string            `json:"kind"`
	Toolchain string            `json:"toolchain"`
	OnePass   bool              `json:"one_pass"`
	Package   []json.RawMessage `json:"package"`
	Systems   []string          `json:"systems"`
	Reads     []string          `json:"reads"`
	B         []json.RawMessage `json:"b"`
	Build     []json.RawMessage `json:"build"`
	Tests     []json.RawMessage `json:"tests"`
	Setup     []json.RawMessage `json:"setup"`
	Inputs    []struct {
		Workspace string
		Output    string
	} `json:"inputs"`
}

type nativeCheck struct {
	Standard bool
	Systems  []string
}

func appliesTo(systems []string) bool {
	return systems == nil || slices.Contains(systems, systemName())
}

func workspaceSteps(rows []json.RawMessage) ([]nativeStep, *finding) {
	var result []nativeStep
	for _, raw := range rows {
		var step nativeStep
		if json.Unmarshal(raw, &step.Cmd) != nil && json.Unmarshal(raw, &step) != nil || strings.TrimSpace(step.Cmd) == "" {
			return nil, issue("INVALID_STEP", "each active step requires an executable command")
		}
		if appliesTo(step.Systems) {
			result = append(result, step)
		}
	}
	return result, nil
}

func safeFile(name string) bool {
	return name != "" && name != "." && filepath.IsLocal(name) && !strings.ContainsAny(name, "\\:\x00") &&
		path.Clean(name) == name && !strings.HasPrefix(name, "../") && name != ".."
}

func manifestFor(adapter, root string) string {
	name := map[string]string{"cargo": "Cargo.toml", "go": "go.mod", "node": "package.json"}[adapter]
	if name == "" {
		return ""
	}
	return path.Join(root, name)
}

func (src sourceFiles) nativeRoot(adapter, root string) bool {
	if root != "." && !safeFile(root) {
		return false
	}
	raw := src.read(manifestFor(adapter, root))
	switch adapter {
	case "cargo":
		return regexp.MustCompile(`(?m)^\s*\[\s*(package|workspace)\s*\]\s*(#.*)?$`).MatchString(raw)
	case "go":
		return regexp.MustCompile(`(?m)^\s*module\s+\S+`).MatchString(raw)
	case "node":
		var metadata map[string]any
		return json.Unmarshal([]byte(raw), &metadata) == nil && metadata != nil
	}
	return false
}

// Resolve the union of the manifest, tracked workspace reads and step reads.
// A declared directory expands in the chosen tree, never in the working copy.
func (src sourceFiles) closure(ws nativeWorkspace, steps []nativeStep) ([]string, *finding) {
	inputs := map[string]bool{manifestFor(ws.Kind, ws.Dir): true}
	for _, declaration := range []string{"gate.json", ".gate.toml"} {
		if src.blobs[declaration] != "" {
			inputs[declaration] = true
		}
	}
	requested := slices.Clone(ws.Reads)
	if ws.Reads == nil || ws.Kind == "go" && len(ws.Build) > 0 {
		requested = append(requested, ".")
	}
	for _, step := range steps {
		requested = append(requested, step.Reads...)
	}
	for _, rel := range requested {
		rel = strings.TrimSuffix(rel, "/")
		if rel != "." && !safeFile(rel) {
			return nil, issue("INPUT_UNRESOLVED", rel)
		}
		matched := false
		for file := range src.blobs {
			if rel == "." || file == rel || strings.HasPrefix(file, rel+"/") {
				inputs[file] = true
				matched = true
			}
		}
		if !matched {
			return nil, issue("INPUT_UNRESOLVED", rel)
		}
	}
	return sorted(inputs), nil
}

func (src sourceFiles) entries(ws nativeWorkspace) ([]planNode, *finding) {
	if !planName.MatchString(ws.ID) {
		return nil, issue("INVALID_ID", ws.ID)
	}
	if ws.Dir == "" {
		ws.Dir = "."
	}
	if ws.Kind == "" {
		ws.Kind = "cargo"
	}
	if !src.nativeRoot(ws.Kind, ws.Dir) {
		return nil, issue("ROOT_UNRESOLVED", ws.Kind+" "+ws.Dir)
	}
	if len(ws.Reads) == 0 {
		return nil, issue("INPUT_UNRESOLVED", "declare reads for "+ws.ID)
	}
	classB, err := workspaceSteps(ws.B)
	if err != nil {
		return nil, err
	}
	if ws.Kind == "cargo" && len(classB) == 0 {
		return nil, issue("INVALID_STEP", "cargo requires an active Class B command")
	}
	builds, err := workspaceSteps(ws.Build)
	if err != nil {
		return nil, err
	}
	if ws.Kind == "go" {
		if !regexp.MustCompile(`^go1\.\d+\.\d+$`).MatchString(ws.Toolchain) || ws.B != nil || ws.Setup != nil || ws.Package != nil {
			return nil, issue("INVALID_STEP", "Go needs a pinned toolchain and direct QA")
		}
		if len(builds) > 0 && (len(builds) != 1 || builds[0].Cmd != "go build ." || len(builds[0].Outputs) != 1 || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*(?:\{exe\})?$`).MatchString(builds[0].Outputs[0]) || len(ws.Inputs) > 0 || ws.OnePass) {
			return nil, issue("INVALID_STEP", "invalid Go executable producer")
		}
	} else if len(ws.Inputs) > 0 {
		return nil, issue("INPUT_UNRESOLVED", "only Go QA stages workspace products")
	}
	builds = append(classB, builds...)
	tests, err := workspaceSteps(ws.Tests)
	if err != nil {
		return nil, err
	}
	setup, err := workspaceSteps(ws.Setup)
	if err != nil {
		return nil, err
	}
	if ws.Kind == "go" {
		if problem := goTestOutcome(tests); problem != nil {
			return nil, problem
		}
	}
	if len(tests) == 0 {
		return nil, issue("MISSING_REQUIRED_OUTCOME", ws.ID)
	}
	if len(builds) == 0 && len(setup) > 0 {
		return nil, issue("INVALID_STEP", "setup requires a producer in this plan")
	}
	product := "product-" + ws.ID
	test := "test-" + ws.ID
	var entries []planNode
	for _, phase := range []struct {
		id, effect string
		steps      []nativeStep
	}{
		{product, "build", builds}, {test, "test", tests},
	} {
		if len(phase.steps) == 0 {
			continue
		}
		steps := phase.steps
		if phase.effect == "build" {
			steps = append(slices.Clone(setup), steps...)
		}
		inputs, problem := src.closure(ws, steps)
		if problem != nil {
			return nil, problem
		}
		n := planNode{ID: phase.id, Adapter: ws.Kind, Root: ws.Dir, Effect: phase.effect, Inputs: inputs,
			Prerequisites: []string{}, Outputs: []string{}, Required: []string{}, Env: map[string]string{}}
		if n.ID == product {
			n.Required = []string{test}
		} else {
			if len(builds) > 0 {
				n.Prerequisites = append(n.Prerequisites, product)
			}
			for _, input := range ws.Inputs {
				n.Prerequisites = append(n.Prerequisites, "product-"+input.Workspace)
			}
			sort.Strings(n.Prerequisites)
			n.Prerequisites = slices.Compact(n.Prerequisites)
		}
		for index, step := range steps {
			n.Commands = append(n.Commands, step.Cmd)
			if phase.effect == "build" {
				if effect := buildEffect(step.Cmd, ws.Dir, map[string]bool{path.Join(ws.Dir, "package.json"): true}, src.read); effect != "" {
					return nil, issue("EFFECT_NOT_ALLOWED", effect)
				}
				if index < len(setup) {
					continue
				}
			}
			for _, out := range step.Outputs {
				out = nativeOutput(out)
				if !safeFile(out) {
					return nil, issue("OUTPUT_ESCAPE", out)
				}
				n.Outputs = append(n.Outputs, path.Join("out", ws.ID, out))
			}
		}
		entries = append(entries, n)
	}
	return entries, nil
}

func nativeOutput(out string) string {
	if base, exe := strings.CutSuffix(out, "{exe}"); exe {
		if runtime.GOOS == "windows" {
			return base + ".exe"
		}
		return base
	}
	return out
}

func (src sourceFiles) discover(pin standardPin) (compilePlan, *finding) {
	var cfg struct {
		Checks     []nativeCheck
		Workspaces []nativeWorkspace
		Env        []string
	}
	p := compilePlan{Schema: "rustright.compile-plan/1", Standard: pin, System: systemName()}
	if !revisionPattern.MatchString(src.sha) {
		return p, issue("SOURCE_MISMATCH", "full commit required")
	}
	id, err := src.git("rev-parse", "--verify", src.sha+"^{commit}")
	if err != nil || strings.TrimSpace(id) != src.sha {
		return p, issue("SOURCE_MISMATCH", src.sha)
	}
	tree, err := src.git("rev-parse", src.sha+"^{tree}")
	if err != nil {
		return p, issue("SOURCE_MISMATCH", err.Error())
	}
	p.Source = sourceRevision{src.sha, strings.TrimSpace(tree)}
	material, err := src.git("ls-tree", "-r", "-z", "--full-tree", src.sha)
	if err != nil {
		return p, issue("SOURCE_MISMATCH", err.Error())
	}
	src.blobs = make(map[string]string)
	for _, item := range strings.Split(material, "\x00") {
		if item == "" {
			continue
		}
		meta, name, ok := strings.Cut(item, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return p, issue("SOURCE_MISMATCH", "invalid Git tree entry")
		}
		if f[0] == "100644" || f[0] == "100755" {
			src.blobs[name] = f[2]
		}
	}
	declared := src.read("gate.json")
	if src.blobs[".gate.toml"] != "" || src.blobs["gate.json"] == "" { // OD-03: the step list the gate makes from the manifests
		files := make(map[string]bool, len(src.blobs))
		for name := range src.blobs {
			files[name] = true
		}
		plan, _, found, err := discover.Discover(files, src.read)
		if err != nil {
			return p, issue("INVALID_CONFIG", err.Error())
		}
		if !found {
			return p, issue("INVALID_CONFIG", "no gate.json, .gate.toml or native manifest in the commit")
		}
		declared = plan
	}
	if err := json.Unmarshal([]byte(declared), &cfg); err != nil {
		return p, issue("INVALID_CONFIG", err.Error())
	}
	standards := 0
	for _, c := range cfg.Checks {
		if c.Standard && appliesTo(c.Systems) {
			standards++
		}
	}
	if standards != 1 {
		return p, issue("STANDARD_REQUIRED", "exactly one active standard check is required")
	}
	for _, key := range cfg.Env {
		if ownedVariable(key) {
			return p, issue("TARGET_OWNERSHIP", key)
		}
	}
	for _, ws := range cfg.Workspaces {
		if !appliesTo(ws.Systems) {
			continue
		}
		nodes, err := src.entries(ws)
		if err != nil {
			return p, err
		}
		p.Nodes = append(p.Nodes, nodes...)
	}
	if len(p.Nodes) == 0 {
		return p, issue("MISSING_REQUIRED_OUTCOME", "no selected compile or test operations")
	}
	for _, ws := range cfg.Workspaces {
		if !appliesTo(ws.Systems) {
			continue
		}
		for _, input := range ws.Inputs {
			name := nativeOutput(input.Output)
			if !safeFile(name) || !slices.ContainsFunc(p.Nodes, func(n planNode) bool {
				return n.ID == "product-"+input.Workspace && slices.Contains(n.Outputs, path.Join("out", input.Workspace, name))
			}) {
				return p, issue("INPUT_UNRESOLVED", input.Workspace+"/"+name)
			}
		}
	}
	return p, checkPlan(p, p)
}

func ownedVariable(key string) bool {
	switch strings.ToUpper(key) {
	case "GATE_BUILD_DIR", "GATE_TARGET_DIR", "CARGO_TARGET_DIR", "CARGO_BUILD_BUILD_DIR", "CARGO_BUILD_TARGET_DIR":
		return true
	}
	return false
}

func checkPlan(actual, expected compilePlan) *finding {
	if actual.Source != expected.Source || actual.System != expected.System {
		return issue("SOURCE_MISMATCH", "commit, tree or host mismatch")
	}
	if actual.Standard != expected.Standard || !revisionPattern.MatchString(actual.Standard.Revision) || actual.Standard.Identity == "" {
		return issue("STANDARD_REQUIRED", "standard omitted or changed")
	}
	byID, want := map[string]planNode{}, map[string]planNode{}
	for _, n := range expected.Nodes {
		want[n.ID] = n
	}
	owners := map[string]string{}
	for _, n := range actual.Nodes {
		original, ok := want[n.ID]
		if _, duplicate := byID[n.ID]; duplicate || !ok || !planName.MatchString(n.ID) {
			return issue("INVALID_ID", n.ID)
		}
		byID[n.ID] = n
		if original.Root != n.Root || original.Adapter != n.Adapter {
			return issue("ROOT_UNRESOLVED", n.ID)
		}
		if n.Effect != original.Effect || n.Effect != "build" && n.Effect != "test" {
			return issue("EFFECT_NOT_ALLOWED", n.ID)
		}
		for key := range n.Env {
			if ownedVariable(key) {
				return issue("TARGET_OWNERSHIP", key)
			}
		}
		if !slices.Equal(n.Inputs, original.Inputs) {
			return issue("INPUT_UNRESOLVED", n.ID)
		}
		if !slices.Equal(n.Required, original.Required) {
			return issue("MISSING_REQUIRED_OUTCOME", n.ID)
		}
		for _, out := range n.Outputs {
			if !safeFile(out) {
				return issue("OUTPUT_ESCAPE", out)
			}
			key := strings.ToLower(out)
			for other, owner := range owners {
				if key == other || strings.HasPrefix(other, key+"/") || strings.HasPrefix(key, other+"/") {
					return issue("OUTPUT_COLLISION", owner+" and "+n.ID)
				}
			}
			owners[key] = n.ID
		}
	}
	for _, n := range actual.Nodes {
		for _, id := range n.Required {
			if test, ok := byID[id]; !ok || test.Effect != "test" || !slices.Contains(test.Prerequisites, n.ID) {
				return issue("MISSING_REQUIRED_OUTCOME", id)
			}
		}
	}
	state := map[string]int{}
	var visit func(string) *finding
	visit = func(id string) *finding {
		n, ok := byID[id]
		if !ok {
			return issue("MISSING_PREREQUISITE", id)
		}
		if state[id] == 1 {
			return issue("PLAN_CYCLE", id)
		}
		if state[id] == 2 {
			return nil
		}
		state[id] = 1
		for _, parent := range n.Prerequisites {
			if problem := visit(parent); problem != nil {
				return problem
			}
		}
		state[id] = 2
		return nil
	}
	for _, n := range actual.Nodes {
		if problem := visit(n.ID); problem != nil {
			return problem
		}
	}
	if !reflect.DeepEqual(expected, actual) {
		return issue("PLAN_DRIFT", "plan differs from the committed declaration")
	}
	return nil
}

func readPlan(filename string, expected compilePlan) *finding {
	raw, err := os.ReadFile(filename)
	if err != nil {
		return issue("INVALID_PLAN", err.Error())
	}
	var p compilePlan
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil || !json.Valid(raw) {
		return issue("INVALID_PLAN", "expected one complete plan")
	}
	return checkPlan(p, expected)
}

// The parser and the standard must refuse the same unsupported Go declarations.
func goTestOutcome(tests []nativeStep) *finding {
	hasTest := false
	for _, step := range tests {
		switch command.GoQA(step.Cmd) {
		case "test":
			hasTest = true
		case "vet":
		default:
			return issue("INVALID_STEP", "Go QA requires plain go test or go vet")
		}
	}
	if !hasTest {
		return issue("MISSING_REQUIRED_OUTCOME", "at least one go test must apply on this system")
	}
	return nil
}
