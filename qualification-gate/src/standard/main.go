// Command gate-standard checks an app against the app standard (STANDARD.md), without compiling.
//
//	gate-standard [repository]      (default: the current folder)
//
// It is the standard check a machine pins as its floor (floor.json in the gate's home: this program and its
// SHA-256). An app's step list only names it, {"id": "standard", "standard": true}, and the gate runs the pinned
// program over the whole commit: an app holds no copy that can fall behind.
//
// It reads the committed files only (git ls-files), prints one line for each rule broken, and exits 1 if any is.
// Exit 0: nothing found. Standard library only. Rules it cannot judge from the files (P2's toolchain on the
// machine, T1, R2) are left to review.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	compiles     = regexp.MustCompile(`\bcargo\s+(build|test|clippy|check|doc|rustc)\b`)
	cargoCheck   = regexp.MustCompile(`\bcargo\s+check\b`)
	clippyOrMake = regexp.MustCompile(`\bcargo\s+(clippy|build)\b`)
	cargoClippy  = regexp.MustCompile(`\bcargo\s+clippy\b`)
	profileTable = regexp.MustCompile(`^\[profile\.([^\]]+)\]\s*$`)
	wrapper      = regexp.MustCompile(`(?i)sccache|RUSTC_WRAPPER|rustc-wrapper|RUSTC_WORKSPACE_WRAPPER`)
	vendoredDir  = regexp.MustCompile(`directory\s*=\s*"([^"]+)"`)
	watchesGit   = regexp.MustCompile(`rerun-if-changed=[^"\n]*\.git\b|\bgit\b["',\s]+["']?(rev-parse|describe|log)|GATE_COMMIT`)
	triggerWords = regexp.MustCompile(`[a-z_]+`)
	// Settings that only say what Cargo's release profile already is: they change nothing.
	defaults = map[string]bool{`panic = "unwind"`: true, "opt-level = 3": true, "lto = false": true, "codegen-units = 16": true,
		"debug = false": true, "debug = 0": true, "incremental = false": true, "overflow-checks = false": true, "debug-assertions = false": true}
	ciInputs = []string{"expected_sha", "expected_tree", "request_id"}
)

// tracked is the files of the commit being checked, by their paths in the repository.
func tracked(repo string) (map[string]bool, error) {
	out, err := quiet(exec.Command("git", "-C", repo, "ls-files", "-z")).Output()
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files[p] = true
		}
	}
	return files, nil
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// profiles is the lines of every [profile.*] table of a Cargo.toml, by the table's name.
func profiles(text string) map[string][]string {
	found, name := map[string][]string{}, ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			name = ""
			if m := profileTable.FindStringSubmatch(line); m != nil {
				name = m[1]
				found[name] = []string{}
			}
		} else if name != "" && line != "" && !strings.HasPrefix(line, "#") {
			found[name] = append(found[name], strings.Join(strings.Fields(line), " "))
		}
	}
	for _, table := range found {
		sort.Strings(table)
	}
	return found
}

// triggers is what starts a workflow, and the inputs it takes when asked: the keys under its top-level `on:`.
func triggers(text string) (on, inputs map[string]bool) {
	on, inputs = map[string]bool{}, map[string]bool{}
	inside := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, " \t"))
		key := strings.Trim(strings.TrimRight(strings.TrimSpace(line), ":"), `'"`)
		isKey := strings.HasSuffix(strings.TrimRight(line, " \t"), ":")
		switch {
		case depth == 0:
			first, rest, _ := strings.Cut(line, ":")
			first = strings.Trim(first, `'" `)
			inside = first == "on" || first == "true"
			if inside && strings.TrimSpace(rest) != "" { // on: push   or   on: [push, pull_request]
				for _, word := range triggerWords.FindAllString(rest, -1) {
					on[word] = true
				}
			}
		case inside && isKey && depth == 2:
			on[key] = true
		case inside && isKey && depth == 6:
			inputs[key] = true
		}
	}
	return on, inputs
}

type step struct {
	Cmd     string
	Reads   []string
	Outputs []string
}

// stepOf reads a step that is written as a command, or as a table with the command and what it reads and makes.
func stepOf(raw json.RawMessage) step {
	var cmd string
	if json.Unmarshal(raw, &cmd) == nil {
		return step{Cmd: cmd}
	}
	var table struct {
		Cmd     string   `json:"cmd"`
		Reads   []string `json:"reads"`
		Outputs []string `json:"outputs"`
	}
	_ = json.Unmarshal(raw, &table)
	return step{table.Cmd, table.Reads, table.Outputs}
}

type stepList struct {
	Checks []struct {
		ID       string          `json:"id"`
		Standard json.RawMessage `json:"standard"`
		Reads    []string        `json:"reads"`
	} `json:"checks"`
	Workspaces []struct {
		ID      string            `json:"id"`
		OnePass bool              `json:"one_pass"`
		Dir     string            `json:"dir"`
		Reads   []string          `json:"reads"`
		Setup   []json.RawMessage `json:"setup"`
		B       []json.RawMessage `json:"b"`
		Build   []json.RawMessage `json:"build"`
		Package []json.RawMessage `json:"package"`
		Tests   []json.RawMessage `json:"tests"`
	} `json:"workspaces"`
	CI json.RawMessage `json:"ci"`
}

