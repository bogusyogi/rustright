package discover

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var toolConfigs = []string{"rust-toolchain.toml", "clippy.toml", ".clippy.toml", "rustfmt.toml", ".rustfmt.toml"}

// cargoWorkspace fills one crate of the Cargo workspace at ws.Dir: what it compiles (the crate and what it reaches by path, the workspace manifest's [patch] and dependency paths too), what each
// reads, and its Tauri frontend. Its steps name the crate (-p), so a change to one crate builds and tests it alone. It returns what fmt and the lock check read. fmtReads is what `cargo fmt -p` reads
// for the crate: its own files and the format and Cargo configuration, not its path dependencies, which their own check formats; pkg is the crate's package name, "" for a crate-less folder.
func (f *finder) cargoWorkspace(ws *outWS, over *wsConf, crate string) (fmtReads, lockReads []string, pkg string, err error) {
	dir := ws.Dir
	if !f.files[path.Join(dir, "Cargo.toml")] {
		return nil, nil, "", fmt.Errorf("there is no Cargo.toml in %s", dir)
	}
	queue, seen := []string{crate}, map[string]bool{crate: true}
	var visited []string
	own := tomlText(f.read(path.Join(crate, "Cargo.toml")))
	pkgSection, isPkg := section(own, "package")
	name := either(isPkg, packageName(pkgSection), "")
	hasLib := f.files[path.Join(crate, "src/lib.rs")] || strings.Contains(own, "[lib]")
	if crate == dir && !isPkg { // steps .gate.toml gives a crate-less workspace's folder may compile any of its crates
		for _, member := range f.packages(dir) {
			seen[member[0]], queue = true, append(queue, member[0])
		}
	}
	reads, lock := []string{}, []string{path.Join(dir, "Cargo.toml")}
	ownLen := 0         // reads[:ownLen] are the crate's own
	extra := []string{} // what a source file or a build script names beyond its crate
	has := func(p string) bool { return f.committed(p) }
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited = append(visited, cur)
		manifest := path.Join(cur, "Cargo.toml")
		lock = append(lock, manifest)
		if cur != "." {
			reads = append(reads, cur)
		} else {
			reads = append(reads, "Cargo.toml")
			for _, name := range []string{"Cargo.lock", "src", "build.rs", "tests", "benches", "examples"} {
				if has(name) {
					reads = append(reads, name)
				}
			}
			for _, value := range f.pathsIn(manifest) { // a target's source, outside src/
				if p := path.Clean(value); strings.HasSuffix(p, ".rs") && !strings.HasPrefix(p, "../") && has(p) {
					reads = append(reads, strings.SplitN(p, "/", 2)[0])
				}
			}
		}
		follow := []string{manifest}
		if cur == crate && crate != dir {
			follow = append(follow, path.Join(dir, "Cargo.toml"))
		}
		for i, file := range follow {
			for _, value := range f.pathsIn(file) {
				target := path.Join(either(i == 0, cur, dir), value)
				if !strings.HasSuffix(value, ".rs") && target != ".." && !strings.HasPrefix(target, "../") &&
					f.files[path.Join(target, "Cargo.toml")] && !seen[target] {
					seen[target] = true
					queue = append(queue, target)
				}
			}
		}
		extra = append(extra, f.named(cur)...)
		if cur == crate {
			ownLen = len(reads)
		}
	}
	configs := len(reads)
	for _, d := range []string{dir, "."} {
		names := toolConfigs
		if d == dir {
			names = append([]string{"Cargo.toml", "Cargo.lock"}, toolConfigs...)
		}
		for _, name := range names {
			if p := path.Join(d, name); f.files[p] {
				reads = append(reads, p)
				if name == "Cargo.lock" || name == "rust-toolchain.toml" {
					lock = append(lock, p)
				}
			}
		}
		if has(path.Join(d, ".cargo")) {
			reads = append(reads, path.Join(d, ".cargo"))
		}
	}
	fmtReads = collapse(append(append([]string{}, reads[:ownLen]...), reads[configs:]...))
	reads = append(reads, extra...)
	setup, more, err := f.tauri(ws, over, visited)
	if err != nil {
		return nil, nil, "", err
	}
	harness := strings.HasSuffix(ws.ID, "-e2e") || strings.HasSuffix(crate, "e2e") || strings.HasSuffix(crate, "qa/steps")
	app, packReads := f.releaseSteps(ws.ID, dir, crate, setup, over.releaseApp)
	if over.releaseApp && app == nil {
		return nil, nil, "", fmt.Errorf("workspace %s: release_app needs right-release.config.json or .mjs and a package.json pinning @rightkit/release 0.6.120 or later at or above it", ws.ID)
	}
	journeySetup, journeys, journeyReads := f.journeySteps(dir, crate)
	setup = append(setup, journeySetup...)
	reads = collapse(append(append(append(append(reads, more...), packReads...), journeyReads...), over.extraReads...))
	ws.Reads, ws.OnePass, ws.HostTarget = reads, over.onePass, true
	feat := ""
	if over.features != "" {
		feat = " --features " + over.features
	}
	targets := "--bins --tests"
	if hasLib {
		targets = "--lib --bins --tests"
	}
	wrap := func(cmds ...string) []any {
		out := []any{}
		for _, cmd := range cmds {
			if !over.tauriClear {
				out = append(out, cmd)
			} else {
				out = append(out,
					outStep{Cmd: `set TAURI_CONFIG={"bundle":{"externalBin":null,"resources":null}}&& ` + cmd, Systems: []string{"windows"}},
					outStep{Cmd: `TAURI_CONFIG='{"bundle":{"externalBin":null,"resources":null}}' ` + cmd, Systems: []string{"macos", "linux"}},
				)
			}
		}
		return out
	}
	var b, build []any
	tests := []any{}
	if name != "" { // a virtual workspace's folder is no crate: only the steps .gate.toml names run there
		sel := " -p " + name + feat
		tested := harness || over.onePass || f.hasTests(crate, own)
		// The app build compiles the crate itself, and a tested plain library's test build compiles it once: no plain build beside it (P020, 26 December 2026).
		compile := either(len(app) > 0 || hasLib && tested && !harness && libOnlyC(f, crate, own), nil, wrap("cargo build"+sel+" --locked --release"))
		noRunCmd := "cargo test" + sel + " --locked --release --no-run" + either(harness, "", " "+targets)
		b, build = wrap("cargo clippy"+sel+" --all-targets --no-deps --locked --release -- -D warnings", noRunCmd), append(append(compile, app...), journeys...)
		if over.onePass {
			b = wrap(noRunCmd)
		} else if !tested { // the build step compiles it, and there is nothing else to compile
			b = wrap("cargo clippy" + sel + " --all-targets --no-deps --locked --release -- -D warnings")
		}
		if f.cfg.docTests && hasLib && !tested { // Gate runs a crate's doc tests as it builds its other tests (keepTestExes); with none, they are a step
			b = append(b, wrap("cargo test"+sel+" --locked --release --doc")...)
		}
		if !harness && tested { // a harness is compiled here and run against the installed app elsewhere
			tests = wrap("cargo test" + sel + " --locked --release --no-fail-fast " + targets)
		}
	}
	ws.Setup, ws.B, ws.Build = stage(over, "setup", setup), stage(over, "b", b), stage(over, "build", build)
	ws.Package, ws.Tests = stage(over, "package", nil), stage(over, "tests", tests)
	if len(ws.Setup) == 0 {
		ws.Setup = nil
	}
	return fmtReads, collapse(lock), name, nil
}

