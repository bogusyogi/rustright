// The app standard's repository rules, without compiling: `gate standard [repo]`, and the `standard` preflight row,
// which the gate runs in-process over the commit. It reads committed files only and names each rule broken.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gate/internal/discover"
)

var (
	stdCompiles  = regexp.MustCompile(`\bcargo\s+(build|test|clippy|check|doc|rustc)\b`)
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
const standardRulesID = "gate-standard/7"

// Only the shared generator may name the platform signing tools. Presence
// of the release modules does not make every other script a release tool.
func nativeRightKit(files map[string]bool, read func(string) string) bool {
	const owner = "crates/rightkit-ownership/Cargo.toml"
	if !files[owner] {
		return false
	}
	for _, tool := range []string{"right-stage", "right-publish"} {
		mod := tool + "/go.mod"
		if !files[mod] {
			return false
		}
		line, _, _ := strings.Cut(strings.TrimSpace(read(mod)), "\n")
		if strings.TrimSpace(line) != "module github.com/bogusyogi/rightkit/"+tool {
			return false
		}
	}
	doc, err := discover.ParseTOML(read(owner))
	pkg, _ := doc["package"].(map[string]any)
	return err == nil && pkg["name"] == "rightkit-ownership"
}

func rightKitPackage(read func(string) string, id string) bool {
	var manifest struct{ Name string }
	return path.Base(id) == id && id != "." && id != ".." && !strings.Contains(id, `\`) &&
		json.Unmarshal([]byte(read("packages/"+id+"/package.json")), &manifest) == nil && manifest.Name == "@rightkit/"+id
}

// These library archives are not app installers. Filter only a manifest's
// own pnpm pack steps, leaving all other app and package rules in force.
func allowLibraryArchives(conf map[string]any, read func(string) string) {
	workspaces, _ := conf["workspace"].(map[string]any)
	for id, value := range workspaces {
		w, _ := value.(map[string]any)
		steps, _ := w["package"].([]any)
		if len(steps) == 0 || w["kind"] != "node" || w["dir"] != "packages/"+id || !rightKitPackage(read, id) {
			continue
		}
		out := "rightkit-" + id + ".tgz"
		if !slices.ContainsFunc(steps, func(step any) bool {
			item, _ := step.(map[string]any)
			outputs, _ := item["outputs"].([]any)
			cmd, _ := item["cmd"].(string)
			return len(outputs) != 1 || outputs[0] != out || (cmd != `pnpm pack --out "$GATE_TARGET_DIR/`+out+`"` && cmd != `pnpm pack --out "%GATE_TARGET_DIR%\`+out+`"`)
		}) {
			delete(w, "package")
		}
	}
}

// stdReviewedScript is the one build script allowed to run git: RightKit's crates/rightkit-context-runtime/build.rs, by its reviewed bytes.
const stdReviewedScript = "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71"

const (
	stdRelease   = `strip = "symbols"` // P1: the release profile's one setting of its own
	stdToolchain = "1.100.1"           // P2: the one toolchain every app pins
)

// isFixturePath reports paths inside testdata/fixture/vendor folders that the gate never builds (as discover.go).
func isFixturePath(rel string) bool {
	return slices.ContainsFunc(strings.Split(path.Clean(rel), "/"), func(part string) bool {
		return slices.Contains([]string{"testdata", "fixtures", "probes", "third_party", "vendor", "dogfood"}, part)
	})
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
	for _, line := range strings.Split(stdPlain(text), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			name, bare = "", false
			if m := stdProfile.FindStringSubmatch(line); m != nil {
				if bare = m[1] == ""; !bare { // a bare [profile] holds its profiles as dotted keys
					name = strings.ReplaceAll(m[1], " ", "")
					if found[name] == nil {
						found[name] = []string{}
					}
				}
			}
		} else if line != "" && !strings.HasPrefix(line, "#") {
			if bare {
				key, value, _ := strings.Cut(line, "=")
				if sub, rest, dotted := strings.Cut(strings.TrimSpace(key), "."); dotted {
					sub = strings.Trim(strings.TrimSpace(sub), `"'`)
					found[sub] = append(found[sub], strings.Join(strings.Fields(strings.TrimSpace(rest)+" = "+strings.TrimSpace(value)), " "))
				}
			} else if name != "" {
				found[name] = append(found[name], strings.Join(strings.Fields(line), " "))
			}
		}
	}
	return found
}

