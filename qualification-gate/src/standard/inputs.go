package main

// What a workspace's build reads, against what its step list says it reads (G1 and G7, 11 December). Found in the
// committed files, without compiling: the static sweep of the apps found eight that fail at or before their first
// compile through the gate, and five that pass on stale inputs, for these reasons.

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	pathValue    = regexp.MustCompile(`\bpath\s*=\s*"([^"]+)"`)
	included     = regexp.MustCompile(`\binclude_(?:str|bytes)!\s*\(\s*"([^"]+)"`)
	rerunPath    = regexp.MustCompile(`cargo::?rerun-if-changed=([^"{}\s)]+|\{[A-Za-z_][A-Za-z0-9_]*\})`)
	strConst     = regexp.MustCompile(`\bconst\s+([A-Za-z_][A-Za-z0-9_]*)\s*:\s*&(?:'static\s+)?str\s*=\s*"([^"]+)"`)
	compileEnv   = regexp.MustCompile(`\b(?:option_)?env!\s*\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`)
	scriptEnv    = regexp.MustCompile(`\benv::var(?:_os)?\s*\(\s*"([A-Za-z_][A-Za-z0-9_]*)"|rerun-if-env-changed=([A-Za-z_][A-Za-z0-9_]*)`)
	fetches      = regexp.MustCompile(`\b(?:reqwest|ureq|attohttpc|curl|hyper)::|Command::new\(\s*"(?:curl|wget)(?:\.exe)?"`)
	writesFiles  = regexp.MustCompile(`\bfs::(?:write|copy|create_dir_all|rename)\b|\bFile::create\b|\bOpenOptions\b`)
	targetFolder = regexp.MustCompile(`\btarget[/\\]+release\b`)
	setsEnv      = regexp.MustCompile(`cargo::?rustc-env=([A-Za-z_][A-Za-z0-9_]*)=`)
	notScripts   = regexp.MustCompile(`(^|/)docs/|\.test\.[a-z]+$|_test\.[a-z]+$|(^|/)tests?/`)
	memberList   = regexp.MustCompile(`(?s)\bmembers\s*=\s*\[(.*?)\]`)
	quoted       = regexp.MustCompile(`"([^"]+)"`)
	packageName  = regexp.MustCompile(`(?m)^\s*name\s*=\s*"([^"]+)"`)
	cargoScope   = regexp.MustCompile(`(?:^|\s)(?:-p|--package)(?:=|\s+)([^\s=]+)`)
	cargoAll     = regexp.MustCompile(`(?:^|\s)--(?:workspace|all)(?:\s|$)`)
	cargoSplit   = regexp.MustCompile(`&&|\|\||[;|\n]`)
	// Set by Cargo for every compile and build script, or given to every step by the gate (run.go, machineEnv);
	// GATE_COMMIT is B1's.
	cargoSets    = regexp.MustCompile(`^(CARGO|CARGO_.*|OUT_DIR|TARGET|HOST|NUM_JOBS|OPT_LEVEL|DEBUG|PROFILE|RUSTC|RUSTC_.*|RUSTDOC|DEP_.*|DOCS_RS|GATE_COMMIT)$`)
	machineGives = strings.Fields("PATH HOME USER LOGNAME USERNAME SHELL LANG LC_ALL LC_CTYPE TZ TMPDIR TMP TEMP " +
		"RUSTUP_HOME XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME XDG_RUNTIME_DIR SYSTEMROOT SYSTEMDRIVE WINDIR " +
		"USERPROFILE HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA COMPUTERNAME OS NUMBER_OF_PROCESSORS PROCESSOR_ARCHITECTURE")
	scripted = map[string]bool{".sh": true, ".bash": true, ".ps1": true, ".psm1": true, ".cmd": true, ".bat": true,
		".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".py": true, ".rs": true, ".yml": true, ".yaml": true, ".json": true}
)

// under is whether p is the folder or file r, or inside it (paths from the repository's root).
func under(p, r string) bool {
	r = strings.Trim(path.Clean(r), "/")
	return r == "." || r == "" || p == r || strings.HasPrefix(p, r+"/")
}