// libOnlyC is whether a crate is a plain library: a program, an example or a cdylib or staticlib is linked by a plain build only, so that build stays (P020, 26 December 2026).
func libOnlyC(f *finder, crate, own string) bool {
	if strings.Contains(own, "[[bin]]") || strings.Contains(own, "[[example]]") || strings.Contains(own, "dylib") || strings.Contains(own, "staticlib") {
		return false
	}
	for _, dir := range []string{"src/bin", "examples"} {
		prefix := path.Join(crate, dir) + "/"
		for name := range f.files {
			if strings.HasPrefix(name, prefix) {
				return false
			}
		}
		for name := range f.dirs {
			if strings.HasPrefix(name, prefix) {
				return false
			}
		}
	}
	return !f.committed(path.Join(crate, "src/main.rs"))
}

// RightKit owns packaging and the release journeys build (R5): they are derived from right-release.config and journeys.toml.
// journeySystems are the platform names journeys.toml may use: the ones real repositories write (P228, 26 December 2026).
var journeySystems = []string{"macos", "windows", "linux", "ios"}

var rightKitSystems, rightKitConfigs = [][2]string{{"mac", "macos"}, {"win", "windows"}}, []string{"right-release.config.json", "right-release.config.mjs"}

// above is the nearest folder from dir up to the root holding name and a package.json, with pnpm's --dir to it; "" if none.
func (f *finder) above(dir string, names ...string) (at, file, flag string) {
	for d := dir; ; d = path.Dir(d) {
		for _, name := range names {
			if f.files[path.Join(d, name)] && f.files[path.Join(d, "package.json")] {
				rel := relative(dir, d)
				return d, path.Join(d, name), either(rel == ".", "", "--dir "+rel+" ")
			}
		}
		if d == "." || d == "/" {
			return "", "", ""
		}
	}
}