// stdCode says whether a line of code, not a comment, matches: a comment or a detector's message is no lookup.
func stdCode(text string, re *regexp.Regexp) bool {
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		code := strings.TrimSpace(line)
		for inBlock || strings.HasPrefix(code, "/*") {
			if !inBlock {
				code = code[2:]
			}
			_, rest, closed := strings.Cut(code, "*/")
			code, inBlock = strings.TrimSpace(rest), !closed
			if !closed {
				break
			}
		}
		if inBlock || strings.HasPrefix(code, "//") || strings.HasPrefix(code, "#") || strings.HasPrefix(code, "::") || strings.HasPrefix(strings.ToLower(code), "rem ") {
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
	plan, source, found, err := discover.Discover(files, read)
	if err != nil {
		return nil, err
	}
	return standardRulesOnPlan(repo, files, read, source, either(found, plan, "{}"))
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
	all := slices.Sorted(maps.Keys(files))
	suiteStandard(files, read, steps, say)
	releaseTools := files["qualification-gate/src/main.go"] || files["packages/release/release.mjs"]
	native := nativeRightKit(files, read)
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
		for n, raw := range append(append(append(append([]json.RawMessage{}, ws.Tests...), ws.B...), ws.Build...), ws.Package...) {
			cmd, _ := stdStep(raw)
			if why := cargoProblem(cmd, either(n < len(ws.Tests), "test", "build")); why != "" { // P6: every Cargo command of every step
				say("P6", "workspace %s: %q %s", ws.ID, cmd, why)
			}
			if stdCompiles.MatchString(cmd) && strings.Contains(cmd, "--all-features") {
				say("P4", "workspace %s: %q compiles with --all-features; name the features it needs", ws.ID, cmd)
			}
		}
		if ws.Kind == "node" || ws.Kind == "go" {
			continue
		}
		locked, cargo := false, false
		prefix := either(base != "", base+"/", "")
		for _, rel := range all {
			inner, within := strings.CutPrefix(rel, prefix)
			if !within || strings.Count(inner, "/") > 1 {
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
	for _, rel := range slices.Sorted(maps.Keys(manifests)) {
		tables := stdProfiles(manifests[rel])
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			own := slices.DeleteFunc(slices.Clone(tables[name]), func(line string) bool {
				return stdDefaults[line] || name == "release" && line == stdRelease
			})
			slices.Sort(own)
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
		if isConfig || isWorkflow || script || base == "Cargo.toml" || base == "rust-toolchain.toml" || base == "build.rs" {
			body = read(rel)
		}
		switch {
		case isConfig:
			// P6, P3: no compiler flags or profile in Cargo's configuration, and no registry vendored in the repository.
			if stdFlags.MatchString(body) {
				say("P6", "%s sets compiler flags or a profile: what is compiled is the release profile and nothing else", rel)
			}
			for _, m := range stdVendored.FindAllStringSubmatch(body, -1) {
				where := filepath.Clean(filepath.FromSlash(m[1])) // taken from the folder that holds .cargo
				if !filepath.IsAbs(where) {
					where = filepath.Join(repo, filepath.Dir(filepath.Dir(filepath.FromSlash(rel))), where)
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
		if base == "build.rs" && sha256Hex([]byte(strings.ReplaceAll(body, "\r\n", "\n"))) != stdReviewedScript {
			stdBuildScript(rel, body, made, committed, say)
		}
		// R3: nothing names Cargo's own build folder: what a build made is elsewhere.
		data := path.Ext(rel) == ".json" && base != "package.json" && !strings.HasPrefix(base, "tauri")
		if script && !data && stdCode(body, stdTarget) {
			say("R3", "%s names target/release: what a build made is found through CARGO_TARGET_DIR or the gate's outputs", rel)
		}
		// R4: signing, notarization and installers belong to RightKit.
		// Legion's three pre-0.6.104 signing scripts are grandfathered only until its direct-release migration (BUILD-PACKAGING-STANDARD §5).
		legionLegacySign := files["cmd/legion/main.go"] && (rel == ".github/workflows/go.yml" || rel == "scripts/ci/sign_macos.sh" || rel == "scripts/ci/sign_windows.ps1")
		swiftRightLegacySign := files["packages/SwiftRightBridge/guard/rightkit-pin.json"] && (rel == ".github/workflows/release-candidate.yml" || rel == "scripts/release/finalize.mjs" || strings.HasPrefix(rel, "qualification/") || strings.HasPrefix(rel, "factory/"))
		ciGenerator := native && rel == "packages/ci/manifest.mjs" && rightKitPackage(read, "ci")
		if script && !ciGenerator && !legionLegacySign && !swiftRightLegacySign && (path.Ext(rel) != ".json" || strings.HasPrefix(base, "tauri")) && path.Ext(rel) != ".rs" && !releaseTools && stdCode(body, stdBespoke) {
			say("R4", "%s runs %s itself: signing, notarization and installers go through RightKit release tools", rel, stdBespoke.FindString(body))
		}
	}
	if rust && !pinned {
		say("P2", "no rust-toolchain.toml committed")
	}
	if stdWrapper.MatchString(text) || stdWrapper.MatchString(read(".gate.toml")) {
		say("W1", "%s names a compiler wrapper or sccache", name)
	}
	conf, _ := discover.ParseTOML(read(".gate.toml"))
	ready := slices.ContainsFunc(all, func(name string) bool { // R5 holds for apps on @rightkit/release 0.6.120 or later
		return slices.Contains([]string{"right-release.config.json", "right-release.config.mjs"}, path.Base(name)) && discover.RightKitReady(read, path.Dir(name))
	})
	if ready && native {
		allowLibraryArchives(conf, read)
	}
	if owned := ownedStep(conf); owned != "" && ready && !releaseTools {
		say("R5", ".gate.toml names %q: the gate derives the unsigned app build from right-release.config and the journeys build from journeys.toml; an app declares no package step; delete it", owned)
	}
	// R1 (rustright#35): a local package left in a lock file after its manifest was removed. The commit's packages are its manifests outside fixture folders and every crate
	// those reach by path (a patched crate in vendor/). A path that leaves the repository names packages the commit cannot show, so nothing is said then.
	names, outside, seen := map[string]bool{}, false, map[string]bool{}
	for i := 0; i < len(pending); i++ {
		if rel := pending[i]; !seen[rel] {
			seen[rel] = true
			name, leaves, reached := stdManifest(read(rel), path.Dir(rel), files)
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

// stdManifest is the package a Cargo.toml in dir names, the committed manifests its paths reach, and whether a path in it leaves the commit's files.
func stdManifest(text, dir string, files map[string]bool) (name string, leaves bool, reached []string) {
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return "", true, nil
	}
	pkg, _ := doc["package"].(map[string]any)
	name, _ = pkg["name"].(string)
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
	return name, leaves, reached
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

// standardReport gives the same diagnostics for direct and preflight standard checks.
func standardReport(broken []string) (string, int) {
	if len(broken) != 0 {
		return strings.Join(broken, "\n") + fmt.Sprintf("\napp standard: %d rule(s) broken\n", len(broken)), exitFailed
	}
	return "app standard: met\n", exitOK
}

// standardRow runs the standard as a preflight row: its lines in the row's log, exit 1 for a rule broken.
func standardRow(repo, sha, logPath string, noCargo bool) outcome {
	began := time.Now()
	broken, err := standardCommit(repo, sha)
	if noCargo {
		broken = slices.DeleteFunc(broken, func(line string) bool { return strings.Contains(line, "remains in Cargo.lock") })
	}
	text, code := standardReport(broken)
	if err != nil {
		text, code = "gate standard: "+err.Error()+"\n", exitUsage
	}
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	_ = os.WriteFile(logPath, []byte(text), 0o644)
	return outcome{code, time.Since(began).Seconds(), false, logPath}
}

// cmdStandard is `gate standard [repo]`: the files on disk as the `standard` row of a preflight reads them, so a change is checked before it is committed.
func cmdStandard(args []string) int {
	repo, err := repoFromArgs(args)
	if err != nil {
		eprint(fmt.Sprintf("gate standard: not a git repository: %v", err))
		return exitUsage
	}
	var broken []string
	files, err := filesAsked(repo, "", 0)
	if err == nil {
		broken, err = standardCommit(repo, files)
	}
	if err != nil {
		eprint("gate standard: " + err.Error())
		return exitUsage
	}
	text, code := standardReport(broken)
	fmt.Print(text)
	return code
}
