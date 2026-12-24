package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	release = "\n[profile.release]\nstrip = \"symbols\"\n"
	pin     = "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n"
)

func crate(name string, deps ...string) string {
	text := "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
	if len(deps) > 0 {
		text += "\n[dependencies]\n" + strings.Join(deps, "\n") + "\n"
	}
	return text
}

// An app of several crates and no step list: one crate, one file, one dependency is edited at a time, and only what reads it is built.
func TestJourneyChangesInAnAppOfManyCrates(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	members := func(names string) {
		j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+names+"]\n"+release)
	}
	members(`"core", "app", "other"`)
	j.write("rust-toolchain.toml", pin)
	j.write("core/Cargo.toml", crate("jrn_core"))
	j.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_even() {\n        assert_eq!(super::two() % 2, 0);\n    }\n}\n")
	j.write("app/Cargo.toml", crate("jrn_app", `jrn_core = { path = "../core" }`))
	app := func(more string) {
		j.write("app/src/lib.rs", "pub const MSG: &str = include_str!(\"../../shared/msg.txt\");\n\npub fn three() -> u32 {\n    jrn_core::two() + "+more+"\n}\n")
	}
	app("1")
	j.write("other/Cargo.toml", crate("jrn_other"))
	j.write("other/src/lib.rs", "pub fn one( ) -> u32 { 1 }\n") // its format is wrong, and nobody asks about it yet
	j.write("app/tests/adds.rs", "#[test]\nfn is_more_than_none() {\n    assert!(jrn_app::three() > 0);\n}\n")
	j.write("other/tests/one.rs", "#[test]\nfn is_one() {\n    assert_eq!(jrn_other::one(), 1);\n}\n")
	j.write("shared/msg.txt", "one\n")
	j.write("docs/readme.md", "docs\n")
	j.write("npm.lock", "a\n")
	j.write(".gitignore", "target/\nnode_modules/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	formats := func(doc map[string]any) (ran, cached []string) {
		for id, row := range checkRows(doc) {
			if strings.HasPrefix(id, "fmt-") {
				if row["cached"] == true {
					cached = append(cached, id)
				} else {
					ran = append(ran, id)
				}
			}
		}
		slices.Sort(ran)
		slices.Sort(cached)
		return ran, cached
	}
	all := []string{"build", "--workspace", "jrn_app", "--workspace", "jrn_core", "--workspace", "jrn_other"}
	// builds is one build after an edit: these crates did work and the others did none.
	builds := func(t *testing.T, want ...string) {
		t.Helper()
		doc := j.ask(0, all...)
		for _, id := range []string{"jrn_app", "jrn_core", "jrn_other"} {
			if steps := ran(doc, id); len(steps) > 0 != slices.Contains(want, id) {
				t.Errorf("%s ran %v; only %v should have work", id, steps, want)
			}
		}
	}

	j.step("a preflight is asked for by crate", func(t *testing.T) {
		if code, _, errOut := j.gateOnce(j.repo, "preflight"); code != 2 || !strings.Contains(errOut, "name each workspace with --workspace ID") || !strings.Contains(errOut, "jrn_core") {
			t.Errorf("a preflight that names nothing: %d %s", code, errOut)
		}
		doc := j.ask(0, "preflight", "--workspace", "jrn_core")
		if did, cached := formats(doc); !slices.Equal(did, []string{"fmt-jrn_core"}) || cached != nil {
			t.Errorf("one crate named: ran %v cached %v", did, cached)
		}
		if from := readResult(t, j.resultsOf(doc), "snapshot")["steps_from"]; from != "native" {
			t.Errorf("the plan came from %v, not from the manifests alone", from)
		}
	})

	j.step("a small step list adds to what the manifests say", func(t *testing.T) {
		j.write(".gate.toml", "env = [\"GATE_E2E_FLAVOUR\"]\nsetup = [{ cmd = "+tomlString(stepCmd("append", j.ledger, "setup"))+", reads = [\"npm.lock\"] }]\n\n"+
			"[[check]]\nid = \"docs\"\ncmd = '"+stepCmd("pass")+"'\nreads = [\"docs\"]\n")
		doc := j.ask(0, "preflight", "--workspace", "jrn_core")
		if from := readResult(t, j.resultsOf(doc), "snapshot")["steps_from"]; from != ".gate.toml" || checkRows(doc)["docs"] == nil {
			t.Errorf("the step list was not read: %v %v", from, doc)
		}
		j.write("npm.lock", "b\n") // a lockfile no crate reads
		doc = j.ask(0, "preflight", "--workspace", "jrn_core", "--workspace", "jrn_app")
		if did, cached := formats(doc); !slices.Equal(did, []string{"fmt-jrn_app"}) || !slices.Equal(cached, []string{"fmt-jrn_core"}) {
			t.Errorf("a crate's stored pass after the npm lockfile changed: ran %v cached %v", did, cached)
		}
		if doc := j.ask(0, "stored", "--to", "preflight"); doc["class_a"] != "pass" {
			t.Errorf("the stored pass of the crates named: %v", doc)
		}
	})

	j.step("a crate with a fault fails when it is named", func(t *testing.T) {
		j.ask(1, "preflight", "--workspace", "jrn_other")
		if code, doc := gateJSON(t, j.envBox, "stored", "--to", "preflight"); code == 0 {
			t.Errorf("files asked about a crate that fails are stored as a pass: %v", doc)
		}
	})
	j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")

	j.step("the first build hands Cargo the exact commands", func(t *testing.T) {
		calls := ""
		if runtime.GOOS != "windows" {
			calls = cargoCalls(t, j.envBox)
		}
		builds(t, "jrn_app", "jrn_core", "jrn_other")
		if calls == "" {
			return
		}
		var got []string
		for _, line := range strings.Split(readText(t, calls), "\n") {
			if parts := strings.SplitN(line, "|", 3); len(parts) == 3 && strings.Contains(parts[2], "jrn_other") {
				if verb, _, _ := strings.Cut(parts[2], " "); verb == "build" || verb == "test" || verb == "clippy" {
					got = append(got, parts[2])
				}
			}
		}
		want := []string{
			"clippy -p jrn_other --all-targets --no-deps --locked --release -- -D warnings",
			"build -p jrn_app -p jrn_core -p jrn_other --locked --release --keep-going --message-format=json-diagnostic-rendered-ansi",
			"test -p jrn_app -p jrn_core -p jrn_other --locked --release --no-run --lib --bins --tests --no-fail-fast --message-format=json-diagnostic-rendered-ansi",
			"test -p jrn_app -p jrn_core -p jrn_other --locked --release --doc --no-fail-fast",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the final Cargo arguments:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		// One build folder per machine (OD-27): every compile is told this machine's own target, so a build for another
		// target never empties what the everyday build left (23 December 2026, 0.6.20).
		out, _ := exec.Command("rustc", "-vV").Output()
		_, host, _ := strings.Cut(string(out), "host: ")
		host, _, _ = strings.Cut(host, "\n")
		compiles := 0
		for _, line := range strings.Split(strings.TrimSpace(readText(t, calls+".host")), "\n") {
			if given, verb, _ := strings.Cut(line, " "); verb == "build" || verb == "test" || verb == "clippy" {
				if compiles++; host == "" || given != strings.TrimSpace(host) {
					t.Errorf("cargo %s was given the target %q, this machine is %q", verb, given, host)
				}
			}
		}
		if compiles == 0 {
			t.Error("no compile of this build was seen, so its target is not known")
		}
	})
	j.step("a document nobody compiles builds nothing", func(t *testing.T) {
		j.write("docs/readme.md", "docs, edited\n")
		builds(t)
	})
	j.step("an included file rebuilds the crate that reads it", func(t *testing.T) {
		j.write("shared/msg.txt", "two\n")
		builds(t, "jrn_app")
	})
	j.step("a dependency rebuilds what depends on it", func(t *testing.T) {
		j.write("core/src/lib.rs", strings.Replace(readText(t, filepath.Join(j.repo, "core", "src", "lib.rs")), "    2\n", "    4\n", 1))
		builds(t, "jrn_app", "jrn_core")
	})
	j.step("an edit to the app rebuilds the app alone", func(t *testing.T) {
		app("42")
		builds(t, "jrn_app")
	})

	j.step("a lint names its command and its reason", func(t *testing.T) {
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    return 1;\n}\n")
		said := j.say(1, "build", "--workspace", "jrn_other")
		contains(t, "a refused clippy", said, "not-run  b:2", "not-run  build:1")
		found := regexp.MustCompile(`log: (.+)`).FindStringSubmatch(said)
		if found == nil {
			t.Fatalf("no log is named:\n%s", said)
		}
		contains(t, "the log", readText(t, strings.TrimSpace(found[1])), "$ cargo clippy -p jrn_other", "needless")
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	})

	statuses := func(doc map[string]any, id string) (out []string) {
		steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
		for _, step := range steps {
			out = append(out, fmt.Sprint(at(step, "name"), " ", at(step, "status")))
		}
		return out
	}
	j.step("one build names the lint errors of every part, and compiles none of them", func(t *testing.T) {
		core := readText(t, filepath.Join(j.repo, "core", "src", "lib.rs"))
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    return 1;\n}\n")
		j.write("core/src/lib.rs", core+"\npub fn late() -> u32 {\n    return 1;\n}\n")
		if said := j.say(1, all...); !strings.Contains(said, "lint errors in jrn_core, jrn_other: nothing was compiled") || strings.Contains(said, "another build waited") || strings.Contains(said, "went on after") {
			t.Errorf("a build that ends at its lint errors says so, names the crates that have them, and says nothing of the lane:\n%s", said)
		}
		doc := j.ask(1, all...)
		for _, id := range []string{"jrn_core", "jrn_other"} {
			if got := statuses(doc, id); !slices.Equal(got, []string{"b:1 fail", "build:1 not-run", "b:2 not-run"}) {
				t.Errorf("%s, which has a lint error: %v", id, got)
			}
		}
		if got := statuses(doc, "jrn_app"); !slices.Contains(got, "b:1 pass") || slices.Contains(got, "b:2 pass") || slices.Contains(got, "build:1 pass") {
			t.Errorf("a part was compiled in a build that could not pass, or its own lint was not run: %v", got)
		}
		for id, not := range map[string]string{"jrn_core": "other/src", "jrn_other": "core/src"} { // each is told its own error
			steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
			tail := strings.ReplaceAll(fmt.Sprint(at(steps[0], "tail")), "\\", "/")
			if !strings.Contains(tail, strings.TrimPrefix(id, "jrn_")+"/src/lib.rs") || strings.Contains(tail, not) {
				t.Errorf("what %s is told:\n%s", id, tail)
			}
		}
		j.write("core/src/lib.rs", core)
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	})
	j.step("a test that ends its own program with exit code 0 is no pass", func(t *testing.T) {
		was := readText(t, filepath.Join(j.repo, "other", "src", "lib.rs"))
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn a_quits() {\n        std::process::exit(0);\n    }\n\n    #[test]\n    fn b_fails() {\n        assert_eq!(super::one(), 2);\n    }\n}\n")
		contains(t, "the build of a crate whose test quits", j.say(1, "build", "--workspace", "jrn_other"), "workspace jrn_other: fail", "jrn_other-", "2 tests were announced and no result came")
		j.write("other/src/lib.rs", was)
	})
	j.step("a stored compile whose test programs are gone is compiled again", func(t *testing.T) {
		was, fails := readText(t, filepath.Join(j.repo, "other", "src", "lib.rs")), filepath.Join(j.tmp, "fails-other")
		j.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn holds() {\n        assert!(!std::path::Path::new(\"../../fails-other\").exists());\n    }\n}\n")
		if err := os.WriteFile(fails, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		j.say(1, "build", "--workspace", "jrn_other") // compiled and stored, and its tests fail
		_ = os.Remove(fails)
		units, _ := filepath.Glob(filepath.Join(j.buildDir(), "*", "*", "build", "jrn_other"))
		more, _ := filepath.Glob(filepath.Join(j.buildDir(), "*", "build", "jrn_other"))
		if units = append(units, more...); len(units) == 0 {
			t.Fatalf("no unit of the crate in %s", j.buildDir())
		}
		for _, dir := range units {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		j.say(0, "build", "--workspace", "jrn_other")
		j.write("other/src/lib.rs", was)
	})
	j.step("a part that does not compile is named, and the parts after it are compiled only while nobody waits", func(t *testing.T) {
		app, other := readText(t, filepath.Join(j.repo, "app", "src", "lib.rs")), readText(t, filepath.Join(j.repo, "other", "src", "lib.rs"))
		j.write("app/src/lib.rs", app+"\n#[cfg(not(clippy))]\ncompile_error!(\"seen by the compiler alone\");\n")
		j.write("other/src/lib.rs", other+"\npub fn two() -> u32 {\n    2\n}\n")
		doc := j.ask(1, all...)
		if got := statuses(doc, "jrn_app"); !slices.Contains(got, "build:1 fail") {
			t.Errorf("the part that does not compile: %v", got)
		}
		// an app of this machine may stand in the same line just then: the build then ends there (the queue journey holds both cases)
		if got := statuses(doc, "jrn_other"); !slices.Equal(got, []string{"b:1 pass", "build:1 not-run", "b:2 not-run"}) && !slices.Contains(got, "build:1 pass") {
			t.Errorf("the part after it: %v", got)
		}
		j.write("app/src/lib.rs", app)
		j.write("other/src/lib.rs", other)
	})
	j.step("a removed file that a crate includes is named", func(t *testing.T) {
		if err := os.Remove(filepath.Join(j.repo, "shared", "msg.txt")); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := j.gate("build", "--workspace", "jrn_app"); code == 0 {
			t.Errorf("a removed dependency passed: %s%s", out, errOut)
		}
		named := false
		logs, _ := filepath.Glob(filepath.Join(j.home, "jobs", "*", "*.log"))
		for _, log := range logs {
			text := readText(t, log)
			named = named || strings.Contains(text, "couldn't read") && strings.Contains(text, "msg.txt")
		}
		if !named {
			t.Error("the removed file is not named in any log")
		}
		j.write("shared/msg.txt", "two\n")
	})

	j.step("a new crate needs the lock refreshed", func(t *testing.T) {
		members(`"core", "app", "other", "extra"`)
		j.write("extra/Cargo.toml", crate("jrn_extra"))
		j.write("extra/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.write("app/Cargo.toml", crate("jrn_app", `jrn_core = { path = "../core" }`, `jrn_extra = { path = "../extra" }`))
		stale := func(doc map[string]any) bool {
			for id, row := range checkRows(doc) {
				if strings.HasPrefix(id, "lock-") && row["status"] == "fail" {
					return true
				}
			}
			return false
		}
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "jrn_app", "--json")
		pre := j.ask(1, "preflight", "--workspace", "jrn_app")
		if code != 1 || !stale(pre) || exists(filepath.Join(j.resultsOf(pre), "build.json")) {
			t.Errorf("a stale lock passed preflight, or reached the compile: %d %v", code, doc)
		}
		j.ask(0, "lock", "--offline")
		reads := ","
		plan := j.ask(0, "preflight", "--dry-run")
		for _, ws := range plan["workspaces"].([]any) {
			if at(ws, "id") == "jrn_app" {
				for _, path := range at(ws, "reads").([]any) {
					reads += path.(string) + ","
				}
			}
		}
		if !strings.Contains(reads, ",extra,") {
			t.Errorf("the plan did not see the new dependency: %s", reads)
		}
		contains(t, "a build that names nothing", j.say(2, "build"), "jrn_extra")
		if _, out, errOut := j.gate("stored", "--workspace", "jrn_extra", "--to", "build"); strings.Contains(out+errOut, "unknown workspace") {
			t.Errorf("stored did not see the new crate: %s", errOut)
		}
		rows := checkRows(j.ask(0, "preflight", "--workspace", "jrn_app", "--workspace", "jrn_extra"))
		if rows["lock-root"]["cached"] != false || rows["fmt-jrn_extra"] == nil {
			t.Errorf("preflight did not see the new crate: %v", rows)
		}
	})

	j.step("a crate without a test is not compiled a second time for tests", func(t *testing.T) {
		if got := statuses(j.ask(0, "build", "--workspace", "jrn_extra"), "jrn_extra"); !slices.Equal(got, []string{"b:1 pass", "build:1 pass"}) {
			t.Errorf("a crate that has no test: %v", got)
		}
		j.write("extra/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_one() {\n        assert_eq!(super::one(), 1);\n    }\n}\n")
		doc := j.ask(0, "build", "--workspace", "jrn_extra")
		if got := statuses(doc, "jrn_extra"); !slices.Contains(got, "b:2 pass") || !strings.Contains(fmt.Sprint(at(doc, "test", "outcomes")), "jrn_extra") {
			t.Errorf("the same crate once it has one: %v", got)
		}
	})
	j.step("a passing build says that an end-to-end crate's tests were not run", func(t *testing.T) {
		members(`"core", "app", "other", "extra", "jrn-e2e"`)
		j.write("jrn-e2e/Cargo.toml", crate("jrn-e2e"))
		j.write("jrn-e2e/tests/drives.rs", "#[test]\nfn needs_the_installed_app() {\n    panic!(\"Gate ran it\");\n}\n")
		j.write("jrn-e2e/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.ask(0, "lock", "--offline")
		const unrun = "tests: not run: Gate only builds this workspace"
		contains(t, "the crate whose tests Gate only builds", j.say(0, "build", "--workspace", "jrn-e2e"), "workspace jrn-e2e: pass", unrun)
		if said := j.say(0, "build", "--workspace", "jrn_other"); strings.Contains(said, unrun) {
			t.Errorf("a crate whose tests ran:\n%s", said)
		}
	})

	// The check above can only be trusted if Cargo itself sees an edit made while it compiled. Tried on both machines, 22 December 2026, with files
	// edited before, while and after their crate compiled.
	j.step("files edited while Cargo compiles are in the next build", func(t *testing.T) {
		says := func(n string) {
			j.write("core/src/lib.rs", "pub fn two() -> u32 {\n    "+n+"\n}\n")
			j.write("app/src/lib.rs", "pub fn three() -> u32 {\n    jrn_core::two() + "+n+"\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_of_the_files_on_disk() {\n"+
				"        if let Ok(want) = std::fs::read_to_string(\"../want.txt\") {\n            assert_eq!(super::three().to_string(), want);\n        }\n    }\n}\n")
		}
		j.write(".gitignore", "target/\nnode_modules/\nwant.txt\n")
		says("20")
		building := j.start(j.repo, "build", "--workspace", "jrn_app")
		building.says("jrn_app build:1 runs, log ")
		_, log, _ := strings.Cut(building.err(), "jrn_app build:1 runs, log ")
		log, _, _ = strings.Cut(log, "\n")
		building.reaches("Cargo compiles the crate", func() bool {
			raw, _ := os.ReadFile(strings.TrimSpace(log))
			return strings.Contains(string(raw), "--crate-name jrn_core")
		})
		says("30")
		if code := building.ends(); code != 5 || !strings.Contains(building.err(), "files changed while it worked: app/src/lib.rs, core/src/lib.rs") {
			t.Errorf("a compile whose files were edited: %d\n%s%s", code, building.out(), building.err())
		}
		j.write("want.txt", "60")
		j.say(0, "build", "--workspace", "jrn_app")
	})
}

// Many crates in one build, as RightKit's are: some name features, one depends on another, one has a program. Each is linted alone, which compiles
// it with its own features, and then one command compiles them and one their tests. Compiled one by one, RightKit's crates took 516 of the 700
// minutes of 707 builds (24 December 2026).
func TestJourneyManyCratesAreCompiledTogether(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"many_bad", "many_gated", "many_plain", "many_shared", "many_tool", "many_top"}
	list, asked := "", []string{"build"}
	for _, name := range names {
		id, deps := j.ownCrate(name), ""
		list, asked = list+", \""+name+"\"", append(asked, "--workspace", id)
		if on := map[string]string{"many_top": "many_bad", "many_gated": "many_shared", "many_plain": "many_shared"}[name]; on != "" {
			deps = "\n[dependencies]\n" + j.ownCrate(on) + " = { path = \"../" + on + "\"" + either(name == "many_gated", ", features = [\"extra\"]", "") + " }\n"
		}
		j.write(name+"/Cargo.toml", crate(id)+either(name == "many_gated", "\n[features]\nmore = []\n", either(name == "many_shared", "\n[features]\nextra = []\n", ""))+deps)
	}
	bad, shared, tool := j.ownCrate("many_bad"), j.ownCrate("many_shared"), j.ownCrate("many_tool")
	// lib is a crate's library with a test and a doc test of its own; n makes its files new.
	lib := func(name, n, more string) {
		j.write(name+"/src/lib.rs", "/// ```\n/// assert_eq!("+j.ownCrate(name)+"::one(), "+n+");\n/// ```\npub fn one() -> u32 {\n    "+n+"\n}\n"+more+
			"\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_"+name+"() {\n        assert_eq!(super::one(), "+n+");\n    }\n}\n")
	}
	const extra = "\n#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    9\n}\n"
	all := func(n string) {
		for _, name := range names {
			lib(name, n, either(name == "many_shared", extra, ""))
		}
	}
	j.write("many_tool/src/main.rs", "fn main() {\n    println!(\"{}\", "+tool+"::one());\n}\n")
	j.write("many_tool/tests/runs.rs", "#[test]\nfn its_program_runs() {\n    let program = env!(\"CARGO_BIN_EXE_"+tool+"\");\n    let out = std::process::Command::new(program).output().unwrap();\n"+
		"    let said = String::from_utf8_lossy(&out.stdout);\n    assert_eq!(said.trim(), "+tool+"::one().to_string());\n}\n")
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+list[2:]+"]\n"+release)
	ownPin := pin + "# " + filepath.Base(j.tmp) + "\n" // no other run has asked rustup for it
	j.write("rust-toolchain.toml", ownPin)
	j.write(".gitignore", "target/\n")
	j.write(".gate.toml", "doc_tests = true\n[workspace."+j.ownCrate("many_gated")+"]\nfeatures = \"more\"\n")
	all("1")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	// build is one build of all of them: what each Cargo command compiled, as its verb and the crates it named, and how each crate's steps ended.
	build := func(t *testing.T, code int) (commands []string, ended map[string]string, doc map[string]any) {
		t.Helper()
		_ = os.Remove(calls)
		doc = j.ask(code, asked...)
		ended = map[string]string{}
		for _, name := range names {
			steps, _ := at(doc, "build", "workspaces", j.ownCrate(name), "steps").([]any)
			for _, step := range steps {
				ended[name] += fmt.Sprint(at(step, "name"), " ", at(step, "status"), "; ")
			}
		}
		for _, line := range strings.Split(readText(t, calls), "\n") {
			if parts := strings.SplitN(line, "|", 3); len(parts) == 3 && regexp.MustCompile(`^(build|test|clippy) `).MatchString(parts[2]) {
				verb, _, _ := strings.Cut(parts[2], " ")
				if verb == "test" && strings.Contains(parts[2], "--doc") {
					verb = "doc"
				}
				named := ""
				for _, m := range regexp.MustCompile(`-p (\w+?)_\w{6}\b`).FindAllStringSubmatch(parts[2], -1) {
					named += " " + strings.TrimPrefix(m[1], "many_")
				}
				commands = append(commands, verb+named)
			}
		}
		return commands, ended, doc
	}
	want := func(t *testing.T, got []string, all ...string) {
		t.Helper()
		if !slices.Equal(got, all) {
			t.Errorf("the compiles of one build:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(all, "\n"))
		}
	}
	lints := []string{"clippy bad", "clippy gated", "clippy plain", "clippy shared", "clippy tool", "clippy top"}
	const six = " bad gated plain shared tool top"
	const passed = "b:1 pass; build:1 pass; b:2 pass; b:3 pass; "

	j.step("each is linted alone, and one command compiles them, one their tests and one their doc tests", func(t *testing.T) {
		got, ended, doc := build(t, 0)
		want(t, got, append(slices.Clone(lints), "build"+six, "build tool", "test"+six, "doc"+six, "test tool")...)
		for _, name := range names {
			if !strings.HasPrefix(ended[name], passed) {
				t.Errorf("%s: %s", name, ended[name])
			}
		}
		rows, _ := at(doc, "test", "outcomes").([]any)
		ran := map[string]string{}
		for _, row := range rows {
			ran[fmt.Sprint(at(row, "workspace"))] += readText(t, fmt.Sprint(at(row, "log")))
		}
		for _, name := range names { // its own tests, not another's
			if log := ran[j.ownCrate(name)]; strings.Count(log, "tests::is_many_") != 1 || !strings.Contains(log, "tests::is_"+name+" ... ok") {
				t.Errorf("the tests of %s:\n%s", name, log)
			}
		}
	})
	j.step("a crate that does not compile names itself, and the others keep their result", func(t *testing.T) {
		all("2")
		lib("many_bad", "2", "\n#[cfg(not(clippy))]\ncompile_error!(\"seen by the compiler alone\");\n")
		_, ended, _ := build(t, 1)
		for _, name := range names {
			// many_top reads many_bad. Another build may wait in the line; then nothing more is compiled: not many_top, nor many_tool, which is built by
			// its own command for its program, and no tests.
			compiled := strings.HasPrefix(ended[name], "b:1 pass; build:1 pass; ")
			if fails := name == "many_bad" || name == "many_top"; fails && compiled || !fails && !compiled && name != "many_tool" || strings.Contains(ended[name], "build:1 fail") && !fails ||
				name == "many_bad" && !strings.Contains(ended[name], "build:1 fail") {
				t.Errorf("%s: %s", name, ended[name])
			}
		}
	})
	j.step("a crate that compiles only beside another is caught", func(t *testing.T) { // many_gated turns the feature on, many_plain does not ask for it
		all("3")
		lib("many_plain", "3", "\npub fn more() -> u32 {\n    "+shared+"::extra()\n}\n")
		_, ended, _ := build(t, 1)
		for _, name := range names {
			if strings.HasPrefix(ended[name], "b:1 fail") != (name == "many_plain") {
				t.Errorf("%s: %s", name, ended[name])
			}
		}
	})
	j.step("a crate whose own lint leaves its tests out is not compiled beside another", func(t *testing.T) { // only the full lint reads the test
		all("4")
		plain, gate := j.ownCrate("many_plain"), readText(t, filepath.Join(j.repo, ".gate.toml"))
		j.write(".gate.toml", gate+"[workspace."+plain+"]\nb = [\"cargo clippy -p "+plain+" --locked --release\", \"cargo test -p "+plain+" --locked --release --no-run --lib --bins --tests\"]\n")
		j.write("many_plain/tests/more.rs", "#[test]\nfn more() {\n    assert_eq!("+shared+"::extra(), 9);\n}\n")
		_, ended, _ := build(t, 1)
		for _, name := range names {
			if strings.Contains(ended[name], "fail") != (name == "many_plain") {
				t.Errorf("%s: %s", name, ended[name])
			}
		}
		j.write(".gate.toml", gate)
		_ = os.RemoveAll(filepath.Join(j.repo, "many_plain", "tests"))
	})
	j.step("a doc test that fails is named, and only its crate fails", func(t *testing.T) {
		all("5")
		j.write("many_bad/src/lib.rs", strings.Replace(readText(t, filepath.Join(j.repo, "many_bad", "src", "lib.rs")), bad+"::one(), 5", bad+"::one(), 6", 1))
		_, ended, _ := build(t, 1)
		for _, name := range names {
			if strings.Contains(ended[name], "fail") != (name == "many_bad") {
				t.Errorf("%s: %s", name, ended[name])
			}
		}
	})
	j.step("a file that changed under the one command and is back as it was leaves no crate of it a pass", func(t *testing.T) {
		note := filepath.Join(j.repo, "notes.txt")
		j.write("notes.txt", "as it was\n")
		all("6")
		// Beside the one command that builds them all the file is edited, and beside many_tool's own command it is put back.
		edits := filepath.Join(j.tmp, "cargo-shim", "edits.txt")
		if err := os.WriteFile(edits, []byte(note), 0o644); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(edits) }()
		_, ended, _ := build(t, 5)
		if got := readText(t, note); got != "as it was\n" {
			t.Fatalf("the file was not put back: %s", got)
		}
		if top := ended["many_top"]; !strings.HasPrefix(top, "b:1 pass; build:1 changed; ") {
			t.Errorf("many_top, compiled while a file was another: %s", top)
		}
	})
	j.step("a build has rustup install the toolchain the files pin", func(t *testing.T) { // preflight only asks whether it is there
		asked := 0
		files, _ := filepath.Glob(filepath.Join(j.sharedDir("toolchains"), "*", "rust-toolchain.toml"))
		for _, file := range files {
			if text, _ := os.ReadFile(file); string(text) == ownPin {
				if _, err := os.Stat(filepath.Join(filepath.Dir(file), ".installed")); err == nil {
					asked++
				}
				t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(file)) })
			}
		}
		if asked == 0 {
			t.Error("no build of these crates let rustup install their toolchain")
		}
	})
	j.step("the step list is read once, however many crates a build has", func(t *testing.T) {
		traced := filepath.Join(j.tmp, "git-trace.json")
		reads := func(n string, ids ...string) int {
			all(n)
			_ = os.Remove(traced)
			j.env["GIT_TRACE2_EVENT"] = traced
			defer delete(j.env, "GIT_TRACE2_EVENT")
			j.ask(0, ids...)
			return strings.Count(readText(t, traced), `"cat-file","--batch"]`)
		}
		if one, six := reads("7", slices.Clone(asked[:3])...), reads("8", asked...); one == 0 || six > one {
			t.Errorf("the files of the commit were read %d times for one crate and %d times for six", one, six)
		}
	})
}
