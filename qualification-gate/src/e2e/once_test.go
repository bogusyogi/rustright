package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (CompiledOnceForTheMachine), ported 11 December 2026, and changed by Revision 3
// (12 December 2026, RR-02): a crate from a registry that one workspace has compiled is not compiled again for
// another, because every workspace's Cargo works in the machine's one build folder and Cargo decides what is fresh.

func cargoIn(b *envBox, dir string, args ...string) {
	b.t.Helper()
	c := exec.Command("cargo", args...)
	c.Dir, c.Env = dir, b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("cargo %v in %s: %v\n%s", args, dir, err, out)
	}
}

// workspaceOn writes one workspace of the commit: a crate of that name that uses one registry crate (or none).
func workspaceOn(b *envBox, ws, crate string) {
	b.t.Helper()
	deps, body := "", "1"
	if crate != "" {
		deps, body = "[dependencies]\n"+crate+" = \"1\"\n\n", crate+"::a()"
	}
	b.write(ws+"/Cargo.toml", "[package]\nname = \""+ws+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n"+deps+"[workspace]\n")
	b.write(ws+"/src/lib.rs", "pub fn f() -> u32 {\n    "+body+"\n}\n")
	cargoIn(b, filepath.Join(b.repo, ws), "generate-lockfile", "--offline")
}

// registryRepo makes a repository of workspaces that each use one registry crate. The registry is a folder
// beside the repository, at one place for every copy of the commit, as Cargo's own registry is. vend_a and
// vend_c (on vend_a) are the registry's; the workspaces are the commit's.
func registryRepo(t *testing.T, uses ...[2]string) *envBox {
	t.Helper()
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	if len(uses) == 0 {
		uses = [][2]string{{"one", "vend_a"}, {"two", "vend_a"}}
	}
	registry := filepath.ToSlash(filepath.Join(b.tmp, "registry"))
	put := func(crate, rel, text string) {
		path := filepath.Join(registry, crate+"-1.0.0", filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// vend_a includes what its build script writes into OUT_DIR, as serde_core does. The compiler writes that
	// path, which is in the build folder, into the crate: compiled in two build folders, it is two different
	// files, and a crate compiled against one cannot use the other.
	put("vend_a", "build.rs", "fn main() {\n    let out = std::path::Path::new(&std::env::var(\"OUT_DIR\").unwrap()).join(\"made.rs\");\n"+
		"    std::fs::write(out, \"pub const MADE: u32 = 1;\\n\").unwrap();\n}\n")
	put("vend_a", "src/lib.rs", "include!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n\npub fn a() -> u32 {\n    MADE\n}\n")
	put("vend_c", "src/lib.rs", "pub fn a() -> u32 {\n    vend_a::a() + 1\n}\n")
	for crate, deps := range map[string]string{"vend_a": "", "vend_c": "\n[dependencies]\nvend_a = \"1\"\n"} {
		put(crate, "Cargo.toml", "[package]\nname = \""+crate+"\"\nversion = \"1.0.0\"\nedition = \"2021\"\n"+deps)
		put(crate, ".cargo-checksum.json", "{\"files\":{}}\n")
	}
	b.write(".cargo/config.toml", "[source.crates-io]\nreplace-with = \"vendored\"\n\n[source.vendored]\ndirectory = \""+registry+"\"\n")
	var workspaces []map[string]any
	for _, use := range uses {
		workspaceOn(b, use[0], use[1])
		workspaces = append(workspaces, map[string]any{"id": use[0], "dir": use[0], "reads": []string{use[0], ".cargo"},
			"b": []string{"cargo build --locked --offline --release"}})
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("workspaces on registry crates")
	return b
}

// compiledIn is the crates a step's log says Cargo compiled, in the order it says so.
func compiledIn(t *testing.T, result map[string]any) (crates []string) {
	t.Helper()
	log, err := os.ReadFile(result["steps"].([]any)[0].(map[string]any)["log"].(string))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(log), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "Compiling" {
			crates = append(crates, f[1])
		}
	}
	return crates
}

// cargoBuilt builds one workspace and returns its build folder and what Cargo compiled.
func cargoBuilt(t *testing.T, b *envBox, ws string) (string, []string) {
	t.Helper()
	_, reply := b.runJSON("b", "--workspace", ws)
	if reply["status"] != "queued" {
		t.Fatalf("building %s: %v", ws, reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("building %s: %d %v", ws, code, results)
	}
	return results[0]["target"].(string), compiledIn(t, results[0])
}

func sorted(names []string) string {
	out := append([]string{}, names...)
	sort.Strings(out)
	return fmt.Sprint(out)
}

// unitsOf is the compiled units of a package in the machine's build folder (Cargo 1.100: build/<package>/<hash>).
func unitsOf(b *envBox, pkg string) []string {
	found, _ := filepath.Glob(filepath.Join(b.home, "cargo-build", "release", "build", pkg, "*"))
	return found
}

func TestOnceWhatOneWorkspaceCompiledIsNotCompiledAgainForAnother(t *testing.T) {
	b := registryRepo(t)
	b.startServices()
	first, compiled := cargoBuilt(t, b, "one")
	if sorted(compiled) != "[one vend_a]" {
		t.Fatalf("the first workspace compiled: %v", compiled)
	}
	second, compiled := cargoBuilt(t, b, "two")
	if fmt.Sprint(compiled) != "[two]" {
		t.Fatalf("the registry crate was compiled again for the second workspace: %v", compiled)
	}
	if units := unitsOf(b, "vend_a"); len(units) == 0 { // its library, and its build script and that script's run, if it has one
		t.Fatalf("vend_a in the machine's build folder: %v", units)
	}
	for _, out := range []string{first, second} { // each workspace's own folder holds no intermediate file of Cargo's
		if found, _ := filepath.Glob(filepath.Join(out, "release", "build")); len(found) != 0 {
			t.Fatalf("Cargo's working files are in %s: %v", out, found)
		}
	}
}

func TestOnceACrateAndItsDependencyComeFromTheSameFolder(t *testing.T) {
	// one and second each use a registry crate; with one build folder, what either compiled is the other's too.
	// one, moved on to vend_c, compiles vend_c and itself: vend_a, which second compiled, is the same unit. third,
	// on vend_c, compiles only itself.
	b := registryRepo(t, [2]string{"one", "vend_c"}, [2]string{"second", "vend_a"}, [2]string{"third", "vend_c"})
	workspaceOn(b, "one", "")
	b.commit("one uses nothing yet")
	b.startServices()
	cargoBuilt(t, b, "one")
	cargoBuilt(t, b, "second")
	time.Sleep(1100 * time.Millisecond)
	workspaceOn(b, "one", "vend_c")
	b.commit("one uses vend_c")
	if _, compiled := cargoBuilt(t, b, "one"); sorted(compiled) != "[one vend_c]" {
		t.Fatalf("one, now on vend_c, compiled: %v", compiled)
	}
	if _, compiled := cargoBuilt(t, b, "third"); fmt.Sprint(compiled) != "[third]" {
		t.Fatalf("what one compiled was compiled again for third: %v", compiled)
	}
}

func TestOnceTwoFirstBuildsTakeTurnsAndTheSecondReusesTheFirst(t *testing.T) {
	// Two workspaces of a repository that has never built, asked together: one compiles at a time (RR-03), and
	// the second compiles only its own crate.
	b := registryRepo(t)
	b.startServices()
	_, reply := b.runJSON("b")
	if len(jobIDs(reply)) != 2 {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the two jobs: %v", results)
	}
	first, second := results[0], results[1]
	if second["started"].(float64) < first["started"].(float64) {
		first, second = second, first
	}
	if second["started"].(float64) < first["ended"].(float64) {
		t.Fatalf("the two first builds compiled at the same time: %v-%v and %v-", first["started"], first["ended"], second["started"])
	}
	if compiled := compiledIn(t, second); fmt.Sprint(compiled) != fmt.Sprint([]string{second["workspace"].(string)}) {
		t.Fatalf("the second workspace compiled the registry crate again: %v", compiled)
	}
	// An edit to one workspace compiles that workspace's crate only.
	b.write("two/src/lib.rs", "pub fn f() -> u32 {\n    vend_a::a() + 1\n}\n")
	b.commit("an edit to two")
	if _, compiled := cargoBuilt(t, b, "two"); fmt.Sprint(compiled) != "[two]" {
		t.Fatalf("after an edit to two, Cargo compiled: %v", compiled)
	}
}
