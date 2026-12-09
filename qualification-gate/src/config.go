// The step list of a repository.
//
// The owner's list is the one in force: a file named <repository folder>.json
// in the gate home's owner folder. Agents can only send a repository, a
// commit and a stage, so a commit cannot change what is checked.
//
// A gate started with GATE_OWNER_ONLY=0 also accepts gate.json read from the
// commit itself, for a repository that has no owner list, with or without an
// owner key: the key then governs only the owner lists there are
// (DECISIONS.md G10). A repository whose list was once taken under the key,
// and every repository while a named key is missing, never fall back.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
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
	stepTimeoutS  = 3 * 60 * 60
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

type Check struct {
	ID       string   `json:"id"`
	Cmd      string   `json:"cmd"`
	Dir      string   `json:"dir"`
	Reads    []string `json:"reads"`
	Files    []string `json:"files"`
	TimeoutS int      `json:"timeout_s"`
}

type Workspace struct {
	ID       string   `json:"id"`
	Dir      string   `json:"dir"`
	Reads    []string `json:"reads"`
	TimeoutS int      `json:"timeout_s"`
	Setup    []Step   `json:"setup"`
	B        []Step   `json:"b"`
	Build    []Step   `json:"build"`
	Package  []Step   `json:"package"`
	Tests    []Step   `json:"tests"`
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
	Blueprint    *Blueprint  `json:"blueprint,omitempty"`
	Checks       []Check     `json:"checks"`
	Workspaces   []Workspace `json:"workspaces"`
	Setup        []Step      `json:"setup"`
	Fingerprints []string    `json:"fingerprints"`
	Env          []string    `json:"env"`
	Repo         string      `json:"-"` // the repository's key: no two repositories share a result
	repo, sha    string      // where the step list was resolved: fingerprints run in its toolchain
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
		cmd, isStr := "", false
		if ok {
			cmd, isStr = obj["cmd"].(string)
		}
		if !ok || !isStr || strings.TrimSpace(cmd) == "" {
			*problems = append(*problems, fmt.Sprintf("%s[%d] needs a 'cmd'", where, i))
			continue
		}
		if otherSystem(obj, fmt.Sprintf("%s[%d]", where, i), problems) {
			continue
		}
		outputs := []string{}
		if rawOut := obj["outputs"]; truthy(rawOut) {
			outList, ok := rawOut.([]any)
			bad := !ok
			for _, o := range outList {
				if badPath(o) {
					bad = true
				}
			}
			if bad {
				*problems = append(*problems, fmt.Sprintf("%s[%d]: 'outputs' must be paths inside the target folder", where, i))
			} else {
				for _, o := range outList {
					outputs = append(outputs, o.(string))
				}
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
		id, hasID := "", false
		cmd, hasCmd := "", false
		if ok {
			id, hasID = item["id"].(string)
			cmd, hasCmd = item["cmd"].(string)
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
		cfg.Checks = append(cfg.Checks, Check{
			ID: id, Cmd: strings.TrimSpace(cmd), Dir: dir,
			Reads:    parseReads(item["reads"], where, &problems),
			Files:    files,
			TimeoutS: parseTimeout(item["timeout_s"], checkTimeoutS, where, &problems)})
	}
	seen = map[string]bool{}
	for i, v := range listOf(raw["workspaces"]) {
		where := fmt.Sprintf("workspaces[%d]", i)
		item, ok := v.(map[string]any)
		id, hasID := "", false
		if ok {
			id, hasID = item["id"].(string)
		}
		if !ok || !hasID {
			problems = append(problems, where+" needs an 'id'")
			continue
		}
		if otherSystem(item, where, &problems) {
			continue
		}
		dir := idAndDir(item, id, where, seen, &problems)
		b := parseSteps(item["b"], where+".b", &problems)
		if len(b) == 0 {
			problems = append(problems, where+" needs at least one Class B step in 'b'; Class B is not optional")
		}
		cfg.Workspaces = append(cfg.Workspaces, Workspace{
			ID: id, Dir: dir,
			Reads:    parseReads(item["reads"], where, &problems),
			TimeoutS: parseTimeout(item["timeout_s"], stepTimeoutS, where, &problems),
			Setup:    parseSteps(item["setup"], where+".setup", &problems),
			B:        b,
			Build:    parseSteps(item["build"], where+".build", &problems),
			Package:  parseSteps(item["package"], where+".package", &problems),
			Tests:    parseSteps(item["tests"], where+".tests", &problems)})
	}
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
	for _, ws := range append(cfg.Workspaces, Workspace{ID: "(setup)", Setup: cfg.Setup}) {
		for _, class := range []string{"setup", "b", "build", "package", "test"} {
			for _, step := range ws.steps(class) {
				if why := cargoPolicy(step.Cmd); why != "" {
					problems = append(problems, fmt.Sprintf("workspace %q: %s: %q", ws.ID, why, step.Cmd))
				}
			}
		}
	}
	known := map[string]bool{"checks": true, "workspaces": true, "setup": true, "fingerprints": true, "env": true, "blueprint": true}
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

func digestOf(v any) string {
	b, _ := json.Marshal(v)
	return sha256Hex(b)
}

// digest is one id for a whole step list. A queued job carries it, and the
// runner refuses the job if the list in force is no longer the same.
func (c *Config) digest() string { return digestOf(c) }

// Context is what the owner declared can change a result from outside the
// repository: tool versions and named environment variables. It goes into
// every key of that step list.
type Context struct {
	Fingerprints [][2]string `json:"fingerprints"`
	Env          [][]any     `json:"env"`
	Repo         string      `json:"repo"`
}

var (
	fingerprintMu    sync.Mutex
	fingerprintCache = map[string]fingerprintEntry{}
)

type fingerprintEntry struct {
	at    time.Time
	value string
}

// fingerprint is the output of a declared command such as `rustc --version`,
// run in folder where with env, as the step would run it. Kept for a minute
// so a burst of requests does not start it again and again.
func fingerprint(cmd, where string, env []string) string {
	id := digestOf([]any{cmd, where, env})
	fingerprintMu.Lock()
	known, ok := fingerprintCache[id]
	fingerprintMu.Unlock()
	if ok && time.Since(known.at) < 60*time.Second {
		return known.value
	}
	value := "error:could not run"
	c := shellCommand(cmd)
	c.Dir, c.Env = where, env
	if code, out, ok := capture(c, 30*time.Second); ok {
		value = fmt.Sprintf("%d:%s", code, strings.TrimSpace(out))
	}
	fingerprintMu.Lock()
	fingerprintCache[id] = fingerprintEntry{time.Now(), value}
	fingerprintMu.Unlock()
	return value
}

// context is what can change a result of a step that runs in dir.
func (c *Config) context(dir string) Context {
	ctx := Context{Fingerprints: [][2]string{}, Env: [][]any{}, Repo: c.Repo}
	where, env := c.toolchainDir(dir), stepEnv(c.Env).list()
	for _, cmd := range c.Fingerprints {
		ctx.Fingerprints = append(ctx.Fingerprints, [2]string{cmd, fingerprint(cmd, where, env)})
	}
	for _, name := range append(append([]string{}, passEnv...), c.Env...) {
		if value, set := os.LookupEnv(name); set {
			ctx.Env = append(ctx.Env, []any{name, value})
		} else {
			ctx.Env = append(ctx.Env, []any{name, nil})
		}
	}
	return ctx
}

// toolchainDir is a folder that holds the commit's rustup toolchain files
// where they sit in it, from the root down to dir, and that folder's dir: a
// tool started there picks the toolchain a step in dir picks.
func (c *Config) toolchainDir(dir string) string {
	files := map[string]string{}
	for d := cleanOrDot(dir); c.repo != ""; d = path.Dir(d) {
		for _, name := range []string{"rust-toolchain.toml", "rust-toolchain"} {
			if text, ok := readCommitFile(c.repo, c.sha, path.Join(d, name)); ok {
				files[path.Join(d, name)] = text
			}
		}
		if d == "." || d == "/" {
			break
		}
	}
	root := p("state", "toolchains", digestOf(files)[:16])
	for rel, text := range files {
		_ = writeBytes(filepath.Join(root, filepath.FromSlash(rel)), []byte(text))
	}
	where := filepath.Join(root, filepath.FromSlash(cleanOrDot(dir)))
	_ = os.MkdirAll(where, 0o755)
	return where
}

// ownerOnly is true unless the gate was started with GATE_OWNER_ONLY=0.
// Then, and only then, a repository with no owner list may use the
// gate.json in the commit.
func ownerOnly() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GATE_OWNER_ONLY"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

func ownerPath(repo string) (string, error) {
	name, err := repoName(repo)
	if err != nil {
		return "", err
	}
	return p("owner", name+".json"), nil
}

// resolveConfig is the step list in force for that repository and commit,
// and where it came from. The owner's file wins over the commit's gate.json.
// cargoPolicy is the owner's rule that only the release profile is ever
// built, in the gate's own target folder, with the gate's share of the
// cores. It reads a step that calls cargo directly; a step that calls
// cargo through a script is the owner's to keep to the rule. (From GPT's
// RustRight 0.8.0, which rewrites the command; this refuses it instead,
// so the step list says what runs.)
func cargoPolicy(cmd string) string {
	words := strings.Fields(cmd)
	for len(words) > 0 && strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
		name := strings.ToUpper(words[0][:strings.Index(words[0], "=")]) // NAME=value before the command
		for _, own := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_", "CARGO_PROFILE", "CARGO_HOME", "RUSTUP_TOOLCHAIN"} {
			if strings.HasPrefix(name, own) {
				return "a step must not set its own target folder, profile or toolchain (" + name + ")"
			}
		}
		words = words[1:]
	}
	if len(words) < 2 || strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe") != "cargo" {
		return ""
	}
	if strings.HasPrefix(words[1], "+") {
		return "a step must not pick its own toolchain"
	} else if strings.HasPrefix(words[1], "-") {
		return "Cargo's options go after its subcommand, where the gate reads them (" + words[1] + ")"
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

func resolveConfig(repo, sha string) (*Config, string, error) {
	path, err := ownerPath(repo)
	if err != nil {
		return nil, "", err
	}
	signedOnce := p("attestation", "signed-"+filepath.Base(path))
	if isFile(path) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		if err := verifyOwnerList(path, b); err != nil {
			return nil, "", err
		}
		if exists(ownerKeySeen()) { // remembered: removing a signed list must not hand the repository to its gate.json
			_ = os.WriteFile(signedOnce, nil, 0o644)
		}
		cfg, err := parseConfig(string(b), filepath.Base(path))
		if err != nil {
			return nil, "", err
		}
		cfg.Repo, err = repoKey(repo)
		cfg.repo, cfg.sha = repo, sha
		return cfg, "owner: " + path, err
	}
	if key := os.Getenv("GATE_OWNER_KEY"); ownerOnly() || exists(signedOnce) || (key != "" && !isFile(key)) {
		return nil, "", fmt.Errorf("this gate runs owner step lists only, and there is none at %s. "+
			"Put the repository's step list there. (A gate started with GATE_OWNER_ONLY=0 "+
			"also accepts %s from the commit.)", path, configFile)
	}
	text, ok := readCommitFile(repo, sha, configFile)
	if !ok {
		return nil, "", fmt.Errorf("no owner step list at %s and no %s in the commit", path, configFile)
	}
	cfg, err := parseConfig(text, configFile)
	if err == nil {
		cfg.Repo, err = repoKey(repo)
		cfg.repo, cfg.sha = repo, sha
	}
	if err != nil {
		return nil, "", err
	}
	return cfg, "commit: " + configFile, nil
}
