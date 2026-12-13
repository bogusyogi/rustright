package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// A random Rust repository for the lab, made from one seed.
//
// Every world has the shapes the gate has met in real work, in small: two workspaces that share a crate, a
// procedural macro, a build script that reads a folder and a variable, sometimes a build script that watches a
// local stamp, a doctest, a crate used only by another's tests, a feature, an example, an integration test, a package
// made by a native tool, and a folder of documents no step reads.
//
// Each crate has a number. A program prints the sum of the numbers of everything it is built from, so what a
// program prints says which sources it was built from. That is how the lab tells a stale program from a fresh one.

type crate struct {
	WS       string   `json:"ws"`
	Kind     string   `json:"kind"`
	Uses     []string `json:"uses"`
	TestsUse []string `json:"tests_use"`
}

type world struct {
	rng          *rand.Rand
	root         string
	crates       map[string]*crate
	order        []string // the crates in the order they were made: the order they are written in
	watchesStamp bool
	two          bool
	layers       [][]string
	shared       string
	vendored     map[string][]string
}

var ownNumber = regexp.MustCompile(`(const OWN: u64 = )(\d+);`)

func pick(rng *rand.Rand, from []string) string { return from[rng.Intn(len(from))] }

// sample is n of them, in a random order.
func sample(rng *rand.Rand, from []string, n int) []string {
	out := append([]string{}, from...)
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out[:n]
}

