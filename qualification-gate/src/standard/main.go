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
	"gate/internal/discover"

	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	compiles     = regexp.MustCompile(`\bcargo\s+(build|test|clippy|check|doc|rustc)\b`)
	cargoMeta    = regexp.MustCompile(`(?i)\bcargo(\.exe)?\s+(\+\S+\s+)?metadata\b`)
	cargoCheck   = regexp.MustCompile(`\bcargo\s+check\b`)
	clippyOrMake = regexp.MustCompile(`\bcargo\s+(clippy|build)\b`)
	cargoClippy  = regexp.MustCompile(`\bcargo\s+clippy\b`)
	profileTable = regexp.MustCompile(`^\[\s*profile\s*(?:\.\s*([^\]]+?)\s*)?\]\s*(?:#.*)?$`)
	wrapper      = regexp.MustCompile(`(?i)sccache|RUSTC_WRAPPER|rustc-wrapper|RUSTC_WORKSPACE_WRAPPER`)
	vendoredDir  = regexp.MustCompile(`directory\s*=\s*"([^"]+)"`)
	watchesGit   = regexp.MustCompile(`rerun-if-changed=[^"\n]*\.git\b|\bgit\b["',\s]+["']?(rev-parse|describe|log)|GATE_COMMIT|Command::new\(\s*"git"`)
	triggerWords = regexp.MustCompile(`[a-z_]+`)
	// Settings that only say what Cargo's release profile already is: they change nothing.
	defaults = map[string]bool{`panic = "unwind"`: true, "opt-level = 3": true, "lto = false": true, "codegen-units = 16": true,
		"debug = false": true, "debug = 0": true, "incremental = false": true, "overflow-checks = false": true, "debug-assertions = false": true}
	ciInputs = []string{"expected_sha", "expected_tree", "request_id"}
	// P1, the owner's Option B (11 December): the release profile's one setting of its own.
	releaseTable = `strip = "symbols"`
	// P2: the one toolchain every app pins, with the components its checks run.
	toolchain   = "1.100.1"
	channel     = regexp.MustCompile(`(?m)^\s*channel\s*=\s*"([^"]*)"`)
	components  = regexp.MustCompile(`(?ms)^\s*components\s*=\s*\[([^\]]*)\]`)
	configFlags = regexp.MustCompile(`(?m)^\s*(rustflags|rustdocflags)\s*=|^\s*\[profile[.\]]`)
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

// isFixturePath reports paths inside testdata/fixture/vendor folders that the gate never builds (matching discover.go).
func isFixturePath(rel string) bool {
	for _, part := range strings.Split(path.Clean(rel), "/") {
		switch part {
		case "testdata", "fixtures", "probes", "third_party", "vendor", "dogfood":
			return true
		}
	}
	return false
}

// sorted returns the sorted keys of a set.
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
	found, name, bare := map[string][]string{}, "", false
	table := func(n string) {
		if _, again := found[n]; !again { // a table written twice is one table, as Cargo reads it
			found[n] = []string{}
		}
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			name, bare = "", false
			if m := profileTable.FindStringSubmatch(line); m != nil {
				// a bare [profile] holds its profiles as dotted keys (dev.opt-level = 1)
				if bare = m[1] == ""; !bare {
					name = strings.ReplaceAll(m[1], " ", "")
					table(name)
				}
			}
		} else if line != "" && !strings.HasPrefix(line, "#") {
			if bare {
				key, value, _ := strings.Cut(line, "=")
				if sub, rest, dotted := strings.Cut(strings.TrimSpace(key), "."); dotted {
					sub = strings.Trim(strings.TrimSpace(sub), `"'`)
					table(sub)
					found[sub] = append(found[sub], strings.Join(strings.Fields(strings.TrimSpace(rest)+" = "+strings.TrimSpace(value)), " "))
				}
			} else if name != "" {
				found[name] = append(found[name], strings.Join(strings.Fields(line), " "))
			}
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
		case inside && depth == 2:
			if trigger, _, ok := strings.Cut(line, ":"); ok {
				on[strings.Trim(trigger, `'" `)] = true
			}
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
		Cmd      string          `json:"cmd"`
		Standard json.RawMessage `json:"standard"`
		Reads    []string        `json:"reads"`
	} `json:"checks"`
	Workspaces []struct {
		ID      string            `json:"id"`
		Systems []string          `json:"systems"`
		Kind    string            `json:"kind"`
		OnePass bool              `json:"one_pass"`
		Dir     string            `json:"dir"`
		Reads   []string          `json:"reads"`
		Setup   []json.RawMessage `json:"setup"`
		B       []json.RawMessage `json:"b"`
		Build   []json.RawMessage `json:"build"`
		Package []json.RawMessage `json:"package"`
		// Tests named as an empty list are compiled here and run elsewhere: an end-to-end harness that needs the
		// installed app (C6). Left out, they are missing.
		Tests *[]json.RawMessage `json:"tests"`
	} `json:"workspaces"`
	CI  json.RawMessage `json:"ci"`
	Env []string        `json:"env"`
}