// releaseChecks asks RightKit in Stage 1, for each system, what build-app would refuse from the commit's files and the registries: an
// app was compiled for minutes before a stale pin, a wrong licence hash or a package outside the list was named (22 December 2026).
func (f *finder) releaseChecks() (checks []outCheck) {
	for _, at := range sortedKeys(f.apps) {
		if !rightKitFrom(f.read, at, 23) {
			continue
		}
		// Each is about the workspace that builds the app: asked of every build, a version already sealed stopped CodeRight's iPhone builds (23 December 2026).
		for i, ws := range f.apps[at] {
			for _, sys := range rightKitSystems {
				checks = append(checks, outCheck{ID: "release-" + cargoID(at) + either(i > 0, "-"+ws, ""), Workspace: ws, Dir: dirOf(at), Systems: []string{sys[1]}, Reads: []string{"."},
					Cmd: "pnpm install --frozen-lockfile && pnpm exec right-release before-compile --platform " + sys[0]})
			}
		}
	}
	return checks
}

// lintConfigs is each linter's own settings file: a package that has one and names no `lint` script is linted all the same.
var lintConfigs = []struct{ dep, cmd, files string }{
	{"@biomejs/biome", "pnpm exec biome lint .", "biome.json biome.jsonc"},
	{"eslint", "pnpm exec eslint .", "eslint.config.js eslint.config.mjs eslint.config.cjs eslint.config.ts .eslintrc.js .eslintrc.cjs .eslintrc.json"},
}

// lintInstall is an install that a dependency whose install script the app has not decided on does not stop: no lint or type check needs
// the script. It stopped RightKit's and ViewRight's whole preflight (23 December 2026). What the app allows still runs.
const lintInstall = "--config.strict-dep-builds=false install --frozen-lockfile"

