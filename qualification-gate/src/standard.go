// The app standard's repository rules, without compiling: `gate standard [repo]`, and the `standard` preflight row,
// which the gate runs in-process over the commit. It reads committed files only and names each rule broken.
package main

import (
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gate/internal/discover"
)

var (
	stdCargoMeta = regexp.MustCompile(`(?i)\bcargo(\.exe)?\s+(\+\S+\s+)?metadata\b`)
	stdProfile   = regexp.MustCompile(`^\[\s*profile\s*(?:\.\s*([^\]]+?)\s*)?\]\s*(?:#.*)?$`)
	stdWrapper   = regexp.MustCompile(`(?i)sccache|RUSTC_WRAPPER|rustc-wrapper|RUSTC_WORKSPACE_WRAPPER`)
	stdVendored  = regexp.MustCompile(`directory\s*=\s*"([^"]+)"`)
	stdGit       = regexp.MustCompile(`rerun-if-changed=[^"\n]*\.git\b|\bgit\b["',\s]+["']?(rev-parse|describe|log)|GATE_COMMIT|Command::new\(\s*"git"`)
	stdChannel   = regexp.MustCompile(`(?m)^\s*channel\s*=\s*"([^"]*)"`)
	stdParts     = regexp.MustCompile(`(?ms)^\s*components\s*=\s*\[([^\]]*)\]`)
	stdFlags     = regexp.MustCompile(`(?m)^\s*(rustflags|rustdocflags)\s*=|^\s*\[profile[.\]]`)
	stdRerun     = regexp.MustCompile(`cargo::?rerun-if-changed=([^"{}\s)]+|\{[A-Za-z_][A-Za-z0-9_]*\})`)
	stdConst     = regexp.MustCompile(`\bconst\s+([A-Za-z_][A-Za-z0-9_]*)\s*:\s*&(?:'static\s+)?str\s*=\s*"([^"]+)"`)
	stdFetches   = regexp.MustCompile(`\b(?:reqwest|ureq|attohttpc|curl|hyper)::|Command::new\(\s*"(?:curl|wget)(?:\.exe)?"`)
	stdWrites    = regexp.MustCompile(`\bfs::(?:write|copy|create_dir_all|rename)\b|\bFile::create\b|\bOpenOptions\b`)
	stdTarget    = regexp.MustCompile(`\btarget[/\\]+release\b`)
	// R4: an OS signing, notarization or installer builder run directly; @rightkit/release owns them.
	stdBespoke = regexp.MustCompile(`(?i)\bsigntool(\.exe)?\b|\bAzure\.CodeSigning\b|\bxcrun\s+notarytool\b|\bmakensis(\.exe)?\b|\bhdiutil\s+create\b|"signCommand"`)
	// R5: an app declares no package step and no right-release step; discovery derives the unsigned app build and the journeys build.
	stdOwnedStep  = regexp.MustCompile(`\bright-release(?:\.mjs)?(?:["'\s]|$)|\bjourneys-build\b`)
	stdNotScripts = regexp.MustCompile(`(^|/)docs/|\.test\.[a-z]+$|_test\.[a-z]+$|(^|/)tests?/`)
	// Settings that only say what Cargo's release profile already is: they change nothing.
	stdDefaults = map[string]bool{`panic = "unwind"`: true, "opt-level = 3": true, "lto = false": true, "codegen-units = 16": true,
		"debug = false": true, "debug = 0": true, "incremental = false": true, "overflow-checks = false": true, "debug-assertions = false": true}
	stdScripted = map[string]bool{".sh": true, ".bash": true, ".ps1": true, ".psm1": true, ".cmd": true, ".bat": true,
		".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".py": true, ".rs": true, ".yml": true, ".yaml": true, ".json": true}
)

// ownedStep names a package key or a right-release command in a parsed .gate.toml; file lists are not commands.
func ownedStep(node any) string {
	if text, ok := node.(string); ok {
		return strings.TrimSpace(stdOwnedStep.FindString(text))
	}
	list, _ := node.([]any)
	if table, ok := node.(map[string]any); ok {
		for k, item := range table {
			if k == "package" || k == "extra_package" {
				return k
			} else if k != "reads" && k != "extra_reads" && k != "exclude" {
				list = append(list, item)
			}
		}
	}
	for _, item := range list {
		if found := ownedStep(item); found != "" {
			return found
		}
	}
	return ""
}

// standardRulesID is in the row's cache key: raise it when a rule changes what passes.
const standardRulesID = "gate-standard/5"

// stdReviewedScript is the one build script allowed to run git: RightKit's crates/rightkit-context-runtime/build.rs, by its reviewed bytes.
const stdReviewedScript = "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71"

const (
	stdRelease   = `strip = "symbols"` // P1: the release profile's one setting of its own
	stdToolchain = "1.100.1"           // P2: the one toolchain every app pins
)

// isFixturePath reports paths inside testdata/fixture/vendor folders that the gate never builds (as discover.go).
func isFixturePath(rel string) bool {
	for _, part := range strings.Split(path.Clean(rel), "/") {
		switch part {
		case "testdata", "fixtures", "probes", "third_party", "vendor", "dogfood":
			return true
		}
	}
	return false
}

func stdSorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// stdPlain is a TOML text with each line spelled one way: 'a' as "a", one space each side of the first =, and no comment behind it.
func stdPlain(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for n, line := range lines {
		if strings.Contains(line, `'''`) || strings.Contains(line, `"""`) {
			continue
		}
		var out strings.Builder
		quote, assigned := rune(0), false
		for _, c := range line {
			if quote == 0 && c == '#' {
				break
			} else if quote == 0 && (c == '"' || c == '\'') {
				quote = c
			} else if c == quote {
				quote = 0
			}
			switch {
			case c == '\'' && (quote == c || quote == 0) && !strings.ContainsAny(line, `"\`):
				out.WriteByte('"')
			case c == '=' && quote == 0 && !assigned:
				assigned = true
				out.WriteString(" = ")
			default:
				out.WriteRune(c)
			}
		}
		lines[n] = strings.TrimRight(out.String(), " \t")
		if assigned {
			key, value, _ := strings.Cut(lines[n], " = ")
			lines[n] = strings.TrimRight(key, " \t") + " = " + strings.TrimSpace(value)
		}
	}
	return strings.Join(lines, "\n")
}

// stdProfiles is the lines of every [profile.*] table of a Cargo.toml, by the table's name.
func stdProfiles(text string) map[string][]string {
	found, name, bare := map[string][]string{}, "", false
	table := func(n string) {
		if _, again := found[n]; !again {
			found[n] = []string{}
		}
	}
	for _, line := range strings.Split(stdPlain(text), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			name, bare = "", false
			if m := stdProfile.FindStringSubmatch(line); m != nil {
				if bare = m[1] == ""; !bare { // a bare [profile] holds its profiles as dotted keys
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
	return found
}

// stdHashComments are the kinds of file where # opens a comment (shell, Python, PowerShell, YAML); in other kinds a # line is code (P161).
var stdHashComments = map[string]bool{".sh": true, ".bash": true, ".py": true, ".ps1": true, ".psm1": true, ".yml": true, ".yaml": true}

// stdCode says whether a line of code, not a comment, matches in the file rel: a comment or a detector's message is no lookup.
func stdCode(rel, text string, re *regexp.Regexp) bool {
	ext := path.Ext(rel)
	batch := ext == ".cmd" || ext == ".bat"
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		code := strings.TrimSpace(line)
		for inBlock || strings.HasPrefix(code, "/*") {
			if !inBlock {
				code = code[2:]
			}
			_, rest, closed := strings.Cut(code, "*/")
			inBlock = !closed
			code = strings.TrimSpace(rest)
			if !closed {
				break
			}
		}
		if inBlock || strings.HasPrefix(code, "//") || stdHashComments[ext] && strings.HasPrefix(code, "#") || strings.HasPrefix(code, "::") || batch && strings.HasPrefix(strings.ToLower(code), "rem ") {
			continue
		}
		for _, name := range []string{"CARGO_TARGET_DIR", "GATE_TARGET_DIR"} {
			code = strings.ReplaceAll(code, "hardcodes target/release instead of reading "+name, "")
		}
		if re.MatchString(code) {
			return true
		}
	}
	return false
}

type stdSteps struct {
	Setup  []json.RawMessage // the repository's own setup steps
	Checks []struct {
		ID, Cmd string
	}
	Workspaces []struct {
		ID, Kind, Dir            string
		Setup, B, Build, Package []json.RawMessage
		Tests                    []json.RawMessage
	}
}

// stdStep reads a step written as a command, or as a table with the command and what it makes.
func stdStep(raw json.RawMessage) (cmd string, outputs []string) {
	if json.Unmarshal(raw, &cmd) == nil {
		return cmd, nil
	}
	var table struct {
		Cmd     string
		Outputs []string
	}
	_ = json.Unmarshal(raw, &table)
	return table.Cmd, table.Outputs
}

// standardRules holds the committed files (paths from the repository's root) to the standard; repo is where
// they are, for a path Cargo's configuration names.
func standardRules(repo string, files map[string]bool, read func(string) string) ([]string, error) {
	if files[retiredConfig] {
		return nil, fmt.Errorf("%s", retiredMessage)
	}
	name := ""
	plan, source, found, err := discover.Discover(files, read)
	if err != nil {
		return nil, err
	}
	text := plan
	if name = source; !found {
		text = "{}"
	}
	return standardRulesOnPlan(repo, files, read, name, text)
}

// standardRulesOnPlan holds the files to the standard, given the step list (JSON) they resolve to.
func standardRulesOnPlan(repo string, files map[string]bool, read func(string) string, name, text string) ([]string, error) {
	var steps stdSteps
	if err := json.Unmarshal([]byte(text), &steps); err != nil {
		return nil, fmt.Errorf("%s: %v", name, err)
	}
	var broken []string
	said := map[string]bool{}
	say := func(rule, format string, args ...any) {
		if line := rule + " " + fmt.Sprintf(format, args...); !said[line] {
			said[line] = true
			broken = append(broken, line)
		}
	}
	for _, raw := range steps.Setup { // P6 holds for the repository's setup steps as for the workspaces' (P122)
		cmd, _ := stdStep(raw)
		if why := cargoProblem(cmd, "setup"); why != "" {
			say("P6", "setup %q %s", cmd, why)
		}
		if why := goProblem(cmd); why != "" { // P127 (six, 26 December 2026): a setup step's Go command is held as a workspace's is
			say("P6", "setup %q %s", cmd, why)
		}
	}
	for _, c := range steps.Checks { // P127: a check's Go command is held to the rule a step's is (six, 26 December 2026)
		if why := goProblem(c.Cmd); why != "" {
			say("P6", "check %s %q %s", c.ID, c.Cmd, why)
		}
	}
	all := stdSorted(files)
	committed := func(p string) bool {
		p = strings.Trim(path.Clean(p), "/")
		return files[p] || slices.ContainsFunc(all, func(f string) bool { return strings.HasPrefix(f, p+"/") })
	}

	// R1: a lock check resolves the whole graph offline, and stands alone.
	for _, c := range steps.Checks {
		if strings.HasPrefix(c.ID, "lock-") || strings.HasSuffix(c.ID, "-lock") || c.ID == "lock" {
			cmd := strings.NewReplacer("\"", "", "'", "").Replace(c.Cmd)
			words := strings.Fields(cmd)
			frozen := slices.Contains(words, "--frozen") || slices.Contains(words, "--locked") && slices.Contains(words, "--offline")
			if stdCargoMeta.MatchString(cmd) && (strings.ContainsAny(cmd, "&|;\r\n") || strings.Contains(cmd, "--no-deps") || !frozen) {
				say("R1", "check %s: resolve dependencies with cargo metadata --locked --offline --format-version 1", c.ID)
			}
		}
	}
	manifests := map[string]string{} // the Cargo roots the step list's workspaces compile
	var made []string                // what setup steps make, from the repository's root
	for _, ws := range steps.Workspaces {
		base := strings.Trim(path.Clean("/"+ws.Dir), "/")
		for _, raw := range ws.Setup {
			_, outputs := stdStep(raw)
			for _, out := range outputs {
				made = append(made, path.Join(base, out))
			}
		}
		// P4: --all-features turns on every optional dependency, and the crates they share are built twice.
		for n, raw := range slices.Concat(ws.Tests, ws.B, ws.Build, ws.Package, ws.Setup) {
			cmd, _ := stdStep(raw)
			class := either(n < len(ws.Tests), "test", either(n < len(ws.Tests)+len(ws.B)+len(ws.Build)+len(ws.Package), "build", "setup"))
			if why := cargoProblem(cmd, class); why != "" { // P6: every Cargo command of every step
				say("P6", "workspace %s: %q %s", ws.ID, cmd, why)
			}
			if why := goProblem(cmd); why != "" { // P127: a Go step that clears the caches or sets Go's environment is P6 too
				say("P6", "workspace %s: %q %s", ws.ID, cmd, why)
			}
			if cmd, _ := stdStep(raw); stdCompiles(cmd) && strings.Contains(cmd, "--all-features") {
				say("P4", "workspace %s: %q compiles with --all-features; name the features it needs", ws.ID, cmd)
			}
		}
		if ws.Kind == "node" || ws.Kind == "go" {
			continue
		}
		locked, cargo := false, false
		for _, rel := range all {
			inner := rel
			if base != "" {
				if !strings.HasPrefix(rel, base+"/") {
					continue
				}
				inner = rel[len(base)+1:]
			}
			if strings.Count(inner, "/") > 1 {
				continue
			}
			// a Cargo root: the manifest at the workspace's folder, or, with none there, a workspace's manifest one below
			if inner == "Cargo.toml" || path.Base(inner) == "Cargo.toml" && strings.Contains(read(rel), "[workspace]") && !files[path.Join(base, "Cargo.toml")] {
				manifests[rel] = read(rel)
			}
			cargo = cargo || strings.HasSuffix(inner, "Cargo.toml")
			locked = locked || strings.HasSuffix(inner, "Cargo.lock")
		}
		if cargo && !locked {
			say("R1", "workspace %s: no Cargo.lock committed in its folder", ws.ID)
		}
	}

	// P1, P5: one release profile in every Cargo root the workspaces compile, and no other profile.
	for _, rel := range stdSorted(setOfKeys(manifests)) {
		tables := stdProfiles(manifests[rel])
		for _, name := range stdSorted(setOfKeys(tables)) {
			var own []string
			for _, line := range tables[name] {
				if !stdDefaults[line] && !(name == "release" && line == stdRelease) {
					own = append(own, line)
				}
			}
			sort.Strings(own)
			if name != "release" && !strings.HasPrefix(name, "release.package") {
				say("P5", "%s: [profile.%s] is not allowed: release only (D7)", rel, name)
			} else if len(own) > 0 {
				say("P1", "%s: [profile.%s] sets %s; the standard is `[profile.release]` with %s and nothing else", rel, name, strings.Join(own, ", "), stdRelease)
			}
		}
		if !slices.Contains(tables["release"], stdRelease) {
			say("P1", "%s has no `[profile.release]` with %s: every workspace of every app has it", rel, stdRelease)
		}
	}

	rust, pinned := len(manifests) > 0, false
	var locks, pending []string // #35: the lock files, and the manifests whose packages they may name
	for _, rel := range all {
		if isFixturePath(rel) {
			continue
		}
		body, base := "", path.Base(rel)
		isConfig := strings.HasSuffix(rel, ".cargo/config.toml") || strings.HasSuffix(rel, ".cargo/config")
		isWorkflow := strings.HasPrefix(rel, ".github/workflows/") && (strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml"))
		script := stdScripted[path.Ext(rel)] && !stdNotScripts.MatchString(rel)
		if !stdBinary[path.Ext(rel)] { // read for H2, which holds every text file to the secret scan (P075)
			body = read(rel)
		}
		switch {
		case isConfig:
			// P6, P3: no compiler flags or profile in Cargo's configuration, and no registry vendored in the repository.
			if stdFlags.MatchString(body) {
				say("P6", "%s sets compiler flags or a profile: what is compiled is the release profile and nothing else", rel)
			}
			if doc, err := discover.ParseTOML(body); err == nil { // P122: an alias runs a Cargo command the step list cannot see
				aliases, _ := doc["alias"].(map[string]any)
				for _, name := range stdSorted(setOfKeys(aliases)) {
					if verb := aliasVerb(aliases[name]); verb == "publish" || verb == "package" || cargoCompiles[verb] {
						say("P6", "%s: alias %s runs cargo %s: name the Cargo command in the step, where the gate can read it", rel, name, verb)
					}
				}
				// P77 (26 December 2026): the build folder, job count and compiler wrapper of [build], and CARGO_ or RUSTC_ variables of [env],
				// are the machine's to choose, so the commit cannot set them.
				build, _ := doc["build"].(map[string]any)
				for _, key := range stdSorted(setOfKeys(build)) {
					if stdBuildKeys[key] {
						say("P6", "%s: [build] %s is the machine's: the build folder, jobs and compiler wrapper are not the commit's to set", rel, key)
					}
				}
				env, _ := doc["env"].(map[string]any)
				for _, key := range stdSorted(setOfKeys(env)) {
					if upper := strings.ToUpper(key); strings.HasPrefix(upper, "CARGO_") || strings.HasPrefix(upper, "RUSTC_") {
						say("P6", "%s: [env] %s sets a Cargo or compiler variable the gate does not read: the commit does not choose the build", rel, key)
					}
				}
			}
			// P076 (GATE-CONTRACT-FINAL.md:40): a folder the repository's own .gate.toml allowlists as allow_vendor is not P3.
			vendorConf, _ := discover.ParseTOML(read(".gate.toml"))
			allowVendor := map[string]bool{}
			listed, _ := vendorConf["allow_vendor"].([]any)
			for _, v := range listed {
				allowVendor[path.Clean(fmt.Sprint(v))] = true
			}
			for _, m := range stdVendored.FindAllStringSubmatch(body, -1) {
				where := filepath.Clean(filepath.FromSlash(m[1])) // taken from the folder that holds .cargo
				if !filepath.IsAbs(where) {
					where = filepath.Join(repo, filepath.Dir(filepath.Dir(filepath.FromSlash(rel))), where)
				}
				folder, _ := filepath.Rel(repo, where)
				if allowVendor[filepath.ToSlash(folder)] {
					continue
				}
				if where == repo || strings.HasPrefix(where, repo+string(filepath.Separator)) {
					say("P3", "%s: dependencies are vendored inside the repository (%s)", rel, m[1])
				}
			}
		case base == "rust-toolchain":
			pinned = true
			say("P2", "%s: the pin is rust-toolchain.toml, which names the components too", rel)
		case base == "rust-toolchain.toml":
			// P2: the toolchain is pinned, to the one every app uses, with rustfmt and clippy.
			pinned = true
			channel, listed := "", ""
			if m := stdChannel.FindStringSubmatch(stdPlain(body)); m != nil {
				channel = m[1]
			}
			if channel != stdToolchain {
				say("P2", "%s pins %q: every app pins %s", rel, channel, stdToolchain)
			}
			if m := stdParts.FindStringSubmatch(stdPlain(body)); m != nil {
				listed = m[1]
			}
			for _, need := range []string{"rustfmt", "clippy"} {
				if !strings.Contains(listed, `"`+need+`"`) {
					say("P2", "%s does not list the component %s", rel, need)
				}
			}
		case base == "Cargo.toml":
			rust = true
			pending = append(pending, rel)
		case base == "Cargo.lock":
			locks = append(locks, rel)
		}
		// W1: no sccache or other compiler wrapper in Cargo's configuration or a workflow.
		if (isConfig || isWorkflow) && stdWrapper.MatchString(body) {
			say("W1", "%s names a compiler wrapper or sccache", rel)
		}
		// H1-H3 (26 December 2026; P075): Go is gofmt'd, no private key or token is committed, and an npm package runs no install script.
		if path.Ext(rel) == ".go" && !stdFormatted(body) {
			say("H1", "%s is not gofmt'd: run gofmt on it", rel)
		}
		if stdMayHoldSecret(body) && stdSecret.MatchString(body) {
			say("H2", "%s holds a private key or a token: keep secrets out of the commit", rel)
		}
		// R6 (26 December 2026; P162): a crate allows every warning only by a crate-level allow(warnings); a named lint is the crate's own choice.
		if path.Ext(rel) == ".rs" && strings.Contains(body, "warnings") && stdAllowAll.MatchString(body) {
			say("R6", "%s allows every warning for the whole crate: name the lints it allows", rel)
		}
		if base == "package.json" && stdInstalls(body) {
			say("H3", "%s runs an install script (preinstall, install or postinstall) on every install: the gate refuses it", rel)
		}
		if base == "build.rs" && sha256Hex([]byte(strings.ReplaceAll(body, "\r\n", "\n"))) != stdReviewedScript {
			stdBuildScript(rel, body, made, committed, say)
		}
		// R3: nothing names Cargo's own build folder: what a build made is elsewhere.
		data := path.Ext(rel) == ".json" && base != "package.json" && !strings.HasPrefix(base, "tauri")
		if script && !data && stdCode(rel, body, stdTarget) {
			say("R3", "%s names target/release: what a build made is found through CARGO_TARGET_DIR or the gate's outputs", rel)
		}
		// R4: signing, notarization and installers are @rightkit/release's; RightKit and the gate itself are their home.
		// Legion's three pre-0.6.104 signing scripts are grandfathered only until its direct-release migration (BUILD-PACKAGING-STANDARD §5).
		legionLegacySign := files["cmd/legion/main.go"] && (rel == ".github/workflows/go.yml" || rel == "scripts/ci/sign_macos.sh" || rel == "scripts/ci/sign_windows.ps1")
		swiftRightLegacySign := files["packages/SwiftRightBridge/guard/rightkit-pin.json"] && (rel == ".github/workflows/release-candidate.yml" || rel == "scripts/release/finalize.mjs" || strings.HasPrefix(rel, "qualification/") || strings.HasPrefix(rel, "factory/"))
		if script && !legionLegacySign && !swiftRightLegacySign && (path.Ext(rel) != ".json" || strings.HasPrefix(base, "tauri")) && path.Ext(rel) != ".rs" && !files["packages/release/release.mjs"] && !files["qualification-gate/src/main.go"] {
			if stdCode(rel, body, stdBespoke) {
				say("R4", "%s runs %s itself: signing, notarization and installers go through @rightkit/release", rel, stdBespoke.FindString(body))
			}
		}
	}
	if rust && !pinned {
		say("P2", "no rust-toolchain.toml committed")
	}
	if stdWrapper.MatchString(text) || stdWrapper.MatchString(read(".gate.toml")) {
		say("W1", "%s names a compiler wrapper or sccache", name)
	}
	conf, _ := discover.ParseTOML(read(".gate.toml"))
	// C1, C2 (26 December 2026; the rules of 0a17d4b, written against .gate.toml's [ci] and not the retired gate.json): the workflow [ci]
	// names is committed, starts on its workflow_dispatch alone and takes the inputs the gate sends; no other workflow compiles on a trigger of its own.
	ciRel := ""
	if ci, _ := conf["ci"].(map[string]any); ci != nil {
		wf, _ := ci["workflow"].(string)
		ciRel = ".github/workflows/" + wf
		if !files[ciRel] {
			say("C1", ".gate.toml names the workflow %s, and %s is not committed", wf, ciRel)
		} else {
			on, inputs := stdTriggers(read(ciRel))
			if started := strings.Join(stdSorted(on), ", "); len(on) != 1 || !on["workflow_dispatch"] {
				say("C1", "%s is started by %s: only the gate's workflow_dispatch may start CI", ciRel, either(started == "", "nothing", started))
			}
			var missing []string
			for _, input := range []string{"expected_sha", "expected_tree", "request_id"} {
				if !inputs[input] {
					missing = append(missing, input)
				}
			}
			if len(missing) > 0 {
				say("C1", "%s does not take the inputs the gate sends: %s", ciRel, strings.Join(missing, ", "))
			}
		}
	}
	for _, rel := range all {
		if !strings.HasPrefix(rel, ".github/workflows/") || rel == ciRel || !(strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml")) || !stdBuildsC(read(rel)) {
			continue
		}
		on, _ := stdTriggers(read(rel))
		delete(on, "workflow_dispatch")
		delete(on, "workflow_call")
		if len(on) > 0 {
			say("C2", "%s compiles and is started by %s: compiles go through the gate", rel, strings.Join(stdSorted(on), ", "))
		}
	}
	ready := false // R5 holds for an app on @rightkit/release 0.6.120 or later, which derives what it refuses
	for name := range files {
		ready = ready || slices.Contains([]string{"right-release.config.json", "right-release.config.mjs"}, path.Base(name)) && discover.RightKitReady(read, path.Dir(name))
	}
	if owned := ownedStep(conf); owned != "" && ready && !files["packages/release/release.mjs"] && !files["qualification-gate/src/main.go"] {
		say("R5", ".gate.toml names %q: the gate derives the unsigned app build from right-release.config and the journeys build from journeys.toml; an app declares no package step; delete it", owned)
	}
	// R1 (rustright#35): a local package left in a lock file after its manifest was removed. The commit's packages are its manifests outside fixture folders and every crate
	// those reach by path (a patched crate in vendor/). A path that leaves the repository names packages the commit cannot show, so nothing is said then.
	names, outside, seen := map[string]bool{}, false, map[string]bool{}
	for i := 0; i < len(pending); i++ {
		if rel := pending[i]; !seen[rel] {
			seen[rel] = true
			name, leaves, reached, err := stdManifest(read(rel), path.Dir(rel), files)
			if err != nil { // named, and the orphan check goes on for the other packages (P232)
				say("R1", "%s cannot be read as TOML (%v): the orphan check of Cargo.lock goes on for the other packages", rel, err)
			}
			names[name], outside = true, outside || leaves
			pending = append(pending, reached...)
		}
	}
	for _, lock := range locks {
		for _, block := range strings.Split(read(lock), "[[package]]")[1:] {
			if m := stdLockName.FindStringSubmatch(block); !outside && m != nil && !strings.Contains(block, "\nsource = ") && !names[m[1]] {
				say("R1", "%s: orphaned local package %s remains in Cargo.lock after its Cargo.toml was removed; refresh Cargo.lock", lock, m[1])
			}
		}
	}
	return broken, nil
}

var stdLockName = regexp.MustCompile(`(?m)^name = "([^"]+)"`)

var (
	// stdBinary are the files whose bytes are no text to read: an image, a font, an archive or a compiled file.
	stdBinary = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".ico": true, ".icns": true, ".woff": true, ".woff2": true,
		".ttf": true, ".otf": true, ".zip": true, ".gz": true, ".tar": true, ".wasm": true, ".dll": true, ".exe": true, ".so": true, ".dylib": true,
		".a": true, ".rlib": true, ".pdf": true, ".mp4": true, ".mov": true, ".bin": true}
	// stdAllowAll is a crate-level allow that names the group of every warning.
	stdAllowAll = regexp.MustCompile(`#!\s*\[[^\]]*\ballow\s*\(\s*(?:[^)]*,\s*)?warnings\s*[,)]`) // bare, spaced, or under cfg_attr (attack 21, 26 December 2026)
	// stdSecret is a private key with a key's body (64 base64 characters or more: a placeholder or a test's stand-in is none), an AWS
	// access key id or a GitHub token, as the text names them.
	stdSecret = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----\s*(?:[A-Za-z0-9+/=]\s*){64,}|\bAKIA[0-9A-Z]{16}\b|\bgh[pousr]_[A-Za-z0-9]{36,}\b`)
)

// stdBuildKeys are the keys of Cargo's [build] table that choose the machine's build folder, job count or workspace compiler wrapper (P77).
// rustc-wrapper is W1's, which already names it.
var stdBuildKeys = map[string]bool{"target-dir": true, "build-dir": true, "jobs": true, "rustc-workspace-wrapper": true}

// stdMayHoldSecret is the quick look before stdSecret, which is slow and would read every file of the commit: planning must stay short (P009).
func stdMayHoldSecret(text string) bool {
	for _, word := range []string{"PRIVATE KEY", "AKIA", "ghp_", "gho_", "ghu_", "ghs_", "ghr_"} {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// stdFormatted is whether a Go file is what gofmt makes of it; a file gofmt cannot read is not formatted.
func stdFormatted(text string) bool {
	src := strings.ReplaceAll(text, "\r\n", "\n")
	out, err := format.Source([]byte(src))
	return err == nil && string(out) == src
}

// stdCompileVerbs are the Cargo verbs that compile (C2, P4).
var stdCompileVerbs = setOf(strings.Fields("build test clippy check doc rustc"))

// stdCompiles is whether a text runs a Cargo verb that compiles. Each Cargo command is read as the step rules read it (cargoRuns),
// so a flag, a +toolchain or a --config value before the verb does not hide it (A20-1).
func stdCompiles(text string) bool {
	for _, run := range cargoRuns(shellRead(text)) {
		if stdCompileVerbs[run.verb] {
			return true
		}
	}
	return false
}

// stdOtherCompile is a non-Cargo compiler or test run: Go's build, test or vet, Swift's build or test, Xcode, Gradle and CMake.
var stdOtherCompile = regexp.MustCompile(`(?:^|[\s;&|(/\\])(?:go\s+(?:build|test|vet)|swift\s+(?:build|test)|xcodebuild|gradlew|cmake\s+--build)\b`)

// stdBuildsC is whether a text compiles product code by any toolchain (C2 holds "no other workflow compiles product code", GATE-CONTRACT-FINAL.md:46).
// pnpm and npm scripts are not read: what they run is not in the text. A comment is not read: it names a compile without running one.
func stdBuildsC(text string) bool {
	text = stdCommandsC(text)
	return stdCompiles(text) || stdOtherCompile.MatchString(shellRead(text))
}

// stdCommandsC is a workflow's text without its comment lines and the comments after a command (six, 26 December 2026).
func stdCommandsC(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			out = append(out, stdNoComment(line))
		}
	}
	return strings.Join(out, "\n")
}

// stdInstalls is whether an npm package.json runs a script on install.
func stdInstalls(text string) bool {
	var pkg struct{ Scripts map[string]string }
	if json.Unmarshal([]byte(discover.JSONText(text)), &pkg) != nil { // A20-2: the same reader as the discovery's manifests

		return false
	}
	for _, name := range []string{"preinstall", "install", "postinstall"} {
		if _, ok := pkg.Scripts[name]; ok {
			return true
		}
	}
	return false
}

func setOfKeys[V any](m map[string]V) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// stdManifest is the package a Cargo.toml in dir names, the committed manifests its paths reach, and whether a path in it leaves the commit's files.
func stdManifest(text, dir string, files map[string]bool) (name string, leaves bool, reached []string, err error) {
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return "", false, nil, err
	}
	if pkg, ok := doc["package"].(map[string]any); ok {
		name, _ = pkg["name"].(string)
	}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if p, ok := t["path"].(string); ok && !strings.HasSuffix(p, ".rs") {
				if to := path.Join(dir, filepath.ToSlash(p), "Cargo.toml"); files[to] {
					reached = append(reached, to)
				} else {
					leaves = true
				}
			}
			for _, inner := range t {
				walk(inner)
			}
		case []any:
			for _, inner := range t {
				walk(inner)
			}
		}
	}
	walk(doc)
	return name, leaves, reached, nil
}

// stdBuildScript: B1, no build script watches or reads the commit; B2, none downloads, writes outside OUT_DIR, or
// watches a file the commit does not have and no setup step makes.
func stdBuildScript(rel, text string, made []string, committed func(string) bool, say func(rule, format string, args ...any)) {
	if stdGit.MatchString(text) {
		say("B1", "%s watches or reads the commit", rel)
	}
	consts := map[string]string{}
	for _, c := range stdConst.FindAllStringSubmatch(text, -1) {
		consts[c[1]] = c[2]
	}
	for _, m := range stdRerun.FindAllStringSubmatch(text, -1) {
		watched := m[1]
		if strings.HasPrefix(watched, "{") { // a constant of the script's
			if watched = consts[strings.Trim(watched, "{}")]; watched == "" {
				continue
			}
		}
		target := path.Join(path.Dir(rel), watched)
		generated := slices.ContainsFunc(made, func(m string) bool { return target == m || strings.HasPrefix(target, m+"/") })
		if target != ".git" && !strings.HasPrefix(target, ".git/") && !strings.HasPrefix(target, "../") && !committed(target) && !generated {
			say("B2", "%s watches %s, which the commit does not have: the crate compiles again on every build", rel, target)
		}
	}
	if stdFetches.MatchString(text) {
		say("B2", "%s downloads: a build reads only the commit and its locked dependencies", rel)
	}
	if stdWrites.MatchString(text) && !strings.Contains(text, "OUT_DIR") {
		say("B2", "%s writes files and never names OUT_DIR: it writes into the source", rel)
	}
}

// aliasVerb is the first word of an alias's value, which is a string or a list of words.
func aliasVerb(value any) string {
	var first string
	switch v := value.(type) {
	case string:
		first = v
	case []any:
		if len(v) > 0 {
			first, _ = v[0].(string)
		}
	}
	if fields := strings.Fields(first); len(fields) > 0 {
		return strings.ToLower(fields[0])
	}
	return ""
}

var stdTriggerWords = regexp.MustCompile(`[a-z_]+`)

// stdLine is a line of a workflow that holds something: its indentation, and its text with no comment.
type stdLine struct {
	depth int
	text  string
}

// stdTriggers is what starts a workflow, and the inputs it takes (C1, C2): the children of its top-level `on:` at any indentation,
// as block keys, list items or flow style, and the inputs of its workflow_dispatch. A comment after `on:` names no trigger.
func stdTriggers(text string) (on, inputs map[string]bool) {
	on, inputs = map[string]bool{}, map[string]bool{}
	var lines []stdLine
	for _, raw := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		raw = strings.TrimRight(raw, "\r")
		if t := strings.TrimSpace(raw); t != "" && !strings.HasPrefix(t, "#") {
			lines = append(lines, stdLine{len(raw) - len(strings.TrimLeft(raw, " \t")), stdNoComment(t)})
		}
	}
	for i, line := range lines {
		if line.depth != 0 {
			continue
		}
		if key, rest := stdKey(line.text); key == "on" || key == "true" {
			if rest = strings.TrimSpace(rest); strings.HasPrefix(rest, "[") || strings.HasPrefix(rest, "{") {
				for _, name := range stdFlowKeys(rest) {
					on[name] = true
				}
			} else {
				for _, word := range stdTriggerWords.FindAllString(rest, -1) { // on: push   or   on: [push, pull_request]
					on[word] = true
				}
			}
			for _, j := range stdDirect(lines, i) {
				if item, ok := stdItem(lines[j].text); ok {
					on[item] = true
					continue
				}
				name, _ := stdKey(lines[j].text)
				if name == "" {
					continue
				}
				on[name] = true
				if name == "workflow_dispatch" {
					for _, m := range stdDirect(lines, j) {
						if k, _ := stdKey(lines[m].text); k == "inputs" {
							for _, n := range stdDirect(lines, m) {
								input, _ := stdKey(lines[n].text)
								inputs[input] = true
							}
						}
					}
				}
			}
		}
	}
	return on, inputs
}

// stdDirect is the lines directly inside line i's block: the lines after it indented further, at the depth of the first of them.
func stdDirect(lines []stdLine, i int) (out []int) {
	depth := -1
	for j := i + 1; j < len(lines) && lines[j].depth > lines[i].depth; j++ {
		if depth < 0 {
			depth = lines[j].depth
		}
		if lines[j].depth == depth {
			out = append(out, j)
		}
	}
	return out
}

// stdKey is a block key and the text after its colon.
func stdKey(text string) (string, string) {
	key, rest, _ := strings.Cut(text, ":")
	return strings.Trim(strings.TrimSpace(key), `'"`), rest
}

// stdItem is a list item's word, for `- push`.
func stdItem(text string) (string, bool) {
	if text == "-" || strings.HasPrefix(text, "- ") {
		if item := strings.Trim(strings.TrimSpace(text[1:]), `'"`); item != "" {
			return item, true
		}
	}
	return "", false
}

// stdNoComment is a line's text up to a comment: a `#` after a space, outside quotes, so "PR #1" and ${#x} keep their text (six3).
func stdNoComment(text string) string {
	quote := byte(0)
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && i > 0 && (text[i-1] == ' ' || text[i-1] == '\t'):
			return strings.TrimSpace(text[:i])
		}
	}
	return text
}

// stdFlowKeys are the keys of a flow mapping ({push: ...}) and the words of a flow list ([push, pull_request]) at the top of text.
func stdFlowKeys(text string) (keys []string) {
	depth, keyOK, word := 0, false, ""
	add := func() {
		if w := strings.Trim(strings.TrimSpace(word), `'"`); keyOK && depth == 1 && w != "" {
			keys = append(keys, w)
		}
		word = ""
	}
	for _, c := range text {
		switch c {
		case '{', '[':
			depth++
			if depth == 1 {
				keyOK = true
			}
			word = ""
		case '}', ']':
			add()
			depth--
		case ':':
			add()
			if depth == 1 {
				keyOK = false
			}
		case ',':
			add()
			if depth == 1 {
				keyOK = true
			}
		default:
			word += string(c)
		}
	}
	add()
	return keys
}

// standardCommit holds a commit to the standard, read through git: what the `standard` row runs.
func standardCommit(repo, sha string) ([]string, error) {
	files, blobs, err := commitFiles(repo, sha)
	if err != nil {
		return nil, err
	}
	reader := &blobReader{repo: repo, blobs: blobs}
	defer reader.close()
	broken, err := standardRules(realPath(repo), files, reader.read)
	if err == nil && reader.err != nil {
		err = fmt.Errorf("could not read the commit's files: %v", reader.err)
	}
	return broken, err
}

// standardRow runs the standard as a preflight row: its lines in the row's log, exit 1 for a rule broken.
func standardRow(repo, sha, logPath string, noCargo bool) outcome {
	began := time.Now()
	broken, err := standardCommit(repo, sha)
	if noCargo {
		broken = slices.DeleteFunc(broken, func(line string) bool { return strings.Contains(line, "remains in Cargo.lock") })
	}
	text, code := "app standard: met\n", 0
	if err != nil {
		text, code = "gate standard: "+err.Error()+"\n", 2
	} else if len(broken) > 0 {
		text, code = strings.Join(broken, "\n")+fmt.Sprintf("\napp standard: %d rule(s) broken\n", len(broken)), 1
	}
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	_ = os.WriteFile(logPath, []byte(text), 0o644)
	return outcome{code, time.Since(began).Seconds(), false, logPath, ""}
}

// cmdStandard is `gate standard [repo]`: the files on disk as the `standard` row of a preflight reads them, so a change is checked before it is committed.
func cmdStandard(args []string) int {
	repo, err := repoFromArgs(args)
	if err != nil {
		eprint(fmt.Sprintf("gate standard: not a git repository: %v", err))
		return exitUsage
	}
	var broken []string
	files, err := filesAsked(repo, "")
	if err == nil {
		broken, err = standardCommit(repo, files)
	}
	if err != nil {
		eprint("gate standard: " + err.Error())
		return exitUsage
	}
	for _, line := range broken {
		fmt.Println(line)
	}
	if len(broken) > 0 {
		fmt.Printf("app standard: %d rule(s) broken\n", len(broken))
		return exitFailed
	}
	fmt.Println("app standard: met")
	return exitOK
}