func testsOf(tests *[]json.RawMessage) []json.RawMessage {
	if tests == nil {
		return nil
	}
	return *tests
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
	read := func(rel string) string {
		raw, _ := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		return string(raw)
	}
	// OD-03: with .gate.toml, or with no gate.json, the step list is what the gate itself makes from the manifests.
	name, text := "gate.json", ""
	if !files["gate.json"] || files[".gate.toml"] {
		plan, source, found, err := discover.Discover(files, read)
		if err != nil {
			return nil, err
		}
		if !found {
			return []string{"S0 no gate.json in the commit"}, nil
		}
		name, text = source, plan
	} else {
		text = read("gate.json")
	}
	var steps stepList
	var whole any
	if err := json.Unmarshal([]byte(text), &steps); err != nil {
		return nil, fmt.Errorf("%s: %v", name, err)
	}
	_ = json.Unmarshal([]byte(text), &whole)
	var broken []string
	said := map[string]bool{}
	say := func(rule, format string, args ...any) {
		if line := rule + " " + fmt.Sprintf(format, args...); !said[line] {
			said[line] = true
			broken = append(broken, line)
		}
	}

	// S1, S2: reads everywhere, never the whole repository; setup steps declare what they make.
	for _, c := range steps.Checks {
		if string(c.Standard) == "true" { // the machine's floor: the gate gives it the whole commit
			continue
		}
		// R1: both the app generator and qualification examples name lock checks.
		// Unrelated metadata discovery and clippy --no-deps remain valid.
		if strings.HasPrefix(c.ID, "lock-") || strings.HasSuffix(c.ID, "-lock") || c.ID == "lock" {
			cmd := strings.NewReplacer("\"", "", "'", "").Replace(c.Cmd)
			words := strings.Fields(cmd)
			frozen := slices.Contains(words, "--frozen") || slices.Contains(words, "--locked") && slices.Contains(words, "--offline")
			// A named lock check must stand alone. Flags on a second command cannot validate the first.
			if cargoMeta.MatchString(cmd) && (strings.ContainsAny(cmd, "&|;\r\n") || strings.Contains(cmd, "--no-deps") || !frozen) {
				say("R1", "check %s: resolve dependencies with cargo metadata --locked --offline --format-version 1", c.ID)
			}
		}
		if !namesWhatItReads(c.Reads) {
			say("S1", "check %s: 'reads' must name what it reads, and not the whole repository", c.ID)
		}
	}
	type command struct{ kind, cmd string }
	commands := map[string][]command{} // each workspace's compile, package and test commands, in order
	for _, ws := range steps.Workspaces {
		if ws.Kind == "go" && appliesTo(ws.Systems) {
			tests, bad := workspaceSteps(testsOf(ws.Tests))
			if bad == nil {
				bad = goTestOutcome(tests)
			}
			if bad != nil {
				say("S5", "workspace %s: %s", ws.ID, bad.Detail)
			}
		}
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
		}{{"b", ws.B}, {"build", ws.Build}, {"package", ws.Package}, {"tests", testsOf(ws.Tests)}} {
			for _, raw := range stage.steps {
				cmd := stepOf(raw).Cmd
				commands[ws.ID] = append(commands[ws.ID], command{stage.kind, cmd})
				if stage.kind == "b" || stage.kind == "build" {
					if effect := buildEffect(cmd, ws.Dir, files, read); effect != "" {
						say("B3", "workspace %s: production action %q cannot run in a build", ws.ID, effect)
					}
				}
				if compiles.MatchString(cmd) && !(strings.Contains(cmd, "--release") && strings.Contains(cmd, "--locked")) {
					say("S4", "workspace %s: %q must be --release --locked", ws.ID, cmd)
				}
				// P4: --all-features turns on every optional dependency, including those no other workspace asks
				// for, and the crates they share are built twice (Pulse #16, 11 December). Name the features.
				if compiles.MatchString(cmd) && strings.Contains(cmd, "--all-features") {
					say("P4", "workspace %s: %q compiles with --all-features; name the features it needs", ws.ID, cmd)
				}
			}
		}
	}

	// The workspaces' Cargo.toml and Cargo.lock: in the workspace's folder or one below (S3).
	manifests := map[string]string{}
	for _, ws := range steps.Workspaces {
		if ws.Kind == "node" || ws.Kind == "go" {
			continue
		}
		base, locked, cargo := strings.Trim(ws.Dir, "/"), false, false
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
			// a Cargo root: the manifest at the workspace's folder, or, with none there, a workspace's manifest one
			// below (a Tauri app's src-tauri); another root below one at the folder is not this workspace's
			if inner == "Cargo.toml" || path.Base(inner) == "Cargo.toml" && strings.Contains(read(rel), "[workspace]") &&
				!files[strings.TrimPrefix(path.Join(base, "Cargo.toml"), "./")] {
				manifests[rel] = read(rel)
			}
			cargo = cargo || strings.HasSuffix(inner, "Cargo.toml")
			locked = locked || strings.HasSuffix(inner, "Cargo.lock")
		}
		if cargo && !locked { // a workspace of another language has no Cargo.lock (G4)
			say("R1", "workspace %s: no Cargo.lock committed in its folder", ws.ID)
		}
	}

	// P1, P5: one release profile everywhere, and no other profile, in the Cargo roots the step list's workspaces
	// compile: Cargo reads a profile there only. A manifest the gate never builds (a fixture, a spike) is not held
	// to it (11 December: RightKit's 230 consumer fixtures were).
	manifestNames, rust := map[string]bool{}, len(manifests) > 0
	for rel := range manifests {
		manifestNames[rel] = true
	}
	for rel := range files {
		if isFixturePath(rel) {
			continue
		}
		rust = rust || path.Base(rel) == "Cargo.toml"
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
				if !defaults[line] && !(name == "release" && line == releaseTable) {
					own = append(own, line)
				}
			}
			if name != "release" && !strings.HasPrefix(name, "release.package") {
				say("P5", "%s: [profile.%s] is not allowed: release only (D7)", rel, name)
			} else if len(own) > 0 {
				say("P1", "%s: [profile.%s] sets %s; the standard is `[profile.release]` with %s and nothing else", rel, name, strings.Join(own, ", "), releaseTable)
			}
		}
		// The owner, 11 December (Option B): every workspace's Cargo root has the table, so every build folder on
		// the machine compiles the same units and shares them.
		if !slices.Contains(tables["release"], releaseTable) {
			say("P1", "%s has no `[profile.release]` with %s: every workspace of every app has it", rel, releaseTable)
		}
	}

	// P3: no registry vendored inside the repository.
	isCargoConfig := func(rel string) bool {
		return strings.HasSuffix(rel, ".cargo/config.toml") || strings.HasSuffix(rel, ".cargo/config")
	}
	for _, rel := range sorted(files) {
		if isFixturePath(rel) || !isCargoConfig(rel) {
			continue
		}
		if configFlags.MatchString(read(rel)) {
			say("P6", "%s sets compiler flags or a profile: what is compiled is the release profile and nothing else", rel)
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

	// P2: the toolchain is pinned, to the one every app uses, with rustfmt and clippy; a repository with no Rust
	// in it pins none (G4).
	pinned := false
	for _, rel := range sorted(files) {
		if isFixturePath(rel) {
			continue
		}
		switch path.Base(rel) {
		case "rust-toolchain":
			pinned = true
			say("P2", "%s: the pin is rust-toolchain.toml, which names the components too", rel)
		case "rust-toolchain.toml":
			pinned = true
			text, said := read(rel), ""
			if m := channel.FindStringSubmatch(text); m != nil {
				said = m[1]
			}
			if said != toolchain {
				say("P2", "%s pins %q: every app pins %s", rel, said, toolchain)
			}
			listed := ""
			if m := components.FindStringSubmatch(text); m != nil {
				listed = m[1]
			}
			for _, need := range []string{"rustfmt", "clippy"} {
				if !strings.Contains(listed, `"`+need+`"`) {
					say("P2", "%s does not list the component %s", rel, need)
				}
			}
		}
	}
	if rust && !pinned {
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
		Ref      string `json:"ref"`
	}
	if len(steps.CI) > 0 && steps.CI[0] == '{' && json.Unmarshal(steps.CI, &ci) == nil {
		rel := ".github/workflows/" + ci.Workflow
		if !files[rel] {
			say("C1", "gate.json names the workflow %s, and %s is not committed", ci.Workflow, rel)
		} else {
			workflow := read(rel)
			on, inputs := triggers(workflow)
			if on["push"] && interimMainPush(rel, ci.Ref, reviewedHash(workflow), files, read) {
				delete(on, "push")
			}
			if len(on) != 1 || !on["workflow_dispatch"] {
				delete(on, "workflow_dispatch")
				others := strings.Join(sorted(on), ", ")
				if others == "" {
					others = "nothing"
				}
				say("C1", "%s is started by %s: only explicit gate requests (--to ci or --to ci-only) may start CI", rel, others)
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

	// C2: no other workflow compiles the app on a trigger of its own: every compile goes through the gate (G4).
	for _, rel := range sorted(files) {
		if !isWorkflow(rel) || rel == ".github/workflows/"+ci.Workflow || !compiles.MatchString(read(rel)) {
			continue
		}
		on, _ := triggers(read(rel))
		delete(on, "workflow_dispatch")
		delete(on, "workflow_call")
		if len(on) > 0 {
			say("C2", "%s compiles and is started by %s: compiles go through the gate", rel, strings.Join(sorted(on), ", "))
		}
	}

	// S1, S3, S5, S6, B2, R3: what each workspace's build reads, against what its steps say (inputs.go).
	inputs(steps, files, read, say)

	// B1: no build script watches the commit or reads it.
	for _, rel := range sorted(files) {
		if path.Base(rel) == "build.rs" && watchesGit.MatchString(read(rel)) { // not refresh_matches_build.rs (C3)
			if !reviewedHostIdentity(rel, reviewedHash(read(rel)), files, read) {
				say("B1", "%s watches or reads the commit", rel)
			}
		}
	}
	return broken, nil
}

func main() {
	if len(os.Args) > 2 {
		os.Exit(planCLI(os.Args[1:]))
	}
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
