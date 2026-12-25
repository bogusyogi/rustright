package discover

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// kv is a repository as alternating file names and contents.
func kv(pairs ...string) map[string]string {
	files := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		files[pairs[i]] = pairs[i+1]
	}
	return files
}

func repo(files map[string]string) (map[string]bool, func(string) string) {
	set := map[string]bool{}
	for name := range files {
		set[name] = true
	}
	return set, func(rel string) string { return files[rel] }
}

// run discovers a repository and decodes the step list it made.
func run(t *testing.T, files map[string]string) (doc map[string]any, source string, found bool) {
	t.Helper()
	set, read := repo(files)
	plan, source, found, err := Discover(set, read)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if found {
		if err := json.Unmarshal([]byte(plan), &doc); err != nil {
			t.Fatalf("the plan is not JSON: %v\n%s", err, plan)
		}
	}
	return doc, source, found
}

func strs(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		} else if m, ok := item.(map[string]any); ok {
			out = append(out, m["cmd"].(string))
		}
	}
	return out
}

func workspace(t *testing.T, doc map[string]any, id string) map[string]any {
	t.Helper()
	for _, w := range doc["workspaces"].([]any) {
		if m := w.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("no workspace %q in %v", id, doc["workspaces"])
	return nil
}

func checkIDs(doc map[string]any) (ids []string) {
	for _, c := range doc["checks"].([]any) {
		ids = append(ids, c.(map[string]any)["id"].(string))
	}
	return ids
}

func checkOf(t *testing.T, doc map[string]any, id string) map[string]any {
	t.Helper()
	for _, c := range doc["checks"].([]any) {
		if m := c.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("no check %q in %v", id, checkIDs(doc))
	return nil
}

func wantIn(t *testing.T, what string, list []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(list, w) {
			t.Errorf("%s lacks %q: %v", what, w, list)
		}
	}
}

func wantOut(t *testing.T, what string, list []string, not ...string) {
	t.Helper()
	for _, n := range not {
		if slices.Contains(list, n) {
			t.Errorf("%s holds %q: %v", what, n, list)
		}
	}
}

const pkg = "[package]\nname = \"x\"\nversion = \"0.1.0\"\n"

// named is a crate's manifest: in one Cargo workspace every package has its own name, and it is the crate's workspace id.
func named(name string) string { return strings.Replace(pkg, `"x"`, `"`+name+`"`, 1) }

func rustRepo() map[string]string {
	return kv(
		"Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\", \"crates/*\"]\nexclude = [\"crates/ffi\"]\n",
		"Cargo.lock", "# lock\n",
		"rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n",
		"core/Cargo.toml", named("rk-core"),
		"core/src/lib.rs", "pub fn f() {}\n\n#[test]\nfn t() {}\n",
		"crates/log/Cargo.toml", named("rk-log"),
		"crates/log/src/lib.rs", "\n",
		"crates/ffi/Cargo.toml", named("rk-ffi"),
		"app/Cargo.toml", named("app")+"[dependencies]\ncore = { path = \"../core\" }\n",
		"app/src/main.rs", "fn main() {}\n\n#[test]\nfn t() {}\n",
		"docs/readme.md", "docs\n")
}

func TestPureRustWorkspaceNeedsNoGateJSON(t *testing.T) {
	doc, source, found := run(t, rustRepo())
	if !found || source != "native-manifests" {
		t.Fatalf("found=%v source=%q", found, source)
	}
	// One gate workspace for each crate, named by its package; the virtual root is none, and Cargo's exclude is honoured.
	var ids []string
	for _, w := range doc["workspaces"].([]any) {
		ids = append(ids, w.(map[string]any)["id"].(string))
	}
	if !slices.Equal(ids, []string{"app", "rk-core", "rk-log"}) {
		t.Fatalf("workspaces = %v", ids)
	}
	ws := workspace(t, doc, "app")
	reads := strs(ws["reads"])
	wantIn(t, "reads", reads, "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "app", "core")
	wantOut(t, "reads", reads, ".", "", "docs", "crates/log", "crates")
	if core := strs(workspace(t, doc, "rk-core")["reads"]); slices.Contains(core, "app") || !slices.Contains(core, "core") {
		t.Errorf("rk-core reads %v: a crate is keyed on itself and what it reaches, never on a crate that uses it", core)
	}
	if got := strs(ws["b"]); len(got) != 2 || !strings.Contains(got[0], "cargo clippy -p app --all-targets --no-deps") || !strings.Contains(got[1], "cargo test -p app --locked --release --no-run") {
		t.Errorf("b = %v", got)
	}
	if got := strs(ws["build"]); len(got) != 1 || got[0] != "cargo build -p app --locked --release" {
		t.Errorf("build = %v", got)
	}
	if got := strs(ws["tests"]); len(got) != 1 || !strings.Contains(got[0], "--no-fail-fast") {
		t.Errorf("tests = %v", got)
	}
	if ids := checkIDs(doc); !slices.Equal(ids, []string{"standard", "fmt-app", "fmt-rk-core", "fmt-rk-log", "lock-root"}) {
		t.Errorf("checks = %v", ids)
	}
	if c := checkOf(t, doc, "standard"); c["standard"] != true || len(c) != 2 {
		t.Errorf("the standard check is %v", c)
	}
	fmtReads, lockReads := strs(checkOf(t, doc, "fmt-rk-core")["reads"]), strs(checkOf(t, doc, "lock-root")["reads"])
	wantIn(t, "fmt reads", fmtReads, "core", "rust-toolchain.toml")
	wantOut(t, "fmt reads", fmtReads, "docs", ".")
	wantIn(t, "lock reads", lockReads, "Cargo.toml", "Cargo.lock", "app/Cargo.toml", "core/Cargo.toml", "rust-toolchain.toml")
	if cmd := checkOf(t, doc, "lock-root")["cmd"]; cmd != "cargo metadata --locked --offline --format-version 1" {
		t.Errorf("lock cmd = %v", cmd)
	}
}

func TestDeterministic(t *testing.T) {
	set, read := repo(rustRepo())
	first, _, _, _ := Discover(set, read)
	for i := 0; i < 20; i++ {
		if again, _, _, _ := Discover(set, read); again != first {
			t.Fatal("two runs on the same files differ")
		}
	}
}

func TestTauriFrontendBelowSrcTauri(t *testing.T) {
	doc, _, found := run(t, kv(
		"hub/package.json", `{"scripts":{"build":"vite build"}}`,
		"hub/pnpm-lock.yaml", "lock\n",
		"hub/index.html", "<p>\n",
		"hub/src/main.ts", "\n",
		"hub/README.md", "\n",
		"hub/qa/steps.ts", "\n",
		"hub/src-tauri/Cargo.toml", pkg,
		"hub/src-tauri/Cargo.lock", "\n",
		"hub/src-tauri/src/main.rs", "fn main() {}\n",
		"hub/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"},"bundle":{"resources":["res/*"]}}`,
		"hub/src-tauri/res/a.txt", "\n"))
	if !found {
		t.Fatal("not found")
	}
	ws := workspace(t, doc, "hub")
	if ws["dir"] != "hub/src-tauri" {
		t.Fatalf("dir = %v", ws["dir"])
	}
	setup := ws["setup"].([]any)
	install, build := setup[0].(map[string]any), setup[1].(map[string]any)
	if install["cmd"] != "pnpm --dir .. install --frozen-lockfile" || !slices.Equal(strs(install["outputs"]), []string{"../node_modules"}) ||
		!slices.Equal(strs(install["reads"]), []string{"hub/package.json", "hub/pnpm-lock.yaml"}) {
		t.Errorf("install = %v", install)
	}
	if build["cmd"] != "pnpm --dir .. run build" || !slices.Equal(strs(build["outputs"]), []string{"../dist"}) {
		t.Errorf("build = %v", build)
	}
	frontend := strs(build["reads"])
	wantIn(t, "frontend reads", frontend, "hub/package.json", "hub/pnpm-lock.yaml", "hub/index.html", "hub/src")
	wantOut(t, "frontend reads", frontend, "hub/src-tauri", "hub/qa", "hub/README.md")
	wantIn(t, "reads", strs(ws["reads"]), "hub/src-tauri")
}

func TestTauriFrontendAtTheWorkspace(t *testing.T) {
	doc, _, _ := run(t, kv(
		"tauri-app-next/Cargo.toml", "[workspace]\nmembers = [\"src-tauri\"]\n",
		"tauri-app-next/Cargo.lock", "\n",
		"tauri-app-next/package.json", `{"scripts":{}}`,
		"tauri-app-next/pnpm-lock.yaml", "\n",
		"tauri-app-next/index.html", "\n",
		"tauri-app-next/vite.config.ts", "\n",
		"tauri-app-next/src/App.tsx", "\n",
		"tauri-app-next/src-tauri/Cargo.toml", named("hr-app"),
		"tauri-app-next/src-tauri/src/main.rs", "fn main() {}\n",
		"tauri-app-next/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
		"tauri-app-next/qa-e2e/Cargo.toml", pkg,
		"tauri-app-next/qa-e2e/Cargo.lock", "\n",
		"tauri-app-next/qa-e2e/src/main.rs", "fn main() {}\n"))
	ws := workspace(t, doc, "hr-app")
	if ws["dir"] != "tauri-app-next" {
		t.Fatalf("dir = %v: a crate runs in its Cargo workspace", ws["dir"])
	}
	setup := ws["setup"].([]any)
	install, build := setup[0].(map[string]any), setup[1].(map[string]any)
	if install["cmd"] != "pnpm install --frozen-lockfile" || !slices.Equal(strs(install["outputs"]), []string{"node_modules"}) {
		t.Errorf("install = %v", install)
	}
	if build["cmd"] != "pnpm exec vite build" || !slices.Equal(strs(build["outputs"]), []string{"dist"}) {
		t.Errorf("build = %v", build)
	}
	wantIn(t, "frontend reads", strs(build["reads"]), "tauri-app-next/index.html", "tauri-app-next/src", "tauri-app-next/vite.config.ts")
	wantOut(t, "frontend reads", strs(build["reads"]), "tauri-app-next/src-tauri", "tauri-app-next/qa-e2e")
	harness := workspace(t, doc, "tauri-app-next-qa-e2e")
	if tests, has := harness["tests"].([]any); !has || len(tests) != 0 {
		t.Errorf("a compile-only harness has tests: [] (%v)", harness["tests"])
	}
}

func TestCommittedFrontendNeedsNoSetup(t *testing.T) {
	doc, _, _ := run(t, kv(
		"src-tauri/Cargo.toml", pkg,
		"src-tauri/Cargo.lock", "\n",
		"src-tauri/src/main.rs", "\n",
		"src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
		"package.json", "{}",
		"pnpm-lock.yaml", "\n",
		"dist/index.html", "\n"))
	ws := workspace(t, doc, "src-tauri")
	if ws["setup"] != nil {
		t.Errorf("setup = %v", ws["setup"])
	}
	wantIn(t, "reads", strs(ws["reads"]), "dist", "src-tauri")
}

// Rust compiles a file of another crate as its own by #[path], include! and the manifest's folder: rightkit-ledger, Prana's Windows app, Ward and MailRight do, and a
// change there kept their pass (audits of 25 December 2026). What such a file pulls in counts too.
func TestCodeTakenFromAnotherCrateIsRead(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", "[workspace]\nmembers = [\"app\", \"other\"]\n",
		"Cargo.lock", "\n",
		"app/Cargo.toml", named("app"),
		"app/src/lib.rs", "#[path = \"../../other/src/hook.rs\"]\nmod hook;\n#[path = \"own.rs\"]\nmod own;\n// #[path = \"../../../out.rs\"]\n#[cfg_attr(windows, path = \"../../shared/win.rs\")]\nmod sys;\nconst R: &str = include_str!(r\"../../shared/raw.txt\");\nconst H: &str = include_str!(r#\"../../shared/hash.txt\"#);\n#[path = r\"../../shared/rawmod.rs\"]\nmod rawmod;\ninclude!(\"../../shared/table.rs\");\ninclude!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n",
		"app/src/own.rs", "const T: &str = include_str!(concat!(env!(\"CARGO_MANIFEST_DIR\"), \"/../shared/words.txt\"));\n",
		"other/Cargo.toml", named("other"),
		"other/src/lib.rs", "pub fn o() {}\n",
		"other/src/unused.rs", "\n",
		"other/src/hook.rs", "#[path = \"deeper.rs\"]\nmod deeper;\nmod plain;\n",
		"other/src/deeper.rs", "include!(\"hook.rs\");\n", // a circle ends
		"other/src/plain.rs", "\n",
		"other/src/hook/plain.rs", "\n",
		"shared/table.rs", "const B: &[u8] = include_bytes!(\"table.bin\");\n",
		"shared/table.bin", "x\n",
		"shared/win.rs", "\n",
		"shared/raw.txt", "\n",
		"shared/hash.txt", "\n",
		"shared/rawmod.rs", "\n",
		"shared/words.txt", "x\n",
		"shared/unused.txt", "x\n"))
	reads := strs(workspace(t, doc, "app")["reads"])
	wantIn(t, "reads", reads, "app", "other/src/hook.rs", "other/src/deeper.rs", "other/src/plain.rs", "shared/table.rs", "shared/table.bin", "shared/words.txt", "shared/win.rs", "shared/raw.txt", "shared/hash.txt", "shared/rawmod.rs")
	wantOut(t, "reads", reads, "other", "other/src/lib.rs", "other/src/unused.rs", "shared", "shared/unused.txt")
	if other := strs(workspace(t, doc, "other")["reads"]); slices.ContainsFunc(other, func(r string) bool { return strings.HasPrefix(r, "shared") || r == "app" }) {
		t.Errorf("the crate it is taken from reads: %v", other)
	}
}

// Discovery read all 8,352 Rust files of RightKit to find the 394 that name another file: 4 of the 5 seconds before every command. It reads those it is told of.
func TestOnlySourcesThatNameAFileAreRead(t *testing.T) {
	files := kv(
		"Cargo.toml", "[workspace]\nmembers = [\"app\", \"other\"]\n",
		"Cargo.lock", "\n",
		"app/Cargo.toml", named("app")+"[lib]\ntest = false\n",
		"app/src/lib.rs", "include!(\"../../other/src/taken.rs\");\n",
		"other/Cargo.toml", named("other")+"[lib]\ntest = false\n",
		"other/src/lib.rs", "pub fn o() {}\n",
		"other/src/taken.rs", "mod below;\n",
		"other/src/below.rs", "\n")
	for i := range 40 {
		files[fmt.Sprintf("app/src/m%d.rs", i)] = "pub fn f() {}\n"
	}
	set, read := repo(files)
	count := map[string]int{}
	counted := func(rel string) string { count[rel]++; return read(rel) }
	whole, _, _, err := Discover(set, read)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	told, _, _, err := Discover(set, counted, func() map[string]bool { asked++; return map[string]bool{"app/src/lib.rs": true} })
	if err != nil || told != whole || asked != 1 {
		t.Fatalf("the plan is another one when it is told (asked %d times): %v", asked, err)
	}
	mods := 0
	for name, n := range count {
		if strings.Contains(name, "/src/m") {
			mods++
		}
		if n != 1 {
			t.Errorf("%s was read %d times", name, n)
		}
	}
	if mods != 0 || count["app/src/lib.rs"] != 1 || count["other/src/taken.rs"] != 1 {
		t.Errorf("%d files that name nothing were read: %v", mods, count)
	}
	if blind, _, _, err := Discover(set, read, func() map[string]bool { return nil }); err != nil || blind != whole {
		t.Errorf("when Git gave no answer every file is read: %v", err)
	}
}

// A crate read every local crate of the root's [workspace.dependencies], used or not: in Ember an edit of one of 33 reran them all. It reads those it reaches.
func TestACrateReadsTheInheritedCratesItReaches(t *testing.T) {
	files := kv(
		"Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n[workspace.dependencies]\nmid = { path = \"crates/mid\" }\nutil = { path = \"crates/util\", version = \"1\" }\n"+
			"short = { package = \"long-name\", path = \"crates/long\" }\ntabled = { path = \"crates/tabled\" }\nunused = { path = \"crates/unused\" }\nutil-extra = { path = \"crates/extra\" }\n"+
			"[workspace.dependencies.apart]\npath = \"crates/apart\"\n[patch.crates-io]\nserde = { path = \"vendored/serde\" }\n",
		"Cargo.lock", "\n",
		"vendored/serde/Cargo.toml", named("serde"),
		"crates/app/Cargo.toml", named("app")+"[dependencies]\nmid.workspace = true\nshort = { workspace = true }\n# unused = { workspace = true }\n")
	for name, body := range map[string]string{"mid": "[dependencies]\nutil = { workspace = true, features = [\"x\"] }\n[dev-dependencies.tabled]\nworkspace = true\n", "util": "", "long": "", "tabled": "", "unused": "", "extra": "", "apart": ""} {
		files["crates/"+name+"/Cargo.toml"] = named(either(name == "long", "long-name", name)) + body
	}
	for name := range files {
		if strings.HasSuffix(name, "/Cargo.toml") {
			files[path.Join(path.Dir(name), "src/lib.rs")] = "\n"
		}
	}
	doc, _, _ := run(t, files)
	reads := strs(workspace(t, doc, "app")["reads"])
	wantIn(t, "reads", reads, "crates/app", "crates/mid", "crates/util", "crates/long", "crates/tabled", "vendored/serde")
	wantOut(t, "reads", reads, "crates/unused", "crates/extra", "crates")
	wantOut(t, "util's reads", strs(workspace(t, doc, "util")["reads"]), "crates/mid", "crates/app", "crates/unused")
}

// A package.json that cannot be read was passed over, and its lint, its types and its build with it: fewer checks, and a pass.
func TestAPackageThatCannotBeReadIsRefused(t *testing.T) {
	files := kv("Cargo.toml", pkg, "Cargo.lock", "\n", "src/lib.rs", "\n", "pnpm-lock.yaml", "\n", "package.json", `{"scripts": {"lint": "eslint ."}}`)
	if _, _, found := run(t, files); !found {
		t.Fatal("no plan")
	}
	files["package.json"] = `{"scripts": {"lint": "eslint .",}}`
	set, read := repo(files)
	if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), "package.json cannot be read") {
		t.Errorf("a package.json with a comma too many: %v", err)
	}
	delete(files, "package.json")
	files["testdata/package.json"] = "not json" // a fixture may be broken on purpose
	set, read = repo(files)
	if _, _, _, err := Discover(set, read); err != nil {
		t.Errorf("a broken fixture: %v", err)
	}
}

// A Go module's local replace and its go.work name folders beside it, which are compiled into it.
func TestAGoModuleReadsTheFoldersItNames(t *testing.T) {
	doc, _, _ := run(t, kv(
		"tool/go.mod", "module t\n\ngo 1.25.3\n\nreplace example.com/x => ../x\n\nreplace (\n\texample.com/y v1.0.0 => ../y // near\n\texample.com/z => example.com/fork v1.2.0\n)\n",
		"tool/main.go", "package main\n", "tool/main_test.go", "package main\n", "x/go.mod", "module x\n", "x/x.go", "package x\n", "y/y.go", "package y\n", "z/z.go", "package z\n",
		"go.work", "go 1.25.3\n\nuse (\n\t./tool\n\t./w\n)\n", "w/go.mod", "module w\n\ngo 1.25.3\n", "w/w.go", "package w\n"))
	reads := strs(workspace(t, doc, "tool")["reads"])
	wantIn(t, "reads", reads, "tool", "x", "y", "w", "go.work")
	wantOut(t, "reads", reads, "z", ".")
}

// The folder's .cargo names registries, sources and patches: with another one the same lock file may no longer hold.
func TestALockCheckReadsCargosSettings(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", "[workspace]\nmembers = [\"app\"]\n",
		"Cargo.lock", "\n",
		".cargo/config.toml", "[net]\nretry = 3\n",
		"app/Cargo.toml", named("app"),
		"app/src/main.rs", "fn main() {}\n",
		"other/.cargo/config.toml", "[net]\nretry = 4\n"))
	reads := strs(checkOf(t, doc, "lock-root")["reads"])
	wantIn(t, "lock reads", reads, ".cargo", "Cargo.lock")
	wantOut(t, "lock reads", reads, "other", "other/.cargo")
}

func TestPathDependenciesIncludesAndBuildScripts(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", "[workspace]\nmembers = [\"app\"]\n",
		"Cargo.lock", "\n",
		"app/Cargo.toml", named("app")+"[dependencies]\nutil = { path = \"../shared/util\" } # comment with \"quotes\"\n",
		"app/build.rs", "fn main() { println!(\"cargo:rerun-if-changed=../proto/api.proto\"); println!(\"cargo::rerun-if-changed=.git/HEAD\"); println!(\"cargo:rerun-if-changed=gone.txt\"); }\n",
		"app/src/main.rs", "const B: &str = include_str!(\"../../assets/banner.txt\");\n",
		"shared/util/Cargo.toml", pkg,
		"shared/util/src/lib.rs", "pub fn u() {}\n",
		"shared/other/Cargo.toml", pkg,
		"assets/banner.txt", "hi\n",
		"proto/api.proto", "x\n"))
	ws := workspace(t, doc, "app")
	reads := strs(ws["reads"])
	wantIn(t, "reads", reads, "app", "shared/util", "assets/banner.txt", "proto/api.proto")
	wantOut(t, "reads", reads, "shared", "shared/other", ".git/HEAD", "app/gone.txt", "gone.txt")
	wantIn(t, "lock reads", strs(checkOf(t, doc, "lock-root")["reads"]), "app/Cargo.toml", "shared/util/Cargo.toml")
}

// Old gate's call-content tests: a crate that takes a path dependency from [workspace.dependencies] names no path of its own, and is still built again when it changes.
func TestADependencyInheritedFromTheWorkspaceIsRead(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", "[workspace]\nmembers = [\"app\", \"util\"]\n\n[workspace.dependencies]\nutil = { path = \"util\" }\n",
		"Cargo.lock", "\n",
		"app/Cargo.toml", named("app")+"[dependencies]\nutil = { workspace = true }\n",
		"app/src/lib.rs", "\n",
		"util/Cargo.toml", named("util"),
		"util/src/lib.rs", "\n"))
	wantIn(t, "reads", strs(workspace(t, doc, "app")["reads"]), "app", "util")
}

func TestRootPackageReadsItsFilesNotTheWholeRepository(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", pkg,
		"Cargo.lock", "\n",
		"src/main.rs", "fn main() {}\n",
		"build.rs", "fn main() {}\n",
		"tests/a.rs", "\n",
		"README.md", "\n",
		"docs/a.md", "\n"))
	reads := strs(workspace(t, doc, "root")["reads"])
	wantIn(t, "reads", reads, "Cargo.toml", "Cargo.lock", "src", "build.rs", "tests")
	wantOut(t, "reads", reads, ".", "", "docs", "README.md")
}

func TestGateTOMLOverrides(t *testing.T) {
	doc, source, found := run(t, kv(
		"Cargo.toml", "[workspace]\nmembers = [\"core\"]\n",
		"Cargo.lock", "\n",
		"core/Cargo.toml", named("core"),
		"core/src/lib.rs", "\n",
		"tools/Cargo.toml", pkg,
		"tools/Cargo.lock", "\n",
		"svc/go.mod", "module svc\n\ngo 1.25.3\n",
		"svc/main_test.go", "package main\n",
		"assets/a.txt", "\n",
		"docs/x.md", "\n",
		"scripts/docs.sh", "\n",
		".gate.toml", `# repository exceptions
env = ["SENTRY_DSN"]            # read by a build script
fingerprints = [
  "rustc --version",
]
exclude = ["tools"]
include_go = false

[ci]
workflow = "ci.yml"
ref = 'main'

[[check]]
id = "docs"
cmd = "sh scripts/docs.sh"
reads = ["docs", "scripts"]

[workspace.core]
one_pass = true
timeout_s = 1800
systems = ["macos", "linux"]
extra_reads = ["assets"]
extra_tests = [{ cmd = "cargo test --doc --locked --release", reads = ["core"], systems = ["linux"] }]
`))
	if !found || source != ".gate.toml" {
		t.Fatalf("found=%v source=%q", found, source)
	}
	if got := strs(doc["env"]); !slices.Equal(got, []string{"SENTRY_DSN"}) {
		t.Errorf("env = %v", got)
	}
	if got := strs(doc["fingerprints"]); !slices.Equal(got, []string{"rustc --version"}) {
		t.Errorf("fingerprints = %v", got)
	}
	if ci := doc["ci"].(map[string]any); ci["workflow"] != "ci.yml" || ci["ref"] != "main" {
		t.Errorf("ci = %v", ci)
	}
	if ids := checkIDs(doc); !slices.Equal(ids, []string{"standard", "fmt-core", "lock-root", "docs"}) {
		t.Errorf("checks = %v", ids)
	}
	if n := len(doc["workspaces"].([]any)); n != 1 {
		t.Errorf("%d workspaces: tools is excluded and Go is off", n)
	}
	ws := workspace(t, doc, "core")
	if got := strs(ws["b"]); len(got) != 1 || !strings.Contains(got[0], "--no-run") || ws["one_pass"] != true || ws["timeout_s"] != float64(1800) {
		t.Errorf("one_pass: b = %v ws = %v", got, ws)
	}
	if !slices.Equal(strs(ws["systems"]), []string{"macos", "linux"}) || !slices.Equal(strs(checkOf(t, doc, "fmt-core")["systems"]), []string{"macos", "linux"}) {
		t.Errorf("systems = %v", ws["systems"])
	}
	wantIn(t, "reads", strs(ws["reads"]), "assets", "core")
	if got := strs(ws["tests"]); len(got) != 2 || !strings.Contains(got[1], "--doc") {
		t.Errorf("tests = %v", got)
	}
}

func TestGateTOMLReplacesAStageAndDefinesWorkspaces(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", pkg,
		"Cargo.lock", "\n",
		"src/main.rs", "\n",
		"win/Cargo.toml", pkg,
		"win/src/main.rs", "#[test]\nfn t() {}\n",
		"web/package.json", "{}",
		".gate.toml", `
[workspace.root]
tests = []

[workspace."windows"]
dir = "win"
systems = ["windows"]
no_auto_setup = true

[[workspace.web.tests]]
cmd = "pnpm test"
reads = ["web"]

[workspace.web]
dir = "web"
kind = "node"
`))
	if tests, has := workspace(t, doc, "root")["tests"].([]any); !has || len(tests) != 0 {
		t.Errorf("tests = [] was not honoured: %v", workspace(t, doc, "root")["tests"])
	}
	win := workspace(t, doc, "windows")
	if win["dir"] != "win" || !slices.Equal(strs(win["systems"]), []string{"windows"}) || len(strs(win["b"])) != 2 {
		t.Errorf("windows = %v", win)
	}
	web := workspace(t, doc, "web")
	if web["kind"] != "node" || !slices.Equal(strs(web["tests"]), []string{"pnpm test"}) || !slices.Equal(strs(web["reads"]), []string{"web"}) {
		t.Errorf("web = %v", web)
	}
}

func TestForbiddenEnvIsRefused(t *testing.T) {
	for _, name := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_BUILD_DIR", "GATE_TARGET_DIR", "GATE_BUILD_DIR", "RUSTC_WRAPPER", "SCCACHE_DIR"} {
		set, read := repo(kv("Cargo.toml", pkg, "Cargo.lock", "\n", ".gate.toml", "env = [\""+name+"\"]\n"))
		if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("env %s: err = %v", name, err)
		}
	}
}

func TestOverrideOfACargoWorkspaceWithNoPackageNamesItsCrates(t *testing.T) {
	files := rustRepo()
	files[".gate.toml"] = "[workspace.root]\none_pass = true\n"
	set, read := repo(files)
	if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), "name the crate (rk-core, app, rk-log)") {
		t.Fatalf("an override of the crate-less root: %v", err)
	}
}

func TestStepsAtACratelessWorkspaceReadAllItsCrates(t *testing.T) {
	files := rustRepo()
	files[".gate.toml"] = "[workspace.tools]\ndir = \".\"\nkind = \"cargo\"\nbuild = [\"cargo build -p app\"]\n"
	doc, _, _ := run(t, files)
	wantIn(t, "tools reads", strs(workspace(t, doc, "tools")["reads"]), "app", "core", "crates/log")
}

// The main crate of eight apps has no test, and each build compiled the whole app a second time to run none (ViewRight, 23 December 2026).
// Whatever may be a test counts as one: a crate whose tests were missed would pass without them.
func TestACrateWithoutTestsCompilesNone(t *testing.T) {
	for source, want := range map[string]bool{
		"fn main() {}\n": false, "// the latest contest! (a test)\nfn attest() {}\n#[derive(Debug)]\nstruct A;\n": false,
		"#[test]\nfn t() {}\n": true, "#[tokio::test(flavor = \"multi_thread\")]\nasync fn t() {}\n": true, "#[cfg(\n    test\n)]\nmod t;\n": true, "#[cfg_attr(test, ignore)]\nfn f() {}\n": true,
		"#[rstest]\nfn t() {}\n": true, "proptest! {\n}\n": true, "quickcheck::quickcheck! {}\n": true, "make_tests!(a);\n": true, "include!(\"cases.rs\");\n": true,
		"#[path = \"../../shared.rs\"]\nmod shared;\n": true, "/// ```\n/// f();\n/// ```\npub fn f() {}\n": false,
		"#[serde(rename = \"latest\")]\nstruct A;\n": false, "#[cfg(all(feature = \"a\", test))]\nmod t;\n": true,
	} {
		doc, _, _ := run(t, kv("Cargo.toml", named("one"), "Cargo.lock", "\n", "src/lib.rs", source))
		ws := workspace(t, doc, "root")
		if got := len(strs(ws["b"])) == 2 && len(strs(ws["tests"])) == 1; got != want || !want && (len(strs(ws["b"])) != 1 || len(strs(ws["tests"])) != 0 || len(strs(ws["build"])) != 1) {
			t.Errorf("%q: tests found %v, want %v: %v", source, got, want, ws)
		}
	}
	split := kv("Cargo.toml", named("one"), "Cargo.lock", "\n", "src/lib.rs", "#[path = \"a_b.rs\"]\nmod b;\n", "src/a_b.rs", "\n")
	if doc, _, _ := run(t, split); len(strs(workspace(t, doc, "root")["tests"])) != 0 {
		t.Error("a module in a file of another name is not a test")
	}
	for name, files := range map[string]map[string]string{"a tests folder": kv("tests/a.rs", "fn main() {}\n"),
		"a test in a file it names": kv("src/lib.rs", "#[path = \"../shared/a.rs\"]\nmod a;\n", "shared/a.rs", "#[test]\nfn t() {}\n"), "a named test": kv("Cargo.toml", named("one")+"[[test]]\nname = \"a\"\npath = \"a.rs\"\n", "a.rs", "fn main() {}\n")} {
		all := kv("Cargo.toml", named("one"), "Cargo.lock", "\n", "src/lib.rs", "\n")
		maps.Copy(all, files)
		doc, _, _ := run(t, all)
		if ws := workspace(t, doc, "root"); len(strs(ws["tests"])) != 1 {
			t.Errorf("%s: %v", name, ws)
		}
	}
}

func TestDocTestsRunWithEachLibraryCratesCompile(t *testing.T) {
	files := rustRepo()
	files[".gate.toml"] = "doc_tests = true\n"
	doc, _, _ := run(t, files)
	if b := strs(workspace(t, doc, "rk-log")["b"]); len(b) != 2 || b[1] != "cargo test -p rk-log --locked --release --doc" {
		t.Errorf("b of a library crate with no other tests = %v", b)
	}
	if b := strs(workspace(t, doc, "rk-core")["b"]); len(b) != 2 || !strings.Contains(b[1], " --no-run ") { // Gate runs them with this step; a step of their own ran them twice
		t.Errorf("b of a library crate with tests = %v", b)
	}
	if b := strs(workspace(t, doc, "app")["b"]); len(b) != 2 {
		t.Errorf("a binary crate has doc tests: %v", b)
	}
}

func TestBadGateTOMLIsRefused(t *testing.T) {
	for _, bad := range [][2]string{
		{"bogus = 1\n", `unknown key "bogus"`},
		{"[workspace.root]\nspeed = 1\n", `unknown key "speed"`},
		{"[ci]\nworkflow = \"a.yml\"\nx = 1", `unknown key "x"`},
		{"[[check]]\nid = \"standard\"\ncmd = \"x\"\n", "gate's own"},
		{"[[check]]\nid = \"a\"\ncmd = \"x\"\nfoo = 1\n", `unknown key "foo"`},
		{"include_go = \"yes\"\n", "true or false"},
		{"env = [1]\n", "strings"},
		{"[workspace.ghost]\none_pass = true\n", "matches no discovered workspace"},
		{"[workspace.root]\nextra_reads = [\"nowhere\"]\n", "does not have"},
		{"env = [\"A\"\n", "line"},
	} {
		set, read := repo(kv("Cargo.toml", pkg, "Cargo.lock", "\n", ".gate.toml", bad[0]))
		if _, _, found, err := Discover(set, read); err == nil || found || !strings.Contains(err.Error(), bad[1]) {
			t.Errorf("%q: found=%v err=%v, want %q", bad[0], found, err, bad[1])
		}
	}
}

func TestToyRepositoriesAreNotFound(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"empty":        {},
		"docs only":    kv("README.md", "x\n"),
		"no lock file": kv("Cargo.toml", pkg, "src/main.rs", "\n"),
		"go, no tests": kv("go.mod", "module x\n\ngo 1.25.3\n", "main.go", "package main\n"),
		"ignored":      kv("vendor/x/Cargo.toml", pkg, "vendor/x/Cargo.lock", "\n", "target/Cargo.toml", pkg, "target/Cargo.lock", "\n"),
		"not a root":   kv("Cargo.toml", "# nothing\n", "Cargo.lock", "\n"),
	} {
		set, read := repo(files)
		if _, _, found, err := Discover(set, read); found || err != nil {
			t.Errorf("%s: found=%v err=%v", name, found, err)
		}
	}
}