func uniqueSorted(names []string) []string {
	seen, out := map[string]bool{}, []string{}
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func newWorld(rng *rand.Rand, root string) *world {
	w := &world{rng: rng, root: root, crates: map[string]*crate{}, vendored: map[string][]string{}}
	w.watchesStamp = rng.Float64() < 0.4
	w.two = rng.Float64() < 0.7
	w.add("mac", "app", "macro", nil, nil)
	w.add("codegen", "app", "gen", nil, nil)
	special := []string{"mac", "codegen"}
	if w.watchesStamp {
		w.add("stamp", "app", "stamp", nil, nil)
		special = append(special, "stamp")
	}
	w.add("helper", "app", "lib", nil, nil)  // used only by tuse's tests
	w.add("shell_ui", "app", "ui", nil, nil) // embeds what the setup step generates
	for depth := 1; depth <= 3; depth++ {
		count := 2 + rng.Intn(2)
		if depth == 3 {
			count = 1 + rng.Intn(2)
		}
		var names []string
		for i := 0; i < count; i++ {
			name := fmt.Sprintf("l%d_%c", depth, "abc"[i])
			below := special
			if depth > 1 {
				below = w.layers[len(w.layers)-1]
			}
			uses := sample(rng, below, 1+rng.Intn(min(2, len(below))))
			if depth == 2 && rng.Float64() < 0.3 {
				uses = append(uses, pick(rng, special))
			}
			w.add(name, "app", "lib", uniqueSorted(uses), nil)
			names = append(names, name)
		}
		w.layers = append(w.layers, names)
	}
	w.add("doc_l", "app", "doc", []string{pick(rng, w.layers[0])}, nil)
	w.add("tuse", "app", "lib", []string{pick(rng, w.layers[1])}, []string{"helper"})
	w.add("app", "app", "bin", uniqueSorted(append(append([]string{}, w.layers[2]...), "doc_l", "shell_ui", pick(rng, w.layers[0]))), nil)
	w.shared = pick(rng, w.layers[1])
	if w.two {
		w.add("t_lib", "tools", "lib", []string{w.shared, "mac"}, nil)
		w.add("t_bin", "tools", "bin", []string{"t_lib"}, nil)
	}
	// Two crates that come from a registry, not from the repository: the same compiled unit wherever they are
	// built, unless the features asked differ.
	w.vendored[w.layers[0][0]] = []string{`vend_a = "1"`, `vend_b = "1"`}
	if w.two {
		second := `vend_b = "1"`
		if rng.Float64() < 0.3 {
			second = `vend_b = { version = "1", features = ["more"] }`
		}
		w.vendored["t_lib"] = []string{`vend_a = "1"`, second}
	}
	return w
}

func (w *world) add(name, ws, kind string, uses, testsUse []string) {
	w.crates[name] = &crate{ws, kind, append([]string{}, uses...), append([]string{}, testsUse...)}
	w.order = append(w.order, name)
}

func (w *world) names() []string {
	out := append([]string{}, w.order...)
	sort.Strings(out)
	return out
}

func (w *world) folder(name string) string { return w.crates[name].WS + "/crates/" + name }

func (w *world) workspaces() []string {
	if w.two {
		return []string{"app", "tools"}
	}
	return []string{"app"}
}

// users is name and every crate built from it, by any kind of dependency.
func (w *world) users(name string) map[string]bool {
	seen, todo := map[string]bool{}, []string{name}
	for len(todo) > 0 {
		n := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		for other, c := range w.crates {
			for _, dep := range append(append([]string{}, c.Uses...), c.TestsUse...) {
				if dep == n {
					todo = append(todo, other)
				}
			}
		}
	}
	return seen
}

func (w *world) put(rel, text string) {
	path := filepath.Join(w.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(labBroke{err.Error()})
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		panic(labBroke{err.Error()})
	}
}

func (w *world) pathTo(user, dep string) string {
	if w.crates[user].WS == w.crates[dep].WS {
		return "../" + dep
	}
	return "../../../" + w.folder(dep)
}

func (w *world) term(dep string) string {
	if w.crates[dep].Kind == "macro" {
		return "mac::seed!()"
	}
	return dep + "::weight()"
}

func (w *world) write() {
	rng := w.rng
	w.put("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	w.put("docs/notes.md", "# Notes\n\nNo step reads this folder.\n")
	w.put(".gitignore", "target/\ndist/\n")
	w.put("app/web/src/one.txt", fmt.Sprintf("screen %d\n", rng.Intn(1000)))
	w.put("app/web/src/two.txt", "panel\n")
	w.put("app/web/bundle.sh", bundleSh)
	w.put("app/web/bundle.cmd", strings.ReplaceAll(bundleCmd, "\n", "\r\n"))
	// The registry stands beside the repository, at one place for every copy of the commit, as Cargo's own
	// registry folder does. Cargo compiles a crate again when the path to its source differs.
	registry := filepath.ToSlash(filepath.Join(filepath.Dir(w.root), "registry"))
	w.put(".cargo/config.toml", "[source.crates-io]\nreplace-with = \"vendored\"\n\n[source.vendored]\ndirectory = \""+registry+"\"\n")
	for _, vend := range [][2]string{{"vend_a", ""}, {"vend_b", "\n[features]\nmore = []\n"}} {
		w.put("../registry/"+vend[0]+"-1.0.0/Cargo.toml", "[package]\nname = \""+vend[0]+"\"\nversion = \"1.0.0\"\nedition = \"2021\"\n"+vend[1])
		w.put("../registry/"+vend[0]+"-1.0.0/.cargo-checksum.json", "{\"files\":{}}\n")
	}
	w.put("../registry/vend_a-1.0.0/src/lib.rs", fmt.Sprintf("pub fn weight() -> u64 {\n    %d\n}\n", 1+rng.Intn(9)))
	w.put("../registry/vend_b-1.0.0/build.rs", vendBuild)
	w.put("../registry/vend_b-1.0.0/src/lib.rs", "include!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n\npub fn weight() -> u64 {\n"+
		"    if cfg!(feature = \"more\") {\n        MADE + 100\n    } else {\n        MADE\n    }\n}\n")
	for _, ws := range w.workspaces() {
		w.put(ws+"/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/*\"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	}
	for _, name := range w.order {
		c, base := w.crates[name], w.folder(name)
		own := 2 + rng.Intn(89)
		deps, dev := "", ""
		for _, d := range c.Uses {
			deps += d + " = { path = \"" + w.pathTo(name, d) + "\" }\n"
		}
		for _, line := range w.vendored[name] {
			deps += line + "\n"
		}
		for _, d := range c.TestsUse {
			dev += d + " = { path = \"" + w.pathTo(name, d) + "\" }\n"
		}
		manifest := "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\npublish = false\n"
		if c.Kind == "macro" {
			manifest += "\n[lib]\nproc-macro = true\n"
		}
		if c.Kind == "bin" && name == "app" {
			manifest += "\n[features]\ndefault = []\nloud = []\n"
		}
		if deps != "" {
			manifest += "\n[dependencies]\n" + deps
		}
		if dev != "" {
			manifest += "\n[dev-dependencies]\n" + dev
		}
		w.put(base+"/Cargo.toml", manifest)
		terms := []string{"OWN"}
		for _, d := range c.Uses {
			terms = append(terms, w.term(d))
		}
		if w.vendored[name] != nil {
			terms = append(terms, "vend_a::weight()", "vend_b::weight()")
		}
		total := strings.Join(terms, " + ")
		switch c.Kind {
		case "macro":
			w.put(base+"/src/lib.rs", fmt.Sprintf("use proc_macro::TokenStream;\n\nconst OWN: u64 = %d;\n\n#[proc_macro]\npub fn seed(_input: TokenStream) -> TokenStream {\n"+
				"    format!(\"{OWN}u64\").parse().unwrap()\n}\n", own))
		case "gen":
			w.put(base+"/data/one.txt", fmt.Sprintf("%d\n", 1+rng.Intn(50)))
			w.put(base+"/data/two.txt", fmt.Sprintf("%d\n", 1+rng.Intn(50)))
			w.put(base+"/build.rs", genBuild)
			w.put(base+"/src/lib.rs", "include!(concat!(env!(\"OUT_DIR\"), \"/gen.rs\"));\n\npub fn weight() -> u64 {\n    GEN\n}\n")
		case "stamp":
			w.put(base+"/stamp.txt", "1\n")
			w.put(base+"/build.rs", `fn main() {
    println!("cargo:rerun-if-changed=stamp.txt");
    let stamp = std::fs::read_to_string("stamp.txt").unwrap();
    println!("cargo:rustc-env=LAB_STAMP={}",stamp.len());
}
`)
			w.put(base+"/src/lib.rs", fmt.Sprintf("pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    OWN + env!(\"LAB_STAMP\").parse::<u64>().unwrap()\n}\n", own))
		case "ui":
			w.put(base+"/src/lib.rs", fmt.Sprintf("pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n"+
				"    OWN + include_str!(\"../../../web/dist/bundle.txt\").len() as u64\n}\n", own))
		case "doc":
			w.put(base+"/src/lib.rs", fmt.Sprintf("pub const OWN: u64 = %d;\n\n/// One more than `n`.\n///\n/// ```\n/// assert_eq!(doc_l::plus(1), 2);\n/// ```\n"+
				"pub fn plus(n: u64) -> u64 {\n    n + 1\n}\n\npub fn weight() -> u64 {\n    plus(%s)\n}\n", own, total))
		default:
			body := fmt.Sprintf("pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    %s\n}\n", own, total)
			if name == "app" {
				body = fmt.Sprintf("pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    let base = %s;\n"+
					"    if cfg!(feature = \"loud\") {\n        base + 1000\n    } else {\n        base\n    }\n}\n", own, total)
			}
			if len(c.TestsUse) > 0 || rng.Float64() < 0.5 {
				extra := ""
				for _, d := range c.TestsUse {
					extra += " + " + d + "::weight()"
				}
				body += "\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn weighs() {\n        assert!(super::weight()" + extra + " > 0);\n    }\n}\n"
			}
			w.put(base+"/src/lib.rs", body)
		}
		if c.Kind == "bin" {
			w.put(base+"/src/main.rs", "fn main() {\n    println!(\"{}\", "+name+"::weight());\n}\n")
		}
		if name == "app" {
			w.put(base+"/examples/show.rs", "fn main() {\n    println!(\"show {}\", app::weight());\n}\n")
			w.put(base+"/tests/it.rs", "#[test]\nfn runs() {\n    assert!(app::weight() > 0);\n}\n")
		}
	}
	w.put("app/pack.cmake", packScript)
}

type labStep struct {
	Cmd     string   `json:"cmd"`
	Reads   []string `json:"reads,omitempty"`
	Outputs []string `json:"outputs,omitempty"`
	Systems []string `json:"systems,omitempty"`
}

// here says whether a step is for the system the lab runs on, as the gate reads "systems".
func (s labStep) here() bool {
	system := map[string]string{"darwin": "macos"}[runtime.GOOS]
	if system == "" {
		system = runtime.GOOS
	}
	for _, name := range s.Systems {
		if name == system {
			return true
		}
	}
	return len(s.Systems) == 0
}

type labSpace struct {
	ID      string     `json:"id"`
	Dir     string     `json:"dir"`
	Reads   []string   `json:"reads"`
	Setup   []labStep  `json:"setup,omitempty"`
	B       []string   `json:"b"`
	Build   []string   `json:"build"`
	Package []labStep  `json:"package,omitempty"`
	Tests   []string   `json:"tests"`
	all     [][]string // every command in the order plain Cargo runs them: setup, b, build, package, tests
}

// steps is the step list, as the app standard says an app writes it.
func (w *world) steps() (map[string]any, []labSpace) {
	const flags = "--workspace --locked --offline --release"
	checks := []map[string]any{{"id": "standard", "standard": true}}
	var spaces []labSpace
	for _, ws := range w.workspaces() {
		reads := []string{"app", ".cargo"}
		if ws != "app" {
			reads = []string{"tools", "app/crates", ".cargo"}
		}
		checks = append(checks,
			map[string]any{"id": ws + "-format", "cmd": "cargo fmt --all -- --check", "dir": ws, "reads": reads},
			map[string]any{"id": ws + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1 --no-deps", "dir": ws, "reads": reads})
		space := labSpace{ID: ws, Dir: ws, Reads: reads,
			B:     []string{"cargo clippy " + flags + " --all-targets -- -D warnings", "cargo test " + flags + " --no-run", "cargo test " + flags + " --doc"},
			Build: []string{"cargo build " + flags, "cargo build " + flags + " --examples"},
			Tests: []string{"cargo test " + flags + " --no-fail-fast --lib --bins --tests"}}
		if ws == "app" {
			space.Package = []labStep{{Cmd: "cmake -P pack.cmake", Outputs: []string{"package"}}}
			// the frontend's build is not a native build tool: those run only in a step that may compile
			space.Setup = []labStep{
				{Cmd: "sh web/bundle.sh", Reads: []string{"app/web"}, Outputs: []string{"web/dist"}, Systems: []string{"linux", "macos"}},
				{Cmd: "web\\bundle.cmd", Reads: []string{"app/web"}, Outputs: []string{"web/dist"}, Systems: []string{"windows"}}}
		}
		for _, s := range space.Setup {
			if s.here() {
				space.all = append(space.all, []string{s.Cmd})
			}
		}
		space.all = append(space.all, space.B, space.Build)
		for _, s := range space.Package {
			space.all = append(space.all, []string{s.Cmd})
		}
		space.all = append(space.all, space.Tests)
		spaces = append(spaces, space)
	}
	return map[string]any{"env": []string{"LAB_FLAVOUR"}, "checks": checks, "workspaces": spaces}, spaces
}

func (w *world) dump() string {
	raw, _ := json.MarshalIndent(map[string]any{"crates": w.crates, "shared": w.shared, "watches_stamp": w.watchesStamp}, "", " ")
	return string(raw)
}

// bump changes a crate's number: an edit to its source.
func (w *world) bump(name string) {
	kind := w.crates[name].Kind
	if kind == "ui" && w.rng.Float64() < 0.6 { // an edit to the frontend's source, not the crate's
		path := filepath.Join(w.root, "app", "web", "src", "one.txt")
		old, _ := os.ReadFile(path)
		w.put("app/web/src/one.txt", string(old)+"more\n")
		return
	}
	if kind == "stamp" {
		rel := w.folder(name) + "/stamp.txt"
		old, err := os.ReadFile(filepath.Join(w.root, filepath.FromSlash(rel)))
		if err != nil {
			panic(labBroke{err.Error()})
		}
		w.put(rel, string(old)+"1\n")
		return
	}
	if kind == "gen" {
		rel := w.folder(name) + "/data/one.txt"
		old, _ := os.ReadFile(filepath.Join(w.root, filepath.FromSlash(rel)))
		n, _ := strconv.Atoi(strings.TrimSpace(string(old)))
		w.put(rel, fmt.Sprintf("%d\n", n+1))
		return
	}
	rel := w.folder(name) + "/src/lib.rs"
	raw, _ := os.ReadFile(filepath.Join(w.root, filepath.FromSlash(rel)))
	m := ownNumber.FindSubmatchIndex(raw)
	if m == nil {
		panic(labBroke{"no number to change in " + rel})
	}
	n, _ := strconv.Atoi(string(raw[m[4]:m[5]]))
	w.put(rel, string(raw[:m[4]])+strconv.Itoa(n+1)+string(raw[m[5]:]))
}

const vendBuild = `use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    fs::write(Path::new(&env::var("OUT_DIR").unwrap()).join("made.rs"), "pub const MADE: u64 = 7;\n").unwrap();
}
`

const genBuild = `use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=data");
    println!("cargo:rerun-if-env-changed=LAB_FLAVOUR");
    let mut names: Vec<_> = fs::read_dir("data").unwrap().map(|e| e.unwrap().path()).collect();
    names.sort();
    let mut sum: u64 = 0;
    for path in names {
        sum += fs::read_to_string(&path).unwrap().trim().parse::<u64>().unwrap();
    }
    sum += env::var("LAB_FLAVOUR").map(|v| v.len() as u64).unwrap_or(0);
    let out = Path::new(&env::var("OUT_DIR").unwrap()).join("gen.rs");
    fs::write(out, format!("pub const GEN: u64 = {sum};\n")).unwrap();
}
`

const packScript = `# The package: the app program and what it prints, made by a native tool.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/app" "${target}/release/app.exe")
if(NOT binary)
  message(FATAL_ERROR "no app in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
execute_process(COMMAND ${binary} OUTPUT_FILE "${target}/package/weight.txt" RESULT_VARIABLE failed)
if(failed)
  message(FATAL_ERROR "app failed: ${failed}")
endif()
`

// The setup step: what a frontend build does, in small. It writes the bundle only when its content changes, as a
// careful build tool does. A script for each kind of shell, named in the step list by its systems.
const bundleSh = `mkdir -p web/dist
cat web/src/*.txt > web/.bundle.new
if cmp -s web/.bundle.new web/dist/bundle.txt; then
  rm web/.bundle.new
else
  mv web/.bundle.new web/dist/bundle.txt
fi
`

const bundleCmd = `@echo off
if not exist web\dist mkdir web\dist
copy /b web\src\*.txt web\.bundle.new >nul
fc /b web\.bundle.new web\dist\bundle.txt >nul 2>&1
if errorlevel 1 (move /y web\.bundle.new web\dist\bundle.txt >nul) else (del web\.bundle.new)
`
