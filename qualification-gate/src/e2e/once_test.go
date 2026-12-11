package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (CompiledOnceForTheMachine), ported 11 December 2026. A crate from a registry
// that one workspace has compiled is not compiled again for another: a build folder that has compiled nothing is
// given what the other build folders hold, and Cargo decides what it uses.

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

// depsNamed is the compiled files of that name in a build folder, as paths below its release folder: in deps
// until Cargo 1.100, and in build/<package>/<hash>/out since.
func depsNamed(t *testing.T, target, prefix, suffix string) (names []string) {
	t.Helper()
	release := filepath.Join(target, "release")
	old, _ := filepath.Glob(filepath.Join(release, "deps", prefix+"*"+suffix))
	since, _ := filepath.Glob(filepath.Join(release, "build", "*", "*", "out", prefix+"*"+suffix))
	for _, path := range append(old, since...) {
		rel, _ := filepath.Rel(release, path)
		names = append(names, rel)
	}
	if len(old)+len(since) == 0 && !exists(filepath.Join(release, "deps")) && !exists(filepath.Join(release, "build")) {
		t.Fatalf("%s holds nothing Cargo compiled", release)
	}
	return names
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
	unit := depsNamed(t, first, "libvend_a-", ".rlib")
	if len(unit) != 1 {
		t.Fatalf("the first folder's vend_a: %v", unit)
	}
	here, err1 := os.Stat(filepath.Join(first, "release", unit[0]))
	there, err2 := os.Stat(filepath.Join(second, "release", unit[0]))
	if err1 != nil || err2 != nil || here.Size() != there.Size() || !here.ModTime().Equal(there.ModTime()) {
		t.Fatalf("a copy keeps the time of what it copies: %v %v %v %v", here, err1, there, err2)
	}
	// The workspace's own crate has no source in the lock file: it is not given, even under the same name.
	if own := depsNamed(t, second, "libone-", ""); len(own) != 0 {
		t.Fatalf("the second folder was given the first workspace's own crate: %v", own)
	}
}

func TestOnceACrateAndItsDependencyComeFromTheSameFolder(t *testing.T) {
	// one and second each compile vend_a themselves, in folders of their own, so the two vend_a are not the
	// same file. third needs vend_c, which only one holds: it is given one's vend_c with one's vend_a, never
	// with second's. Cargo would take that pair as fresh (second's vend_a is the older), and the compiler
	// cannot use it (E0460).
	b := registryRepo(t, [2]string{"one", "vend_c"}, [2]string{"second", "vend_a"}, [2]string{"third", "vend_c"})
	workspaceOn(b, "one", "")
	b.commit("one uses nothing yet")
	b.startServices()
	cargoBuilt(t, b, "one")    // one has compiled: from now on it is given nothing
	cargoBuilt(t, b, "second") // second compiles vend_a: nothing to be given from one
	time.Sleep(1100 * time.Millisecond)
	workspaceOn(b, "one", "vend_c")
	b.commit("one uses vend_c")
	if _, compiled := cargoBuilt(t, b, "one"); sorted(compiled) != "[one vend_a vend_c]" {
		t.Fatalf("one, now on vend_c, compiled: %v", compiled)
	}
	if _, compiled := cargoBuilt(t, b, "third"); fmt.Sprint(compiled) != "[third]" {
		t.Fatalf("what one compiled was compiled again for third: %v", compiled)
	}
}

func TestOnceAFirstBuildGoesFirstAndTheRestReuseIt(t *testing.T) {
	// Two workspaces of a repository that has never built, asked together on a budget of two: the second waits
	// for the first one's first compile step and is given what it compiled. Each crate is compiled once.
	most := 0.8 // D41, Dell and Mac; a cloud machine may use every core (DECISIONS.md, 10 December)
	if everyCore() {
		most = 1.0
	}
	if int(float64(runtime.NumCPU())*most) < 2 {
		t.Skip("this machine's share of its cores is not a budget of two")
	}
	b := registryRepo(t)
	b.env["GATE_CORE_SHARE"] = fmt.Sprint(2.01 / float64(runtime.NumCPU()))
	// A step after the compile: the second first build starts while the first is still in it (O1).
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": []map[string]any{
		{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"}, "b": []string{"cargo build --locked --offline --release", stepCmd("sleep", "2")}},
		{"id": "two", "dir": "two", "reads": []string{"two", ".cargo"}, "b": []string{"cargo build --locked --offline --release", stepCmd("sleep", "2")}}}})
	b.commit("a step after the compile")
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
	// It waits for the first one's first compile step, not for its whole job (O1, 11 December).
	marker, err := os.Stat(filepath.Join(b.home, "jobs", first["id"].(string), "compiled"))
	if err != nil || second["started"].(float64) < float64(marker.ModTime().UnixNano())/1e9-0.01 {
		t.Fatalf("the second first build did not wait for the first one's first compile step: it started at %v (%v %v)", second["started"], marker, err)
	}
	if second["started"].(float64) >= first["ended"].(float64) {
		t.Fatalf("the second first build waited for the first one's whole job: it started at %v, the first ended at %v", second["started"], first["ended"])
	}
	if compiled := compiledIn(t, second); fmt.Sprint(compiled) != fmt.Sprint([]string{second["workspace"].(string)}) {
		t.Fatalf("the second workspace compiled the registry crate again: %v", compiled)
	}
}

func TestOnceAFolderThatHasCompiledIsCargosAndIsGivenNothing(t *testing.T) {
	b := registryRepo(t)
	b.startServices()
	cargoBuilt(t, b, "one")
	second, _ := cargoBuilt(t, b, "two")
	// Something lands in the first folder that the lock file names. The second has compiled: nothing is copied.
	held := depsNamed(t, filepath.Join(filepath.Dir(second), "one"), "libvend_a-", ".rlib")
	if len(held) != 1 {
		t.Fatalf("the first folder's vend_a: %v", held)
	}
	planted := filepath.Join(filepath.Dir(held[0]), "libvend_a-0000000000000000.rlib") // beside the real one
	if err := os.WriteFile(filepath.Join(filepath.Dir(second), "one", "release", planted), []byte("not a library\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.write("two/src/lib.rs", "pub fn f() -> u32 {\n    vend_a::a() + 1\n}\n")
	b.commit("an edit to two")
	if _, compiled := cargoBuilt(t, b, "two"); fmt.Sprint(compiled) != "[two]" {
		t.Fatalf("after an edit to two, Cargo compiled: %v", compiled)
	}
	if exists(filepath.Join(second, "release", planted)) {
		t.Fatal("a folder that has compiled was given a file from another")
	}
}