func TestGoWorkspaces(t *testing.T) {
	doc, _, found := run(t, kv(
		"qa/go.mod", "module qa\n\ngo 1.25.3\n",
		"qa/a_test.go", "package qa\n",
		"qa/a.go", "package qa\n",
		"two/go.mod", "module two\n\ngo 1.25\n",
		"two/a_test.go", "package two\n",
		"pinned/go.mod", "module p\n\ngo 1.25\n",
		"pinned/a_test.go", "package p\n",
		".gate.toml", "[workspace.pinned]\ntoolchain = \"go1.25.7\"\n"))
	if !found {
		t.Fatal("not found")
	}
	qa := workspace(t, doc, "qa")
	if qa["kind"] != "go" || qa["toolchain"] != "go1.25.3" || !slices.Equal(strs(qa["reads"]), []string{"qa"}) ||
		!slices.Equal(strs(qa["tests"]), []string{"go vet ./...", "go test -count=1 -timeout=55m ./..."}) {
		t.Errorf("qa = %v", qa)
	}
	if workspace(t, doc, "pinned")["toolchain"] != "go1.25.7" {
		t.Errorf("pinned = %v", workspace(t, doc, "pinned"))
	}
	if n := len(doc["workspaces"].([]any)); n != 2 {
		t.Errorf("%d workspaces: a two-part go version names no exact toolchain", n)
	}
}