// lintChecks runs every lint and TypeScript type check (the `typecheck` script, else tsc beside a tsconfig.json) the repository has, first in Class B: each package.json's `lint` script, else the linter whose settings lie
// beside it, and RightKit's shared rules (rightkit-lint.json) through the first package that has them. Each app had to list its own
// lint in .gate.toml, some did not, and a lint error cost them a full compile. A day in preflight was a mistake: "Preflight is
// strictly non compile" (Adrian, 23 December 2026). installs is what the lints need first: one setup step for each lockfile, so that no two of them install into one folder at once.
func (f *finder) lintChecks() (checks []outCheck, installs []any) {
	config, sharedDone := "", false
	for _, name := range f.all {
		if path.Base(name) == "rightkit-lint.json" && !f.ignored(path.Dir(name)) && !f.excluded(path.Dir(name), "") && (config == "" || len(name) < len(config)) {
			config = name
		}
	}
	installed := map[string]bool{}
	for _, name := range f.all {
		dir := path.Dir(name)
		if path.Base(name) != "package.json" || f.ignored(dir) || f.excluded(dir, cargoID(dir)) {
			continue
		}
		var pkg struct{ Scripts, Dependencies, DevDependencies map[string]string }
		manifest := f.read(name)
		if json.Unmarshal([]byte(JSONText(manifest)), &pkg) != nil { // P226: refused, not skipped, so its lint and typecheck cannot go silently absent
			if f.unread == nil {
				f.unread = fmt.Errorf("%s cannot be read, so its lint and typecheck would not run: fix the JSON", name)
			}
			continue
		}
		at, lock, _ := f.above(dir, "pnpm-lock.yaml")
		has := func(dep string) bool { return pkg.Dependencies[dep]+pkg.DevDependencies[dep] != "" }
		cmd := either(pkg.Scripts["lint"] != "", "pnpm run lint", "")
		for _, own := range lintConfigs {
			if cmd == "" && has(own.dep) && slices.ContainsFunc(strings.Fields(own.files), func(file string) bool { return f.files[path.Join(dir, file)] }) {
				cmd = own.cmd
			}
		}
		shared := config != "" && !sharedDone && has("@rightkit/lint")
		types := either(pkg.Scripts["typecheck"] != "", "pnpm run typecheck", either(has("typescript") && f.files[path.Join(dir, "tsconfig.json")], "pnpm exec tsc --noEmit", ""))
		if lock == "" || cmd+types == "" && !shared {
			continue
		}
		if types != "" && !strings.Contains(manifest, `"workspace:`) { // a package beside it has its types only once built: its own build checks these
			checks = append(checks, outCheck{Lint: true, ID: f.unique("types-" + cargoID(dir)), Dir: dirOf(dir), Reads: []string{"."}, Cmd: types})
		}
		if cmd != "" {
			checks = append(checks, outCheck{Lint: true, ID: f.unique("lint-" + cargoID(dir)), Dir: dirOf(dir), Reads: []string{"."}, Cmd: cmd})
		}
		if shared {
			sharedDone = true
			checks = append(checks, outCheck{Lint: true, ID: f.unique("lint-rightkit"), Dir: dirOf(dir), Reads: []string{"."},
				Cmd: "pnpm exec rightkit-lint check --root " + relative(dir, path.Dir(config))})
		}
		if !installed[at] {
			installed[at] = true
			reads := []string{path.Join(at, "package.json"), lock}
			for _, more := range []string{"pnpm-workspace.yaml", ".npmrc"} {
				if f.files[path.Join(at, more)] {
					reads = append(reads, path.Join(at, more))
				}
			}
			installs = append(installs, outStep{Cmd: "pnpm " + either(at == ".", "", "--dir "+at+" ") + lintInstall, Reads: reads})
		}
	}
	return checks, installs
}

// RightKitReady is whether dir's package.json pins @rightkit/release 0.6.120 or later (an rc counts), the release whose build-app and
// web-build the gate derives (R5); an older app keeps its own package step. A workspace or link spec is RightKit's own.
func RightKitReady(read func(string) string, dir string) bool { return rightKitFrom(read, dir, 0) }

// rightKitFrom is the same from release candidate rc of 0.6.120 on.
func rightKitFrom(read func(string) string, dir string, rc int) bool {
	var pkg struct{ Dependencies, DevDependencies map[string]string }
	_ = json.Unmarshal([]byte(read(path.Join(dir, "package.json"))), &pkg)
	v := strings.TrimLeft(either(pkg.DevDependencies["@rightkit/release"] != "", pkg.DevDependencies, pkg.Dependencies)["@rightkit/release"], "^~>=v ")
	var a, b, c int
	if n, _ := fmt.Sscanf(v, "%d.%d.%d", &a, &b, &c); n < 3 { // P227: only a spec that is not a version (workspace, link, file) is ready
		return strings.HasPrefix(v, "workspace:") || strings.HasPrefix(v, "link:") || strings.HasPrefix(v, "file:")
	}
	have := rc // no candidate: the release itself
	_, _ = fmt.Sscanf(v, "0.6.120-rc.%d", &have)
	return a > 0 || b > 6 || b == 6 && (c > 120 || c == 120 && have >= rc)
}