// owner is the crate a file is part of: the nearest folder above it with a manifest.
func owner(f string, files map[string]bool) string {
	for d := path.Dir(f); ; d = path.Dir(d) {
		if files[path.Join(d, "Cargo.toml")] {
			return strings.TrimPrefix(d, "./")
		}
		if d == "." || d == "/" {
			return "-"
		}
	}
}

// tomlText reads a manifest as Cargo does: comments dropped, literal strings written as the double-quoted ones, and a
// quoted "path" key as path. Quotes are tracked, so a # or an apostrophe inside a string is left alone.
func tomlText(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case strings.HasPrefix(text[i:], `"""`) || strings.HasPrefix(text[i:], `'''`):
			q := text[i : i+3]
			end := strings.Index(text[i+3:], q)
			if end < 0 {
				end = len(text) - i - 3
			}
			out.WriteString(text[i : i+3+end])
			i += 3 + end
			if i < len(text) {
				out.WriteString(q)
				i += 3
			}
		case c == '"':
			j := i + 1
			for j < len(text) && text[j] != '"' && text[j] != '\n' {
				if text[j] == '\\' && j+1 < len(text) {
					j++
				}
				j++
			}
			end := min(j+1, len(text))
			if text[i:end] == `"path"` && strings.HasPrefix(strings.TrimLeft(text[end:], " \t"), "=") {
				out.WriteString("path")
			} else {
				out.WriteString(text[i:end])
			}
			i = end
		case c == '\'':
			j := i + 1
			for j < len(text) && text[j] != '\'' && text[j] != '\n' {
				j++
			}
			out.WriteString(`"` + strings.ReplaceAll(text[i+1:j], `"`, `\"`) + `"`)
			i = min(j+1, len(text))
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// cargoGlobalValued are Cargo's options before the subcommand that take their value as the next argument.
var cargoGlobalValued = []string{"-C", "-Z", "--color", "--config", "--explain", "--manifest-path", "--target-dir"}

// cargoBuilds is whether a command part runs Cargo with a subcommand that compiles, runs, lints, tests or packages.
func cargoBuilds(part string) bool {
	words := strings.Fields(part)
	for i, w := range words {
		if strings.TrimSuffix(path.Base(w), ".exe") != "cargo" {
			continue
		}
		for j := i + 1; j < len(words); j++ {
			switch a := words[j]; {
			case strings.HasPrefix(a, "+"):
			case slices.Contains(cargoGlobalValued, a):
				j++
			case strings.HasPrefix(a, "-"):
			default:
				return slices.Contains(strings.Fields("build run test check clippy bench doc install rustc package publish fix"), a)
			}
		}
	}
	return false
}

// onlyPackages is the packages every Cargo build, run, lint, test or package command of a workspace names with -p or
// --package, or nil when any such command is unscoped (or takes --workspace or --all), or there is none.
func onlyPackages(commands []string) (names []string) {
	for _, command := range commands {
		for _, part := range cargoSplit.Split(command, -1) {
			if !cargoBuilds(part) {
				continue
			}
			scoped := cargoScope.FindAllStringSubmatch(part, -1)
			if cargoAll.MatchString(part) || len(scoped) == 0 {
				return nil
			}
			for _, m := range scoped {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// memberDirs is the folders of the members a workspace manifest lists, globs expanded against the committed files.
func memberDirs(crate, text string, files map[string]bool) (dirs []string) {
	if m := memberList.FindStringSubmatch(tomlText(text)); m != nil {
		for _, pattern := range quoted.FindAllStringSubmatch(m[1], -1) {
			for _, f := range sorted(files) {
				if ok, _ := path.Match(path.Join(crate, pattern[1], "Cargo.toml"), f); ok {
					dirs = append(dirs, path.Dir(f))
				}
			}
		}
	}
	return dirs
}

// scopedMembers is the member folders of a workspace root that its commands name by package, or nil when they do not
// all name one or a name is no member (then every member is compiled).
func scopedMembers(crate, text string, commands []string, files map[string]bool, read func(string) string) []string {
	names := onlyPackages(commands)
	if names == nil {
		return nil
	}
	byName := map[string]string{}
	for _, dir := range memberDirs(crate, text, files) {
		manifest := tomlText(read(path.Join(dir, "Cargo.toml")))
		if _, pkg, ok := strings.Cut(manifest, "[package]"); ok {
			if m := packageName.FindStringSubmatch(pkg); m != nil {
				byName[m[1]] = dir
			}
		}
	}
	var dirs []string
	for _, name := range names {
		dir, ok := byName[name]
		if !ok {
			return nil
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

func coveredBy(p string, reads []string) bool {
	for _, r := range reads {
		if under(p, r) {
			return true
		}
	}
	return false
}

type tauriConf struct {
	Build struct {
		FrontendDist string `json:"frontendDist"`
		DistDir      string `json:"distDir"`
	} `json:"build"`
	Bundle tauriBundle `json:"bundle"`
	Tauri  struct {
		Bundle tauriBundle `json:"bundle"`
	} `json:"tauri"`
}

type tauriBundle struct {
	ExternalBin []string        `json:"externalBin"`
	Resources   json.RawMessage `json:"resources"`
}

// resources is a Tauri bundle's resources, as a list or as a map from source to destination.
func (b tauriBundle) resources() []string {
	var list []string
	if json.Unmarshal(b.Resources, &list) == nil {
		return list
	}
	var table map[string]string
	_ = json.Unmarshal(b.Resources, &table)
	for from := range table {
		list = append(list, from)
	}
	return list
}

func inputs(steps stepList, files map[string]bool, read func(string) string, say func(rule, format string, args ...any)) {
	committed := func(p string) bool {
		for f := range files {
			if under(f, p) {
				return true
			}
		}
		return false
	}
	declared := map[string]bool{}
	for _, name := range append(steps.Env, machineGives...) {
		declared[strings.ToUpper(name)] = true
	}
	for _, ws := range steps.Workspaces {
		if ws.Kind == "node" || ws.Kind == "go" {
			continue // these declarations cannot compile the incidental Cargo roots below their directory
		}
		dir := strings.Trim(path.Clean("/"+ws.Dir), "/")
		var made []string // what the workspace's setup steps make, from the repository's root
		var commands []string
		for _, raw := range ws.Setup {
			for _, out := range stepOf(raw).Outputs {
				made = append(made, strings.TrimPrefix(path.Join(dir, out), "/"))
			}
		}
		compileSteps := func(list []json.RawMessage) (cmds []string) {
			for _, raw := range list {
				cmds = append(cmds, stepOf(raw).Cmd)
			}
			return cmds
		}
		b, build := compileSteps(ws.B), compileSteps(ws.Build)
		commands = append(append(append(commands, b...), build...), compileSteps(testsOf(ws.Tests))...)
		inline := strings.Join(commands, "\n")
		reads := append(append([]string{}, ws.Reads...), made...)

		// The crates the workspace compiles: its Cargo root (in its folder or one below, as R1 looks), that root's
		// members, and every crate those reach by path. Another Cargo root under the folder is not one of them.
		var crates []string
		seen := map[string]bool{}
		visit := func(crate string) {
			if crate = strings.TrimPrefix(path.Clean(crate), "./"); !seen[crate] && files[path.Join(crate, "Cargo.toml")] {
				seen[crate] = true
				crates = append(crates, crate)
			}
		}
		if root := path.Join(dir, "Cargo.toml"); files[root] {
			visit(path.Dir(root))
		} else { // a Tauri app laid out as S3 says: the frontend's folder, the Cargo root in src-tauri below it
			for f := range files {
				if path.Base(f) == "Cargo.toml" && path.Dir(path.Dir(f)) == path.Clean(dir) && strings.Contains(read(f), "[workspace]") {
					visit(path.Dir(f))
				}
			}
		}
		for i := 0; i < len(crates); i++ {
			crate := crates[i]
			text := read(path.Join(crate, "Cargo.toml"))
			// A crate is read whole; a root with no package of its own (a virtual manifest), and a package at the
			// repository's root, by their manifest and sources.
			need := []string{crate}
			if crate == "." || !strings.Contains(text, "[package]") {
				need = []string{path.Join(crate, "Cargo.toml")}
				if strings.Contains(text, "[package]") {
					need = append(need, path.Join(crate, "src"))
				}
			}
			for _, n := range need {
				if !coveredBy(n, reads) {
					say("S1", "workspace %s compiles %s, and its 'reads' do not name it", ws.ID, n)
				}
			}
			if only := scopedMembers(crate, text, commands, files, read); only != nil && crate == path.Dir(path.Join(dir, "Cargo.toml")) {
				for _, member := range only { // every command names its packages: only those members, and what they reach
					visit(member)
				}
			} else if m := memberList.FindStringSubmatch(tomlText(text)); m != nil {
				for _, pattern := range quoted.FindAllStringSubmatch(m[1], -1) {
					for f := range files {
						if ok, _ := path.Match(path.Join(crate, pattern[1], "Cargo.toml"), f); ok {
							visit(path.Dir(f))
						}
					}
				}
			}
			for _, m := range pathValue.FindAllStringSubmatch(tomlText(text), -1) {
				if strings.HasSuffix(m[1], ".rs") { // a target's source, inside the crate
					continue
				}
				target := path.Join(crate, m[1])
				if target == ".." || strings.HasPrefix(target, "../") {
					say("S1", "workspace %s: %s/Cargo.toml reads %s, outside the repository", ws.ID, crate, m[1])
					continue
				}
				visit(target) // and the crate is then held to the reads as every crate is
			}
		}
		if len(crates) > 0 {
			if !(ws.OnePass || cargoClippy.MatchString(strings.Join(b, "\n"))) || !strings.Contains(strings.Join(b, "\n"), "--no-run") || ws.Tests == nil {
				say("S5", "workspace %s: 'b' lints and compiles the tests, and 'tests' runs them (a lint, a `cargo test --no-run`, a tests step; "+
					"\"tests\": [] for tests that run only against the installed app)", ws.ID)
			}
		}

		for _, crate := range crates {
			// What the crate's own build script sets for its compile (cargo:rustc-env) is not the machine's (C4).
			own := map[string]bool{}
			for _, m := range setsEnv.FindAllStringSubmatch(read(path.Join(crate, "build.rs")), -1) {
				own[m[1]] = true
			}
			for _, f := range sorted(files) {
				if owner(f, files) != crate {
					continue
				}
				text := ""
				if strings.HasSuffix(f, ".rs") || path.Base(f) == "tauri.conf.json" {
					text = read(f)
				}
				if strings.HasSuffix(f, ".rs") {
					for _, m := range included.FindAllStringSubmatch(text, -1) {
						if target := path.Join(path.Dir(f), m[1]); !coveredBy(target, reads) {
							say("S1", "workspace %s: %s includes %s, and the workspace's 'reads' do not name it", ws.ID, f, target)
						}
					}
					names := compileEnv.FindAllStringSubmatch(text, -1)
					if path.Base(f) == "build.rs" {
						names = append(names, scriptEnv.FindAllStringSubmatch(text, -1)...)
					}
					for _, m := range names {
						name := strings.Join(m[1:], "")
						if !cargoSets.MatchString(name) && !own[name] && !declared[strings.ToUpper(name)] && !strings.Contains(inline, name+"=") {
							say("S6", "workspace %s: %s reads the variable %s, which the step list's 'env' does not name", ws.ID, f, name)
						}
					}
				}
				if path.Base(f) == "build.rs" {
					consts := map[string]string{}
					for _, c := range strConst.FindAllStringSubmatch(text, -1) {
						consts[c[1]] = c[2]
					}
					for _, m := range rerunPath.FindAllStringSubmatch(text, -1) {
						watched := m[1]
						if strings.HasPrefix(watched, "{") { // a constant of the script's: ViewRight's ACTIVE_DEV_CONFIG
							if watched = consts[strings.Trim(watched, "{}")]; watched == "" {
								continue
							}
						}
						target := path.Join(path.Dir(f), watched)
						switch {
						case target == ".git" || strings.HasPrefix(target, ".git/"): // B1's
						case !committed(target) && !coveredBy(target, made):
							say("B2", "%s watches %s, which the commit does not have: the crate compiles again on every build", f, target)
						case !coveredBy(target, reads):
							say("S1", "workspace %s: %s watches %s, and the workspace's 'reads' do not name it", ws.ID, f, target)
						}
					}
					if fetches.MatchString(text) {
						say("B2", "%s downloads: a build reads only the commit and its locked dependencies", f)
					}
					if writesFiles.MatchString(text) && !strings.Contains(text, "OUT_DIR") {
						say("B2", "%s writes files and never names OUT_DIR: it writes into the source", f)
					}
				}
				if path.Base(f) == "tauri.conf.json" {
					tauri(ws.ID, f, text, reads, made, b, build, len(ws.Package) > 0, committed, say)
				}
			}
		}
	}

	// R3: nothing names Cargo's own build folder: the gate's is elsewhere, and a script that looks there finds
	// nothing, or an old build.
	for _, f := range sorted(files) {
		data := path.Ext(f) == ".json" && path.Base(f) != "package.json" && !strings.HasPrefix(path.Base(f), "tauri")
		data = data || notScripts.MatchString(f) // documents and tests, where the words are a record or an assertion (C5)
		if scripted[path.Ext(f)] && !data && looksInTarget(read(f)) {
			say("R3", "%s names target/release: what a build made is found through CARGO_TARGET_DIR or the gate's outputs", f)
		}
	}
}

// tauri holds a Tauri app's configuration to what its steps make: the frontend a setup step makes (or the commit
// has), and sidecars and resources the commit has or that b and build leave out (TAURI_CONFIG) for a package step.
func tauri(ws, conf, text string, reads, made, b, build []string, packaged bool, committed func(string) bool,
	say func(rule, format string, args ...any)) {
	var c tauriConf
	if json.Unmarshal([]byte(text), &c) != nil {
		say("S3", "%s cannot be read", conf)
		return
	}
	base := path.Dir(conf)
	dist := c.Build.FrontendDist + c.Build.DistDir
	if dist != "" && !strings.Contains(dist, "://") {
		target := path.Join(base, dist)
		if !committed(target) && !coveredBy(target, made) {
			say("S3", "workspace %s: %s builds the frontend %s, which the commit does not have and no setup step makes", ws, conf, target)
		} else if !coveredBy(target, reads) {
			say("S1", "workspace %s: %s builds the frontend %s, and the workspace's 'reads' do not name it", ws, conf, target)
		}
	}
	bundle := c.Bundle
	if len(bundle.ExternalBin) == 0 && len(bundle.resources()) == 0 {
		bundle = c.Tauri.Bundle
	}
	cleared := func(cmds []string) bool {
		for _, cmd := range cmds {
			if !strings.Contains(cmd, "TAURI_CONFIG") {
				return false
			}
		}
		return true
	}
	for _, entry := range append(append([]string{}, bundle.ExternalBin...), bundle.resources()...) {
		target := path.Join(base, strings.SplitN(entry, "*", 2)[0])
		if committed(target) || coveredBy(target, made) {
			if !coveredBy(target, reads) {
				say("S1", "workspace %s: %s bundles %s, and the workspace's 'reads' do not name it", ws, conf, target)
			}
		} else if !cleared(b) || !cleared(build) || !packaged {
			say("S3", "workspace %s: %s bundles %s, which no step before packaging has: b and build leave it out "+
				"(TAURI_CONFIG) and a package step makes it", ws, conf, target)
		}
	}
}

// looksInTarget says whether a line of code names Cargo's own build folder. Comments and detector messages are not lookups.
func looksInTarget(text string) bool {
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
		if inBlock || strings.HasPrefix(code, "//") || strings.HasPrefix(code, "#") || strings.HasPrefix(code, "::") || strings.HasPrefix(strings.ToLower(code), "rem ") {
			continue
		}
		// Remove only the diagnostic phrase. A lookup on the same line still counts.
		for _, name := range []string{"CARGO_TARGET_DIR", "GATE_TARGET_DIR"} {
			code = strings.ReplaceAll(code, "hardcodes target/release instead of reading "+name, "")
		}
		if targetFolder.MatchString(code) {
			return true
		}
	}
	return false
}