func TestIdsAreValidAndUnique(t *testing.T) {
	doc, _, _ := run(t, kv(
		"Cargo.toml", pkg,
		"Cargo.lock", "\n",
		"go.mod", "module r\n\ngo 1.25.3\n",
		"a_test.go", "package r\n",
		"my app/Cargo.toml", pkg,
		"my app/Cargo.lock", "\n"))
	seen := map[string]bool{}
	for _, w := range doc["workspaces"].([]any) {
		id := w.(map[string]any)["id"].(string)
		if !idPattern.MatchString(id) || seen[id] {
			t.Errorf("id %q is invalid or repeated", id)
		}
		seen[id] = true
	}
	if len(seen) != 3 {
		t.Errorf("ids = %v", seen)
	}
}

func TestTOMLReader(t *testing.T) {
	got, err := parseTOML("# c\na = \"x # not a comment\"\nb = 'lit\\eral'\nc = true\nd = -1_000\ne = [\n  \"p\", # one\n  \"q\",\n]\nf = { x = 1, y = [\"z\"] }\n\n[t.\"u.v\"]\nk = 1\n\n[[t.\"u.v\".list]]\nn = 1\n[[t.\"u.v\".list]]\nn = 2\n")
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(got)
	want := `{"a":"x # not a comment","b":"lit\\eral","c":true,"d":-1000,"e":["p","q"],"f":{"x":1,"y":["z"]},"t":{"u.v":{"k":1,"list":[{"n":1},{"n":2}]}}}`
	if string(out) != want {
		t.Errorf("got  %s\nwant %s", out, want)
	}
	for _, bad := range []string{"a = \n", "a = 1\na = 2\n", "[t]\n[t]\n", "a = \"\"\"x\n", "a = 1.\n", "a = 1.2.3\n", "a = 2026-12-25\n", "a = 1 2\n", "a = [1 2]\n", "= 1\n", "a = nope\n"} {
		if _, err := parseTOML(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A journeys.toml that cannot be read is refused, so what TOML allows in one must be read.
func TestTOMLReaderNumbersAndLongStrings(t *testing.T) {
	got, err := parseTOML("a = 1.5\nb = -2e3\nc = \"\"\"\none \\\n    two\nsays \"hi\"\"\"\"\nd = '''\nlit\\eral\n'''\ne = \"\"\n[[t]]\nn = 1_0.2_5\n")
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(got)
	if want := `{"a":1.5,"b":-2000,"c":"one two\nsays \"hi\"","d":"lit\\eral\n","e":"","t":[{"n":10.25}]}`; string(out) != want {
		t.Errorf("got  %s\nwant %s", out, want)
	}
}

func TestNoToolIsStarted(t *testing.T) {
	for _, name := range []string{"discover.go", "cargo.go", "gateconf.go", "toml.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if src := string(raw); strings.Contains(src, "os/exec") || strings.Contains(src, "exec.Command") {
			t.Errorf("%s starts a process: discovery only reads the text it is given", name)
		}
	}
}

func TestTauriSkipsGateWrapperBuildScript(t *testing.T) {
	for _, script := range []string{"rightkit-host-gate --to compile", "rightkit-gate --to compile", "gate run --to build"} {
		doc, _, found := run(t, kv(
			"apps/desk/src-tauri/Cargo.toml", pkg,
			"apps/desk/src-tauri/Cargo.lock", "\n",
			"apps/desk/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
			"apps/desk/package.json", `{"scripts":{"build":"`+script+`"}}`,
			"apps/desk/pnpm-lock.yaml", "lockfileVersion: '9.0'\n",
			"apps/desk/index.html", "<!doctype html>\n",
			"apps/desk/src/main.ts", "export {};\n"))
		if !found {
			t.Fatalf("%q: not found", script)
		}
		setup := workspace(t, doc, "apps-desk")["setup"].([]any)
		cmd := setup[1].(map[string]any)["cmd"].(string)
		if cmd != "pnpm --dir .. exec vite build" {
			t.Errorf("%q: setup[1].cmd = %q, want vite build (never recurse into a gate wrapper)", script, cmd)
		}
	}
}

func TestSetupReadsCommitSharedIDsAndSharedDir(t *testing.T) {
	cfg := `setup = ["echo hi", { cmd = "gen", outputs = ["out"], reads = ["a"], systems = ["linux"] }]
[[check]]
id = "c"
cmd = "one"
reads_commit = true
systems = ["macos", "linux"]
[[check]]
id = "c"
cmd = "two"
systems = ["windows"]
[workspace.host-tools]
dir = "."
kind = "cargo"
tests = ["cargo test -p host-tools"]
`
	doc, _, found := run(t, kv("Cargo.toml", pkg, "Cargo.lock", "\n", ".gate.toml", cfg))
	if !found {
		t.Fatal("not found")
	}
	if got := strs(doc["setup"]); !slices.Equal(got, []string{"echo hi", "gen"}) {
		t.Errorf("setup = %v", got)
	}
	n := 0
	for _, c := range doc["checks"].([]any) {
		m := c.(map[string]any)
		if m["id"] == "c" {
			n++
		}
		if m["cmd"] == "one" && m["reads_commit"] != true {
			t.Errorf("reads_commit missing: %v", m)
		}
	}
	if n != 2 {
		t.Errorf("shared-id checks = %d, want 2", n)
	}
	fmtN := 0
	for _, c := range doc["checks"].([]any) {
		if id, _ := c.(map[string]any)["id"].(string); strings.HasPrefix(id, "fmt-") || strings.HasPrefix(id, "lock-") {
			fmtN++
		}
	}
	if fmtN != 2 {
		t.Errorf("fmt/lock checks = %d, want 2 (only root's)", fmtN)
	}
	workspace(t, doc, "host-tools")

	for _, bad := range []string{
		"[[check]]\nid=\"c\"\ncmd=\"x\"\nsystems=[\"macos\"]\n[[check]]\nid=\"c\"\ncmd=\"y\"\nsystems=[\"macos\",\"windows\"]\n",
		"[[check]]\nid=\"c\"\ncmd=\"x\"\n[[check]]\nid=\"c\"\ncmd=\"y\"\nsystems=[\"windows\"]\n",
		"[workspace.second]\ndir = \".\"\n",
	} {
		set, read := repo(kv("Cargo.toml", pkg, "Cargo.lock", "\n", ".gate.toml", bad))
		if _, _, _, err := Discover(set, read); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// cargo fmt --all over a large workspace passes every file on one command line, past Windows' limit (os error 206):
// each crate gets its own fmt check, reading its own files and the shared configuration, never its path dependencies.
func TestEachCrateHasItsOwnFormatCheck(t *testing.T) {
	doc, _, _ := run(t, rustRepo())
	if ids := checkIDs(doc); !slices.Equal(ids, []string{"standard", "fmt-app", "fmt-rk-core", "fmt-rk-log", "lock-root"}) {
		t.Fatalf("checks = %v", ids)
	}
	app := checkOf(t, doc, "fmt-app")
	if app["cmd"] != "cargo fmt -p app -- --check" {
		t.Fatalf("fmt-app cmd = %v", app["cmd"])
	}
	reads := strs(app["reads"])
	wantIn(t, "fmt-app reads", reads, "app", "Cargo.toml", "rust-toolchain.toml")
	if slices.Contains(reads, "core") {
		t.Fatalf("fmt-app reads its path dependency core, which fmt-rk-core formats: %v", reads)
	}
	wantIn(t, "lock-root reads", strs(checkOf(t, doc, "lock-root")["reads"]), "app/Cargo.toml", "core/Cargo.toml", "crates/log/Cargo.toml")
}

// RightKit owns packaging and the release journeys build: discovery derives both from the app's files (R5 refuses them in
// .gate.toml). Only the Tauri crate packages, not the other crates of its Cargo workspace; each crate a release-critical
// journey's adapter builds gets a journeys step naming just its own ids, per system, so no two workspaces keep one journey.
func TestRightKitStepsDerived(t *testing.T) {
	doc, _, _ := run(t, kv(
		"app/package.json", `{"scripts":{"build":"vite build"},"devDependencies":{"@rightkit/release":"0.6.120"}}`,
		"app/pnpm-lock.yaml", "lock\n",
		"app/index.html", "<p>\n",
		"app/right-release.config.mjs", "export default {};\n",
		"app/journeys.toml", "[[adapter]]\nname = \"release\"\nbuild = [\"rustright\", \"cargo\", \"test\", \"--manifest-path\", \"qa-e2e/Cargo.toml\", \"--no-run\"]\n\n"+
			"[[journey]]\nid = \"J-1\"\nplatforms = [\"macos\"]\nadapter = \"release\"\nrelease_critical = true\n\n"+
			"[[journey]]\nid = \"J-2\"\nplatforms = [\"windows\"]\nadapter = \"release\"\nrelease_critical = false\n\n"+
			"[[adapter]]\nname = \"steps\"\nbuild = [\"rustright\", \"cargo\", \"test\", \"--manifest-path=qa/steps/Cargo.toml\", \"--no-run\"]\n\n"+
			"[[journey]]\nid = \"J-3\"\nplatforms = [\"macos\"]\nadapter = \"steps\"\nrelease_critical = true\n",
		"app/Cargo.toml", "[workspace]\nmembers = [\"src-tauri\", \"core\"]\n",
		"app/Cargo.lock", "\n",
		"app/src-tauri/Cargo.toml", named("app_shell"),
		"app/src-tauri/src/main.rs", "fn main() {}\n",
		"app/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
		"app/core/Cargo.toml", named("app_core"),
		"app/core/src/lib.rs", "\n",
		"app/qa-e2e/Cargo.toml", "[package]\nname = \"app-qa-e2e\"\nversion = \"0.1.0\"\n\n[workspace]\n",
		"app/qa-e2e/Cargo.lock", "\n",
		"app/qa-e2e/tests/release.rs", "\n",
		"app/qa/steps/Cargo.toml", "[package]\nname = \"steps\"\nversion = \"0.1.0\"\n\n[workspace]\n",
		"app/qa/steps/Cargo.lock", "\n",
		"app/qa/steps/src/lib.rs", "\n"))
	packages, journeys := map[string][]string{}, map[string][]map[string]any{}
	for _, w := range doc["workspaces"].([]any) {
		m := w.(map[string]any)
		id := m["id"].(string)
		if m["host_target"] != true { // right-release names the triple, so every Cargo workspace does: one layout, compiled once
			t.Errorf("%s: host_target = %v", id, m["host_target"])
		}
		if got := strs(m["package"]); got != nil {
			t.Errorf("nothing is derived in the package stage: %v", got)
		}
		for _, step := range m["build"].([]any) {
			if st, ok := step.(map[string]any); ok && strings.Contains(st["cmd"].(string), "build-app") {
				if !slices.Equal(strs(st["outputs"]), []string{"app"}) {
					t.Errorf("build-app outputs = %v, want [app]", st["outputs"])
				}
				packages[id] = append(packages[id], st["cmd"].(string))
			}
			if st, ok := step.(map[string]any); ok && strings.Contains(st["cmd"].(string), "journeys-build") {
				journeys[id] = append(journeys[id], st)
			}
		}
	}
	if len(packages) != 1 || !slices.Equal(packages["app_shell"], []string{`export RK_GATE_WEB_BUILT="$PWD/." RK_GATE_DEPS_INSTALLED="$PWD/." && pnpm exec right-release build-app --platform mac`,
		`set RK_GATE_WEB_BUILT=%CD%\.&& set RK_GATE_DEPS_INSTALLED=%CD%\.&& pnpm exec right-release build-app --platform win`}) {
		t.Errorf("only the Tauri crate packages: %v", packages)
	}
	wantIn(t, "app reads", strs(workspace(t, doc, "app_shell")["reads"]), "app/right-release.config.mjs")
	if len(journeys) != 2 {
		t.Fatalf("each adapter's crate builds its own journeys: %v", journeys)
	}
	for id, steps := range journeys {
		if want := "pnpm --dir ../.. exec right-release journeys-build --manifest journeys.toml --id J-3"; strings.HasSuffix(id, "steps") {
			if len(steps) != 1 || steps[0]["cmd"] != want {
				t.Errorf("qa/steps journeys = %v, want %q", steps, want)
			}
			continue
		}
		if len(steps) != 1 || steps[0]["cmd"] != "pnpm --dir .. exec right-release journeys-build --manifest journeys.toml --id J-1" ||
			!slices.Equal(strs(steps[0]["systems"]), []string{"macos"}) || !slices.Equal(strs(steps[0]["outputs"]), []string{"journeys"}) {
			t.Errorf("journeys = %v (windows has no release-critical journey, so no step)", steps)
		}
		e2e := workspace(t, doc, id)
		if e2e["dir"] != "app/qa-e2e" || !slices.Contains(strs(e2e["setup"]), "pnpm --dir .. install --frozen-lockfile") {
			t.Errorf("journeys workspace %s: dir %v, setup %v", id, e2e["dir"], strs(e2e["setup"]))
		}
		wantIn(t, "e2e reads", strs(e2e["reads"]), "app/journeys.toml")
	}
}

func TestRightKitPackageInstallsAFolderTheSetupDoesNot(t *testing.T) {
	doc, _, _ := run(t, kv(
		"package.json", `{"devDependencies":{"@rightkit/release":"0.6.120-rc.5"}}`,
		"pnpm-lock.yaml", "lock\n",
		"right-release.config.json", "{}\n",
		"crates/hub/Cargo.toml", pkg,
		"crates/hub/Cargo.lock", "\n",
		"crates/hub/src/main.rs", "fn main() {}\n",
		"crates/hub/tauri.conf.json", `{"build":{"frontendDist":"https://example.invalid"}}`))
	ws := workspace(t, doc, cargoID("crates/hub"))
	var got []string
	for _, step := range ws["build"].([]any) {
		if st, ok := step.(map[string]any); ok && strings.Contains(st["cmd"].(string), "build-app") {
			got = append(got, st["cmd"].(string))
		}
	}
	if len(got) != 2 || got[0] != "pnpm --dir ../.. install --frozen-lockfile && pnpm --dir ../.. exec right-release build-app --platform mac" {
		t.Errorf("build-app = %v", got)
	}
}

// A release app's frontend is built by right-release web-build in setup, and build-app is told so (RK_GATE_* hand-off), so its
// prepare does not rewrite node_modules and dist, the setup's outputs, and a rebuild of the commit reuses them (prana hub).
func TestRightKitReleaseAppHandsTheSetupToBuildApp(t *testing.T) {
	doc, _, _ := run(t, kv(
		"package.json", `{"devDependencies":{"@rightkit/release":"0.6.120-rc.5"}}`,
		"pnpm-lock.yaml", "lock\n",
		"right-release.config.mjs", "export default {}\n",
		"hub/package.json", "{}\n",
		"hub/pnpm-lock.yaml", "lock\n",
		"hub/index.html", "<html></html>\n",
		"hub/src-tauri/Cargo.toml", pkg,
		"hub/src-tauri/Cargo.lock", "\n",
		"hub/src-tauri/src/main.rs", "fn main() {}\n",
		"hub/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`))
	ws := workspace(t, doc, cargoID("hub/src-tauri"))
	setup := ws["setup"].([]any)
	if len(setup) != 3 {
		t.Fatalf("setup = %v", setup)
	}
	// the config's folder is installed first: web-build is its right-release, so a fresh snapshot has it before setup runs it
	root, install, web := setup[0].(map[string]any), setup[1].(map[string]any), setup[2].(map[string]any)
	if root["cmd"] != "pnpm --dir ../.. install --frozen-lockfile" || !slices.Equal(strs(root["outputs"]), []string{"../../node_modules"}) {
		t.Errorf("root install = %v", root)
	}
	if install["cmd"] != "pnpm --dir .. install --frozen-lockfile" || !slices.Equal(strs(install["outputs"]), []string{"../node_modules"}) {
		t.Errorf("install = %v", install)
	}
	if web["cmd"] != "pnpm --dir ../.. exec right-release web-build" || !slices.Equal(strs(web["outputs"]), []string{"../dist"}) {
		t.Errorf("the frontend is web-build's: %v", web)
	}
	want := map[string]string{
		"windows": `set RK_GATE_WEB_BUILT=%CD%\..\..&& set RK_GATE_DEPS_INSTALLED=%CD%\..&& pnpm --dir ../.. exec right-release build-app --platform win`,
		"macos":   `export RK_GATE_WEB_BUILT="$PWD/../.." RK_GATE_DEPS_INSTALLED="$PWD/.." && pnpm --dir ../.. exec right-release build-app --platform mac`,
	}
	got := 0
	for _, step := range ws["build"].([]any) {
		if st, ok := step.(map[string]any); ok && strings.Contains(st["cmd"].(string), "build-app") {
			got++
			if sys := strs(st["systems"]); len(sys) != 1 || st["cmd"] != want[sys[0]] {
				t.Errorf("build-app on %v = %q", sys, st["cmd"])
			}
		}
	}
	if got != 2 {
		t.Errorf("build-app steps: %d", got)
	}
}

// An app on @rightkit/release before 0.6.120 keeps its own package step: nothing is derived from its config.
func TestRightKitBefore0_6_120DerivesNothing(t *testing.T) {
	for _, pin := range []string{"0.6.118", "^0.6.117", ""} {
		doc, _, _ := run(t, kv(
			"package.json", `{"devDependencies":{"@rightkit/release":"`+pin+`"}}`,
			"pnpm-lock.yaml", "lock\n",
			"right-release.config.mjs", "export default {}\n",
			"hub/package.json", "{}\n",
			"hub/pnpm-lock.yaml", "lock\n",
			"hub/index.html", "<html></html>\n",
			"hub/src-tauri/Cargo.toml", pkg,
			"hub/src-tauri/Cargo.lock", "\n",
			"hub/src-tauri/src/main.rs", "fn main() {}\n",
			"hub/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`))
		ws := workspace(t, doc, cargoID("hub/src-tauri"))
		for _, stage := range []string{"setup", "build"} {
			for _, step := range ws[stage].([]any) {
				if st, ok := step.(map[string]any); ok && strings.Contains(st["cmd"].(string), "right-release") {
					t.Errorf("pin %q derived %v", pin, st["cmd"])
				}
			}
		}
	}
	for _, v := range [][2]string{{"0.6.120", "true"}, {"0.6.120-rc.1", "true"}, {"^0.7.0", "true"}, {"1.0.0", "true"}, {"0.6.119", "false"}, {"workspace:*", "true"}} {
		got := RightKitReady(func(string) string { return `{"dependencies":{"@rightkit/release":"` + v[0] + `"}}` }, ".")
		if got != (v[1] == "true") {
			t.Errorf("RightKitReady(%s) = %v", v[0], got)
		}
	}
}

// L257 L258 L262 L264 L281: what build-app refuses from files is asked in Stage 1, once per system, from the release that can answer.
func TestAnAppsReleaseIsCheckedBeforeAnythingCompiles(t *testing.T) {
	for pin, want := range map[string]bool{"0.6.120-rc.23": true, "^0.6.120-rc.24": true, "0.6.120": true, "0.6.121": true, "0.6.120-rc.22": false} {
		doc, _, _ := run(t, kv("app/package.json", `{"devDependencies":{"@rightkit/release":"`+pin+`"}}`, "app/right-release.config.mjs", "export default {};\n",
			"app/pnpm-lock.yaml", "lock\n", "app/src-tauri/Cargo.toml", named("shell"), "app/src-tauri/Cargo.lock", "\n", "app/src-tauri/src/main.rs", "fn main() {}\n",
			"app/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`))
		var got []string
		for _, c := range doc["checks"].([]any) {
			if m := c.(map[string]any); strings.HasPrefix(m["id"].(string), "release-") {
				got = append(got, fmt.Sprint(m["workspace"], " ", m["dir"], m["systems"], m["reads_commit"], " ", m["cmd"]))
			}
		}
		asks := func(system, platform string) string {
			return "app app[" + system + "] <nil> pnpm install --frozen-lockfile && pnpm exec right-release before-compile --platform " + platform
		}
		if want != slices.Equal(got, []string{asks("macos", "mac"), asks("windows", "win")}) || !want && got != nil {
			t.Errorf("pin %s: %v", pin, got)
		}
	}
}

// "Preflight is strictly non compile" (Adrian, 23 December 2026): the lints are marked for Class B, and no app names its lint in .gate.toml; the gate finds each one and installs for them once.
func TestEveryLintIsFoundWithoutAStepList(t *testing.T) {
	files := []string{"app/package.json", `{"scripts":{"lint":"biome lint ."},"devDependencies":{"@rightkit/lint":"1.0.0"}}`, "app/pnpm-lock.yaml", "lock\n", "app/.npmrc", "x=y\n", "rightkit-lint.json", "{}\n",
		"app/web/package.json", `{"devDependencies":{"eslint":"9.0.0","@rightkit/lint":"1.0.0"}}`, "app/web/eslint.config.js", "\n", // settings and no script
		"app/typed/package.json", `{"scripts":{"typecheck":"tsc -b"}}`, "site/tsconfig.json", "{}\n", "plain/tsconfig.json", "{}\n",
		"app/linked/package.json", `{"scripts":{"typecheck":"tsc"},"devDependencies":{"near":"workspace:*"}}`, // types: a script; a tsconfig with TypeScript; one without
		"site/package.json", `{"devDependencies":{"@biomejs/biome":"2.0.0","typescript":"6.0.0"}}`, "site/pnpm-lock.yaml", "lock\n", "site/biome.json", "{}\n",
		"plain/package.json", `{"devDependencies":{"eslint":"9.0.0"}}`, "plain/pnpm-lock.yaml", "lock\n", // a linter without settings
		"loose/package.json", `{"scripts":{"lint":"eslint ."}}`, // no lockfile to install from
		"app/fixtures/bad/package.json", `{"scripts":{"lint":"false"}}`, "old/package.json", `{"scripts":{"lint":"false"}}`, "old/pnpm-lock.yaml", "lock\n",
		"core/Cargo.toml", pkg, "core/Cargo.lock", "\n", "core/src/lib.rs", "\n", ".gate.toml", "exclude = [\"old\"]\n"}
	doc, _, _ := run(t, kv(files...))
	var got []string
	for _, c := range doc["checks"].([]any) {
		if m := c.(map[string]any); strings.HasPrefix(m["id"].(string), "lint-") || strings.HasPrefix(m["id"].(string), "types-") {
			if m["lint"] != true {
				t.Errorf("%v would run in preflight", m["id"])
			}
			got = append(got, fmt.Sprint(m["id"], " in ", m["dir"], ": ", m["cmd"]))
		}
	}
	want := []string{"lint-app in app: pnpm run lint", "lint-rightkit in app: pnpm exec rightkit-lint check --root ..",
		"types-app-typed in app/typed: pnpm run typecheck",
		"lint-app-web in app/web: pnpm exec eslint .", "types-site in site: pnpm exec tsc --noEmit", "lint-site in site: pnpm exec biome lint ."}
	if !slices.Equal(got, want) {
		t.Errorf("the lints found:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := fmt.Sprint(doc["lint_setup"]); strings.Count(got, "--config.strict-dep-builds=false install --frozen-lockfile") != 2 || !strings.Contains(got, "--dir app ") || !strings.Contains(got, "app/.npmrc") || !strings.Contains(got, "--dir site ") {
		t.Errorf("one install for each lockfile: %s", got)
	}
	set, read := repo(kv("core/Cargo.toml", pkg, "core/Cargo.lock", "\n", "core/src/lib.rs", "\n", ".gate.toml", "[[check]]\nid = \"lint-app\"\ncmd = \"true\"\nreads = [\"core\"]\n"))
	if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), "the gate's own") {
		t.Errorf("a hand-written lint-* check: %v", err)
	}
}

func TestRightKitReleaseAppNamesANonTauriAppCrate(t *testing.T) {
	files := []string{"package.json", `{"devDependencies":{"@rightkit/release":"0.6.120-rc.5"}}`, "right-release.config.mjs", "export default {}\n", "crates/hub/Cargo.toml", pkg, "crates/hub/Cargo.lock", "\n",
		"crates/hub/src/main.rs", "fn main() {}\n"}
	id := cargoID("crates/hub")
	doc, _, _ := run(t, kv(append(files, ".gate.toml", "[workspace."+id+"]\nrelease_app = true\n")...))
	cmdOf := func(step any) string {
		if m, ok := step.(map[string]any); ok {
			return m["cmd"].(string)
		}
		return step.(string)
	}
	var cmds []string
	for _, step := range workspace(t, doc, id)["build"].([]any) {
		cmds = append(cmds, cmdOf(step))
	}
	if !slices.Equal(cmds, []string{"pnpm --dir ../.. install --frozen-lockfile && pnpm --dir ../.. exec right-release build-app --platform mac", "pnpm --dir ../.. install --frozen-lockfile && pnpm --dir ../.. exec right-release build-app --platform win"}) {
		t.Errorf("release_app build = %v (the app build compiles the crate, so no plain cargo build)", cmds)
	}
	doc, _, _ = run(t, kv(files...))
	for _, step := range workspace(t, doc, id)["build"].([]any) {
		if strings.Contains(cmdOf(step), "build-app") {
			t.Errorf("a crate that is neither Tauri nor release_app derived %v", step)
		}
	}
	set, read := repo(kv(append(files[:2:2], "crates/hub/Cargo.toml", pkg, "crates/hub/Cargo.lock", "\n", "crates/hub/src/main.rs", "fn main() {}\n",
		".gate.toml", "[workspace."+id+"]\nrelease_app = true\n")...))
	if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), "release_app") {
		t.Errorf("release_app without right-release.config: %v", err)
	}
}

// L338: a journeys.toml with a mistake in it was read as one with no journeys: the app passed, and its journeys were never built.
func TestAJourneyListThatCannotBeReadIsRefused(t *testing.T) {
	files := kv("package.json", `{"devDependencies":{"@rightkit/release":"0.6.121"}}`, "right-release.config.mjs", "export default {};\n", "pnpm-lock.yaml", "lock\n",
		"src-tauri/Cargo.toml", named("shell"), "src-tauri/Cargo.lock", "\n", "src-tauri/src/main.rs", "fn main() {}\n", "src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
		"journeys.toml", "[[journey]\nid = \"open\"\n")
	set, read := repo(files)
	if _, _, _, err := Discover(set, read); err == nil || !strings.Contains(err.Error(), "journeys.toml") {
		t.Errorf("a journeys.toml that is no TOML: %v", err)
	}
	files["journeys.toml"] = "[[journey]]\nid = \"open\"\n"
	set, read = repo(files)
	if _, _, _, err := Discover(set, read); err != nil {
		t.Errorf("one that is: %v", err)
	}
}

// A Tauri app holds its pages, so a page that changed is a changed app. Stream had a setup step of its own, for macOS alone. It took the place of the
// derived ones, nothing read the pages, and Gate said pass and handed out the app of the day before (25 December 2026).
func TestAnAppsPagesAreReadWhateverItsSetupIs(t *testing.T) {
	pages := []string{"index.html", "src", "public", "vite.config.ts", "package.json", "pnpm-lock.yaml"}
	app := func(settings string, more ...string) map[string]string {
		return kv(append([]string{"Cargo.toml", "[workspace]\nmembers = [\"src-tauri\"]\n", "Cargo.lock", "\n", "rust-toolchain.toml", "\n", ".gate.toml", settings,
			"package.json", `{"scripts":{"build":"vite build"}}`, "pnpm-lock.yaml", "\n", "index.html", "\n", "vite.config.ts", "\n", "src/styles.css", "\n", "public/a.svg", "\n", "README.md", "\n",
			"src-tauri/Cargo.toml", named("streamer"), "src-tauri/src/main.rs", "fn main() {}\n", "src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`}, more...)...)
	}
	release := []string{"right-release.config.json", "{}", "package.json", `{"devDependencies":{"@rightkit/release":"0.6.120"}}`}
	for name, files := range map[string]map[string]string{
		"a setup for one system":  app("[workspace.streamer]\nsetup = [{ systems = [\"macos\"], cmd = \"node stage.mjs\", reads = [\"stage.mjs\"] }]\n", "stage.mjs", "\n"),
		"a setup for all":         app("[workspace.streamer]\nsetup = [\"node stage.mjs\"]\n", "stage.mjs", "\n"),
		"no setup wanted":         app("[workspace.streamer]\nno_auto_setup = true\n"),
		"an app that is packed":   app("[workspace.streamer]\nsetup = [\"node stage.mjs\"]\n", append(release, "stage.mjs", "\n")...),
		"packed, no setup wanted": app("[workspace.streamer]\nno_auto_setup = true\n", release...),
	} {
		doc, _, _ := run(t, files)
		ws := workspace(t, doc, "streamer")
		wantIn(t, name+": the build's reads", strs(ws["reads"]), pages...)
		wantOut(t, name+": the build's reads", strs(ws["reads"]), "README.md")
		for _, cmd := range strs(ws["build"]) {
			if strings.Contains(cmd, "RK_GATE_WEB_BUILT") {
				t.Errorf("%s: nothing built the pages, and the release tool is told they are built: %s", name, cmd)
			}
		}
	}

	// The derived setup reads the pages itself: they stay out of the workspace's reads, or a page would compile the tests of every crate again.
	doc, _, _ := run(t, app(""))
	ws := workspace(t, doc, "streamer")
	wantOut(t, "with the derived setup, the build's reads", strs(ws["reads"]), "src", "index.html")
	doc, _, _ = run(t, app("", release...))
	if cmds := strings.Join(strs(workspace(t, doc, "streamer")["build"]), "\n"); !strings.Contains(cmds, "RK_GATE_WEB_BUILT") {
		t.Errorf("the derived setup built the pages, and the release tool builds them again:\n%s", cmds)
	}
}

// Two checks with one id share one result and one log: the second wrote over the first, and a stale lock could stand as passed.
func TestNoTwoChecksShareAnID(t *testing.T) {
	app := `{"build":{"frontendDist":"../dist"}}`
	release := `{"devDependencies":{"@rightkit/release":"0.6.120"}}`
	doc, _, _ := run(t, kv(
		"Cargo.toml", named("one"), "Cargo.lock", "\n", "src/main.rs", "fn main() {}\n", "rust-toolchain.toml", "\n",
		"app/Cargo.toml", named("two"), "app/Cargo.lock", "\n", "app/src/main.rs", "fn main() {}\n",
		"app/src-tauri/Cargo.toml", named("three"), "app/src-tauri/Cargo.lock", "\n", "app/src-tauri/src/main.rs", "fn main() {}\n", "app/src-tauri/tauri.conf.json", app,
		"app/package.json", release, "app/pnpm-lock.yaml", "\n", "app/right-release.config.json", "{}",
		"a/b/Cargo.toml", named("four"), "a/b/Cargo.lock", "\n", "a/b/src/main.rs", "fn main() {}\n",
		"a-b/Cargo.toml", named("five"), "a-b/Cargo.lock", "\n", "a-b/src/main.rs", "fn main() {}\n"))
	seen, locks := map[string]bool{}, 0
	for _, row := range doc["checks"].([]any) {
		check := row.(map[string]any)
		id := check["id"].(string)
		for _, system := range either(check["systems"] == nil, []string{"linux", "macos", "windows"}, strs(check["systems"])) {
			if seen[id+" "+system] {
				t.Errorf("two checks are %s on %s", id, system)
			}
			seen[id+" "+system] = true
		}
		locks += either(strings.HasPrefix(id, "lock-"), 1, 0)
	}
	if locks != 5 {
		t.Errorf("%d lock checks for five lock files: %v", locks, checkIDs(doc))
	}
}