// releaseSteps builds the app crate (Tauri, or release_app) unsigned into its "app" output from its right-release.config's folder, installing it unless the setup does.
func (f *finder) releaseSteps(id, dir, crate string, setup []any, wanted bool) (steps []any, reads []string) {
	at, config, flag := f.above(dir, rightKitConfigs...)
	if config == "" || !RightKitReady(f.read, at) || !wanted && !f.files[path.Join(crate, "tauri.conf.json")] { // the app's crate (a Tauri one, or named by release_app), not another crate of its workspace
		return nil, nil
	}
	if f.apps == nil {
		f.apps = map[string][]string{}
	}
	f.apps[at] = append(f.apps[at], id)
	install, deps, web := "pnpm "+flag+"install --frozen-lockfile && ", "", false
	for _, step := range setup {
		s, _ := step.(outStep)
		install = either(s.Cmd == "pnpm "+flag+"install --frozen-lockfile", "", install)
		web = web || s.Cmd == "pnpm "+flag+"exec right-release web-build"
		if strings.HasSuffix(s.Cmd, " install --frozen-lockfile") && len(s.Outputs) == 1 && path.Base(s.Outputs[0]) == "node_modules" {
			deps = path.Dir(s.Outputs[0])
		}
	}
	// The setup installed and web-built the app (RK_GATE_* hand-off): build-app's prepare skips both, not rewriting setup's outputs.
	cfg, win, posix := relative(dir, at), "", ""
	if web && deps != "" {
		win = `set RK_GATE_WEB_BUILT=%CD%\` + strings.ReplaceAll(cfg, "/", `\`) + `&& set RK_GATE_DEPS_INSTALLED=%CD%\` + strings.ReplaceAll(deps, "/", `\`) + "&& "
		posix = `export RK_GATE_WEB_BUILT="$PWD/` + cfg + `" RK_GATE_DEPS_INSTALLED="$PWD/` + deps + `" && `
	}
	for _, sys := range rightKitSystems {
		steps = append(steps, outStep{Cmd: either(sys[1] == "windows", win, posix) + install + "pnpm " + flag + "exec right-release build-app --platform " + sys[0],
			Systems: []string{sys[1]}, Outputs: []string{"app"}})
	}
	return steps, []string{config, path.Join(at, "package.json")}
}

// journeySteps builds, per system, the release-critical journeys whose adapter builds this crate (--manifest-path, else the
// manifest's folder), naming each id, into its outputs (journeys/<id>), where right-release qa reads them back.
func (f *finder) journeySteps(dir, crate string) (setup, build []any, reads []string) {
	at, manifest, flag := f.above(dir, "journeys.toml")
	doc, err := parseTOML(f.read(manifest))
	critical, list, adapters := map[any]string{}, []any(nil), map[any]string{}
	if manifest != "" && err != nil {
		f.unread = fmt.Errorf("%s cannot be read, so its journeys would not be built: %v", manifest, err)
	} else if manifest != "" {
		list, _ = doc["journey"].([]any)
		all, _ := doc["adapter"].([]any)
		for _, item := range all {
			a, _ := item.(map[string]any)
			argv, _ := a["build"].([]any)
			adapters[a["name"]] = at
			for i, arg := range argv {
				if v, ok := strings.CutPrefix(fmt.Sprint(arg), "--manifest-path="); ok || arg == "--manifest-path" && i+1 < len(argv) {
					adapters[a["name"]] = path.Dir(path.Join(at, either(ok, v, fmt.Sprint(argv[min(i+1, len(argv)-1)]))))
				}
			}
		}
	}
	for _, item := range list { // P228: a misspelt platform is refused, not dropped: mac is not a name the journeys use
		j, _ := item.(map[string]any)
		platforms, _ := j["platforms"].([]any)
		for _, system := range platforms {
			if !slices.Contains(journeySystems, fmt.Sprint(system)) && f.unread == nil {
				f.unread = fmt.Errorf("%s: journey %v names the platform %v, which is none of %s", manifest, j["id"], system, strings.Join(journeySystems, ", "))
			}
		}
	}
	for _, item := range list {
		if j, ok := item.(map[string]any); ok && j["release_critical"] == true && adapters[j["adapter"]] == crate {
			systems, _ := j["platforms"].([]any)
			for _, system := range systems {
				critical[system] += " --id " + fmt.Sprint(j["id"])
			}
		}
	}
	for _, sys := range rightKitSystems {
		if ids := critical[sys[1]]; ids != "" {
			build = append(build, outStep{Cmd: "pnpm " + flag + "exec right-release journeys-build --manifest journeys.toml" + ids, Systems: []string{sys[1]}, Outputs: []string{"journeys"}})
		}
	}
	if lock := path.Join(at, "pnpm-lock.yaml"); len(build) > 0 && f.files[lock] {
		setup = []any{outStep{Cmd: "pnpm " + flag + "install --frozen-lockfile", Reads: []string{path.Join(at, "package.json"), lock},
			Outputs: []string{path.Join(relative(dir, at), "node_modules")}}}
	}
	return setup, build, either(len(build) > 0, []string{manifest}, nil)
}

// mayBeTest is what a test or a macro that writes tests looks like, in an attribute or a macro's name and not in a string. Anything like one counts.
// Doc examples do not: they have a step of their own. A file named by its path is read too, wherever it is.
var (
	mayBeTest = regexp.MustCompile(`(?m)#!?\[(?:[^\]"]|"[^"]*")*?test|^[^/"\n]*?\w*(?:test|quickcheck)\w*!\s*[({\[]|\binclude!`)
	pathOf    = regexp.MustCompile(`#!?\[(?:[^\]"]|"[^"]*")*?\bpath\s*=\s*(?:"([^"]*\.rs)")?`)
)

// hasTests is whether a crate can have a test. The main crate of eight apps has none, and each build compiled the whole app a second time to run
// nothing: 228 of the 907 seconds of ViewRight's build on the Dell (23 December 2026).
func (f *finder) hasTests(crate, manifest string) bool {
	return strings.Contains(manifest, "[[test]]") || strings.Contains(manifest, "../") && strings.Contains(manifest, ".rs") || slices.ContainsFunc(f.rustOf(crate), func(name string) bool {
		return strings.HasPrefix(name, path.Join(crate, "tests")+"/") || f.testIn(crate, name)
	})
}

// pathsIn is every `path = "..."` of a manifest, taken out of it once: each crate follows all it needs, so one manifest was taken apart as often as
// it has crates above it, 3.6 s of every plan of RightKit (P009, 26 December 2026).
func (f *finder) pathsIn(manifest string) []string {
	values, known := f.paths[manifest]
	if !known {
		for _, m := range pathValue.FindAllStringSubmatch(tomlText(f.read(manifest)), -1) {
			values = append(values, m[1])
		}
		if f.paths == nil {
			f.paths = map[string][]string{}
		}
		f.paths[manifest] = values
	}
	return values
}

// rustOf is a crate's own .rs files, in the order of f.all. owner is asked once for each file, when the index is first used.
func (f *finder) rustOf(crate string) []string {
	if f.rust == nil {
		f.rust = map[string][]string{}
		for _, name := range f.all {
			if strings.HasSuffix(name, ".rs") {
				owner := f.owner(name)
				f.rust[owner] = append(f.rust[owner], name)
			}
		}
	}
	return f.rust[crate]
}

func (f *finder) testIn(crate, name string) bool {
	text := f.read(name)
	if !strings.Contains(text, "test") && !strings.Contains(text, "quickcheck") && !strings.Contains(text, "include!") && !strings.Contains(text, "path") {
		return false // neither pattern can match without one of these words, and both are slow (P009)
	}
	return mayBeTest.MatchString(text) || slices.ContainsFunc(pathOf.FindAllStringSubmatch(text, -1), func(m []string) bool {
		to := path.Join(path.Dir(name), m[1])
		return !f.files[to] || f.owner(to) != crate && (pathOf.MatchString(f.read(to)) || mayBeTest.MatchString(f.read(to)))
	})
}

// named is what a crate's sources and build script name beyond it, scanned once for all the crates that reach it.
func (f *finder) named(crate string) []string {
	if out, ok := f.names[crate]; ok {
		return out
	}
	out := []string{}
	for _, name := range f.rustOf(crate) {
		src := f.read(name)
		if strings.Contains(src, "include_") { // the word the expression needs: the expression runs only where it is
			for _, m := range included.FindAllStringSubmatch(src, -1) {
				out = append(out, f.inside(path.Join(path.Dir(name), m[1]))...)
			}
		}
		if path.Base(name) == "build.rs" && strings.Contains(src, "rerun-if-changed") {
			for _, m := range rerunPath.FindAllStringSubmatch(src, -1) {
				if !strings.Contains(m[1], "OUT_DIR") {
					out = append(out, f.inside(path.Join(path.Dir(name), m[1]))...)
				}
			}
		}
	}
	f.names[crate] = out
	return out
}

// packages is a Cargo workspace's crates as folder and package name: the root's own package, then each member its [workspace] names and does not exclude. Each is its own
// gate workspace (Adrian, 18 December 2026: "The individual crates should be their own workspace").
func (f *finder) packages(dir string) (out [][2]string) {
	body := tomlText(f.read(path.Join(dir, "Cargo.toml")))
	if pkg, ok := section(body, "package"); ok {
		out = append(out, [2]string{dir, packageName(pkg)})
	}
	table, _ := section(body, "workspace")
	skip := map[string]bool{dir: true}
	if m := excludeList.FindStringSubmatch(table); m != nil {
		for _, q := range quoted.FindAllStringSubmatch(m[1], -1) {
			skip[path.Join(dir, q[1])] = true
		}
	}
	if m := memberList.FindStringSubmatch(table); m != nil {
		for _, pattern := range quoted.FindAllStringSubmatch(m[1], -1) {
			for _, name := range f.all {
				crate := path.Dir(name)
				if ok, _ := path.Match(path.Join(dir, pattern[1], "Cargo.toml"), name); ok && !skip[crate] {
					skip[crate] = true
					if pkg, ok := section(tomlText(f.read(name)), "package"); ok {
						out = append(out, [2]string{crate, packageName(pkg)})
					}
				}
			}
		}
	}
	return out
}

// section is the body of a manifest's [name] table; packageName is the name a [package] table gives.
func section(body, name string) (string, bool) {
	if m := regexp.MustCompile(`(?s)(?:^|\n)\s*\[\s*` + name + `\s*\]\s*?\n(.*?)(?:\n\s*\[[A-Za-z"]|$)`).FindStringSubmatch(body); m != nil {
		return m[1], true
	}
	return "", false
}

func packageName(pkg string) string {
	if m := regexp.MustCompile(`(?m)^\s*name\s*=\s*"([^"]+)"`).FindStringSubmatch(pkg); m != nil {
		return m[1]
	}
	return ""
}

// inside is the committed file or folder a path names, when it is inside the repository.
func (f *finder) inside(p string) []string {
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || !f.committed(p) || p == ".git" || strings.HasPrefix(p, ".git/") {
		return nil
	}
	return []string{p}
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

func (b tauriBundle) all() []string {
	list := append([]string{}, b.ExternalBin...)
	var names []string
	if json.Unmarshal(b.Resources, &names) == nil {
		return append(list, names...)
	}
	var table map[string]string
	_ = json.Unmarshal(b.Resources, &table)
	for from := range table {
		list = append(list, from)
	}
	sort.Strings(list)
	return list
}

// tauri gives the setup steps that make a Tauri app's frontend, and what the Rust build also reads: its bundled
// files and a frontend the commit already holds.
func (f *finder) tauri(ws *outWS, over *wsConf, visited []string) (setup []any, reads []string, err error) {
	dir, conf := visited[0], ""
	candidates := []string{path.Join(dir, "tauri.conf.json"), path.Join(dir, "src-tauri", "tauri.conf.json")}
	for _, crate := range visited {
		candidates = append(candidates, path.Join(crate, "tauri.conf.json"))
	}
	for _, candidate := range candidates {
		if f.files[candidate] {
			conf = candidate
			break
		}
	}
	if conf == "" {
		return nil, nil, nil
	}
	var c tauriConf
	if err := json.Unmarshal([]byte(f.read(conf)), &c); err != nil {
		return nil, nil, fmt.Errorf("%s: %v", conf, err)
	}
	base := path.Dir(conf)
	bundle := c.Bundle
	if len(bundle.all()) == 0 {
		bundle = c.Tauri.Bundle
	}
	for _, entry := range bundle.all() {
		reads = append(reads, f.inside(path.Join(base, strings.SplitN(entry, "*", 2)[0]))...)
	}
	fe := ""
	if parent := path.Dir(base); path.Base(base) == "src-tauri" && f.files[path.Join(parent, "package.json")] {
		fe = parent
	} else if f.files[path.Join(base, "package.json")] {
		fe = base
	} else if f.files[path.Join(dir, "package.json")] {
		fe = dir
	}
	dist := c.Build.FrontendDist + c.Build.DistDir
	if fe == "" || dist == "" || strings.Contains(dist, "://") || over.noAutoSetup {
		return nil, reads, nil
	}
	distRepo := path.Join(base, dist)
	if f.committed(distRepo) {
		return nil, append(reads, distRepo), nil
	}
	lockFile := path.Join(fe, "pnpm-lock.yaml")
	if !f.files[lockFile] {
		return nil, reads, nil
	}
	relFE := relative(ws.Dir, fe)
	prefix, flag := "", ""
	if relFE != "." {
		prefix, flag = relFE+"/", "--dir "+relFE+" "
	}
	installReads := []string{path.Join(fe, "package.json"), lockFile}
	if wsYaml := path.Join(fe, "pnpm-workspace.yaml"); f.files[wsYaml] {
		installReads = append(installReads, wsYaml)
	}
	var pkg struct{ Scripts map[string]string }
	_ = json.Unmarshal([]byte(f.read(path.Join(fe, "package.json"))), &pkg)
	namesGate := func(script string) bool {
		return strings.Contains(script, "rightkit-host-gate") || strings.Contains(script, "rightkit-gate") || strings.HasPrefix(script, "gate ")
	}
	sb := strings.TrimSpace(pkg.Scripts["build"])
	vite := "pnpm " + flag + "exec vite build"
	if pb := strings.TrimSpace(pkg.Scripts["prebuild"]); pb != "" && !namesGate(pb) { // P229: a declared codegen hook runs before vite, as pnpm's own build would run it
		vite = "pnpm " + flag + "run prebuild && " + vite
	}
	build := either(sb != "" && !namesGate(sb), "pnpm "+flag+"run build", vite)
	var root []any // a release app's frontend is right-release web-build's, as build-app's prepare runs it, from its config's installed folder
	if at, _, rflag := f.above(ws.Dir, rightKitConfigs...); at != "" && RightKitReady(f.read, at) {
		build = "pnpm " + rflag + "exec right-release web-build"
		if at != fe && f.files[path.Join(at, "pnpm-lock.yaml")] {
			root = []any{outStep{Cmd: "pnpm " + rflag + "install --frozen-lockfile", Outputs: []string{path.Join(relative(ws.Dir, at), "node_modules")},
				Reads: collapse([]string{path.Join(at, "package.json"), path.Join(at, "pnpm-lock.yaml"), path.Join(at, "pnpm-workspace.yaml")})}}
		}
	}
	skip := func(name string) bool {
		switch name {
		case "src-tauri", "qa-e2e", "qa", "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", ".git", ".github", ".gate.toml", "gate.json",
			".gitignore", "node_modules", "dist", "target", "docs":
			return true
		}
		return strings.HasSuffix(name, ".md")
	}
	var frontend []string
	for _, entry := range f.topLevel(fe, skip) {
		if !f.holdsCargo(entry) {
			frontend = append(frontend, entry)
		}
	}
	return append(root,
		outStep{Cmd: "pnpm " + flag + "install --frozen-lockfile", Reads: collapse(installReads), Outputs: []string{prefix + "node_modules"}},
		outStep{Cmd: build, Reads: collapse(frontend), Outputs: []string{relative(ws.Dir, distRepo)}},
	), reads, nil
}

// holdsCargo is whether a folder (or file) is a Cargo manifest, or has one inside it.
func (f *finder) holdsCargo(entry string) bool {
	for name := range f.files {
		if path.Base(name) == "Cargo.toml" && (name == entry || strings.HasPrefix(name, entry+"/")) {
			return true
		}
	}
	return false
}

// JSONText is a manifest's text as JSON reads it: a byte order mark is not JSON, so it is left off (A20-2). Discovery and the
// standard's install check both read package.json through this one function.
func JSONText(text string) string {
	return strings.TrimPrefix(text, "\ufeff")
}
