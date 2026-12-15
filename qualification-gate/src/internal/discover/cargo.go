package discover

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

var toolConfigs = []string{"rust-toolchain.toml", "clippy.toml", ".clippy.toml", "rustfmt.toml", ".rustfmt.toml"}

// cargoWorkspace fills a Cargo workspace from its manifests: every crate it compiles (its members and what they
// reach by path), what each reads, and its Tauri frontend. It returns what `cargo fmt` and the lock check read.
func (f *finder) cargoWorkspace(ws *outWS, over *wsConf) (fmtReads, lockReads []string, err error) {
	dir := ws.Dir
	if !f.files[path.Join(dir, "Cargo.toml")] {
		return nil, nil, fmt.Errorf("there is no Cargo.toml in %s", dir)
	}
	queue, seen := []string{dir}, map[string]bool{dir: true}
	var visited []string
	isMember := map[string]bool{}
	hasLib := false
	reads, lock := []string{}, []string{path.Join(dir, "Cargo.toml")}
	extra := []string{} // what a source file or a build script names beyond its crate
	has := func(p string) bool { return f.committed(p) }
	all := sortedKeys(f.files)
	for len(queue) > 0 {
		crate := queue[0]
		queue = queue[1:]
		visited = append(visited, crate)
		manifest := path.Join(crate, "Cargo.toml")
		body := tomlText(f.read(manifest))
		if crate == dir && strings.Contains(body, "[package]") {
			isMember[crate] = true
		}
		if isMember[crate] && (f.files[path.Join(crate, "src/lib.rs")] || strings.Contains(body, "[lib]")) {
			hasLib = true
		}
		lock = append(lock, manifest)
		if crate != "." {
			reads = append(reads, crate)
		} else {
			reads = append(reads, "Cargo.toml")
			for _, name := range []string{"Cargo.lock", "src", "build.rs", "tests", "benches", "examples"} {
				if has(name) {
					reads = append(reads, name)
				}
			}
			for _, m := range pathValue.FindAllStringSubmatch(body, -1) { // a target's source, outside src/
				if p := path.Clean(m[1]); strings.HasSuffix(p, ".rs") && !strings.HasPrefix(p, "../") && has(p) {
					reads = append(reads, strings.SplitN(p, "/", 2)[0])
				}
			}
		}
		visit := func(target string, member bool) {
			if target = path.Clean(target); f.files[path.Join(target, "Cargo.toml")] {
				if member {
					isMember[target] = true
				}
				if !seen[target] {
					seen[target] = true
					queue = append(queue, target)
				}
			}
		}
		if m := memberList.FindStringSubmatch(body); m != nil {
			for _, pattern := range quoted.FindAllStringSubmatch(m[1], -1) {
				for _, name := range all {
					if ok, _ := path.Match(path.Join(crate, pattern[1], "Cargo.toml"), name); ok {
						visit(path.Dir(name), crate == dir)
					}
				}
			}
		}
		for _, m := range pathValue.FindAllStringSubmatch(body, -1) {
			if target := path.Join(crate, m[1]); !strings.HasSuffix(m[1], ".rs") && target != ".." && !strings.HasPrefix(target, "../") {
				visit(target, false)
			}
		}
		for _, name := range all {
			if !strings.HasSuffix(name, ".rs") || (crate != "." && !strings.HasPrefix(name, crate+"/")) || f.owner(name) != crate {
				continue
			}
			src := f.read(name)
			for _, m := range included.FindAllStringSubmatch(src, -1) {
				extra = append(extra, f.inside(path.Join(path.Dir(name), m[1]))...)
			}
			if path.Base(name) == "build.rs" {
				for _, m := range rerunPath.FindAllStringSubmatch(src, -1) {
					if !strings.Contains(m[1], "OUT_DIR") {
						extra = append(extra, f.inside(path.Join(path.Dir(name), m[1]))...)
					}
				}
			}
		}
	}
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
	fmtReads = collapse(append([]string{}, reads...))
	reads = append(reads, extra...)
	setup, more, err := f.tauri(ws, over, visited)
	if err != nil {
		return nil, nil, err
	}
	reads = collapse(append(append(reads, more...), over.extraReads...))
	ws.Reads, ws.OnePass = reads, over.onePass
	harness := strings.HasSuffix(ws.ID, "-e2e") || strings.HasSuffix(ws.Dir, "e2e") || strings.HasSuffix(ws.Dir, "qa/steps")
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
	clippyCmd := "cargo clippy --workspace" + feat + " --all-targets --locked --release -- -D warnings"
	noRunCmd := "cargo test --workspace" + feat + " --locked --release --no-run " + targets
	if harness {
		noRunCmd = "cargo test --workspace" + feat + " --locked --release --no-run"
	}
	buildCmd := "cargo build --workspace" + feat + " --locked --release"
	runCmd := "cargo test --workspace" + feat + " --locked --release --no-fail-fast " + targets
	b := wrap(clippyCmd, noRunCmd)
	if over.onePass {
		b = wrap(noRunCmd)
	}
	tests := wrap(runCmd)
	if harness { // compiled here, run against the installed app elsewhere
		tests = []any{}
	}
	ws.Setup, ws.B, ws.Build = stage(over, "setup", setup), stage(over, "b", b), stage(over, "build", wrap(buildCmd))
	ws.Package, ws.Tests = stage(over, "package", nil), stage(over, "tests", tests)
	if len(ws.Setup) == 0 {
		ws.Setup = nil
	}
	return fmtReads, collapse(lock), nil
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
	dir, conf := ws.Dir, ""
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
	relFE := relative(dir, fe)
	prefix, flag := "", ""
	if relFE != "." {
		prefix, flag = relFE+"/", "--dir "+relFE+" "
	}
	installReads := []string{path.Join(fe, "package.json"), lockFile}
	if wsYaml := path.Join(fe, "pnpm-workspace.yaml"); f.files[wsYaml] {
		installReads = append(installReads, wsYaml)
	}
	build := "pnpm " + flag + "exec vite build"
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal([]byte(f.read(path.Join(fe, "package.json"))), &pkg) == nil {
		if sb := strings.TrimSpace(pkg.Scripts["build"]); sb != "" &&
			!strings.Contains(sb, "rightkit-host-gate") &&
			!strings.Contains(sb, "rightkit-gate") &&
			!strings.HasPrefix(sb, "gate ") {
			build = "pnpm " + flag + "run build"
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
	return []any{
		outStep{Cmd: "pnpm " + flag + "install --frozen-lockfile", Reads: collapse(installReads), Outputs: []string{prefix + "node_modules"}},
		outStep{Cmd: build, Reads: collapse(frontend), Outputs: []string{relative(dir, distRepo)}},
	}, reads, nil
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