// namesWhatItReads is false for no 'reads' at all and for one that is the whole repository.
func namesWhatItReads(reads []string) bool {
	for _, r := range reads {
		if strings.Trim(r, "./") == "" {
			return false
		}
	}
	return len(reads) > 0
}

func check(repo string) ([]string, error) {
	repo, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(repo); err == nil {
		repo = real
	}
	files, err := tracked(repo)
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %v", repo, err)
	}
	if !files["gate.json"] {
		return []string{"S0 no gate.json in the commit"}, nil
	}
	read := func(rel string) string {
		raw, _ := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		return string(raw)
	}
	var steps stepList
	var whole any
	if err := json.Unmarshal([]byte(read("gate.json")), &steps); err != nil {
		return nil, fmt.Errorf("gate.json: %v", err)
	}
	_ = json.Unmarshal([]byte(read("gate.json")), &whole)
	var broken []string
	say := func(rule, format string, args ...any) { broken = append(broken, rule+" "+fmt.Sprintf(format, args...)) }

	// S1, S2: reads everywhere, never the whole repository; setup steps declare what they make.
	for _, c := range steps.Checks {
		if string(c.Standard) == "true" { // the machine's floor: the gate gives it the whole commit
			continue
		}
		if !namesWhatItReads(c.Reads) {
			say("S1", "check %s: 'reads' must name what it reads, and not the whole repository", c.ID)
		}
	}
	type command struct{ kind, cmd string }
	commands := map[string][]command{} // each workspace's compile, package and test commands, in order
	for _, ws := range steps.Workspaces {
		if !namesWhatItReads(ws.Reads) {
			say("S1", "workspace %s: 'reads' must name what it reads, and not the whole repository", ws.ID)
		}
		for _, raw := range ws.Setup {
			s := stepOf(raw)
			if !namesWhatItReads(s.Reads) {
				say("S2", "workspace %s: setup step %q declares no 'reads' of its own", ws.ID, s.Cmd)
			}
			if len(s.Outputs) == 0 {
				say("S2", "workspace %s: setup step %q declares no 'outputs'", ws.ID, s.Cmd)
			}
		}
		// S4: every compile is --release --locked.
		for _, stage := range []struct {
			kind  string
			steps []json.RawMessage
		}{{"b", ws.B}, {"build", ws.Build}, {"package", ws.Package}, {"tests", ws.Tests}} {
			for _, raw := range stage.steps {
				cmd := stepOf(raw).Cmd
				commands[ws.ID] = append(commands[ws.ID], command{stage.kind, cmd})
				if compiles.MatchString(cmd) && !(strings.Contains(cmd, "--release") && strings.Contains(cmd, "--locked")) {
					say("S4", "workspace %s: %q must be --release --locked", ws.ID, cmd)
				}
			}
		}
	}

	// The workspaces' Cargo.toml and Cargo.lock: in the workspace's folder or one below (S3).
	manifests := map[string]string{}
	for _, ws := range steps.Workspaces {
		base, locked := strings.Trim(ws.Dir, "/"), false
		atRoot := base == "" || base == "."
		for _, rel := range sorted(files) {
			inner := rel
			if !atRoot {
				if !strings.HasPrefix(rel, base+"/") {
					continue
				}
				inner = rel[len(base)+1:]
			}
			if strings.Count(inner, "/") > 1 {
				continue
			}
			if strings.HasSuffix(inner, "Cargo.toml") && strings.Contains(read(rel), "[workspace]") {
				manifests[rel] = read(rel)
			}
			locked = locked || strings.HasSuffix(inner, "Cargo.lock")
		}
		if !locked {
			say("R1", "workspace %s: no Cargo.lock committed in its folder", ws.ID)
		}
	}

	// P1, P5: one release profile everywhere, and no other profile.
	manifestNames := map[string]bool{}
	for rel := range manifests {
		manifestNames[rel] = true
	}
	for _, rel := range sorted(manifestNames) {
		tables := profiles(manifests[rel])
		names := map[string]bool{}
		for name := range tables {
			names[name] = true
		}
		for _, name := range sorted(names) {
			var own []string
			for _, line := range tables[name] {
				if !defaults[line] {
					own = append(own, line)
				}
			}
			if name != "release" && !strings.HasPrefix(name, "release.package") {
				say("P5", "%s: [profile.%s] is not allowed: release only (D7)", rel, name)
			} else if len(own) > 0 {
				say("P1", "%s: [profile.%s] sets %s; the standard is Cargo's default release profile", rel, name, strings.Join(own, ", "))
			}
		}
	}

	// P3: no registry vendored inside the repository.
	isCargoConfig := func(rel string) bool {
		return strings.HasSuffix(rel, ".cargo/config.toml") || strings.HasSuffix(rel, ".cargo/config")
	}
	for _, rel := range sorted(files) {
		if !isCargoConfig(rel) {
			continue
		}
		for _, m := range vendoredDir.FindAllStringSubmatch(read(rel), -1) {
			// a path in Cargo's config is taken from the folder that holds .cargo
			where := filepath.Clean(filepath.FromSlash(m[1]))
			if !filepath.IsAbs(where) {
				where = filepath.Join(repo, filepath.Dir(filepath.Dir(filepath.FromSlash(rel))), where)
			}
			if where == repo || strings.HasPrefix(where, repo+string(filepath.Separator)) {
				say("P3", "%s: dependencies are vendored inside the repository (%s)", rel, m[1])
			}
		}
	}

	// P2: the toolchain is pinned.
	pinned := false
	for rel := range files {
		pinned = pinned || strings.HasSuffix(rel, "rust-toolchain.toml") || strings.HasSuffix(rel, "rust-toolchain")
	}
	if !pinned {
		say("P2", "no rust-toolchain.toml committed")
	}

	// S7: nothing is compiled twice. `cargo check` beside clippy or a build type-checks every crate again and
	// shares nothing with either; the same command in two stages runs twice.
	for _, ws := range steps.Workspaces {
		checks, others := false, false
		for _, c := range commands[ws.ID] {
			checks = checks || cargoCheck.MatchString(c.cmd)
			others = others || clippyOrMake.MatchString(c.cmd)
		}
		if checks && others {
			say("S7", "workspace %s: `cargo check` runs beside clippy or a build, which check the same crates again", ws.ID)
		}
		for _, c := range commands[ws.ID] {
			if ws.OnePass && cargoClippy.MatchString(c.cmd) {
				say("S7", "workspace %s: 'one_pass' lints while it compiles, and %q lints the same crates again", ws.ID, c.cmd)
			}
		}
		seen := map[string]string{}
		for _, c := range commands[ws.ID] {
			plain := strings.Join(strings.Fields(c.cmd), " ")
			if first, again := seen[plain]; again && first != c.kind && compiles.MatchString(c.cmd) {
				say("S7", "workspace %s: %q runs in %s and again in %s", ws.ID, c.cmd, first, c.kind)
			}
			if _, again := seen[plain]; !again {
				seen[plain] = c.kind
			}
		}
	}

	// W1: the gate owns the compiler wrapper. No sccache or other wrapper in the step list, Cargo's config or a
	// workflow.
	if again, _ := json.Marshal(whole); wrapper.Match(again) {
		say("W1", "gate.json names a compiler wrapper or sccache: the gate's own stand-in is the only wrapper")
	}
	isWorkflow := func(rel string) bool {
		return strings.HasPrefix(rel, ".github/workflows/") && (strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml"))
	}
	for _, rel := range sorted(files) {
		if (isCargoConfig(rel) || isWorkflow(rel)) && wrapper.MatchString(read(rel)) {
			say("W1", "%s names a compiler wrapper or sccache", rel)
		}
	}

	// C1: the workflow the third command starts is started by nothing else, and takes what the gate sends.
	var ci struct {
		Workflow string `json:"workflow"`
	}
	if len(steps.CI) > 0 && steps.CI[0] == '{' && json.Unmarshal(steps.CI, &ci) == nil {
		rel := ".github/workflows/" + ci.Workflow
		if !files[rel] {
			say("C1", "gate.json names the workflow %s, and %s is not committed", ci.Workflow, rel)
		} else {
			on, inputs := triggers(read(rel))
			if len(on) != 1 || !on["workflow_dispatch"] {
				delete(on, "workflow_dispatch")
				others := strings.Join(sorted(on), ", ")
				if others == "" {
					others = "nothing"
				}
				say("C1", "%s is started by %s: the gate's `--to ci` is the only thing that starts CI", rel, others)
			}
			var missing []string
			for _, input := range ciInputs {
				if !inputs[input] {
					missing = append(missing, input)
				}
			}
			if len(missing) > 0 {
				say("C1", "%s does not take the inputs the gate sends: %s", rel, strings.Join(missing, ", "))
			}
		}
	}

	// B1: no build script watches the commit or reads it.
	for _, rel := range sorted(files) {
		if strings.HasSuffix(rel, "build.rs") && watchesGit.MatchString(read(rel)) {
			say("B1", "%s watches or reads the commit", rel)
		}
	}
	return broken, nil
}

func main() {
	repo := "."
	if len(os.Args) > 1 {
		repo = os.Args[1]
	}
	broken, err := check(repo)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gate-standard:", err)
		os.Exit(2)
	}
	for _, line := range broken {
		fmt.Println(line)
	}
	if len(broken) > 0 {
		fmt.Printf("app standard: %d rule(s) broken\n", len(broken))
		os.Exit(1)
	}
	fmt.Println("app standard: met")
}
