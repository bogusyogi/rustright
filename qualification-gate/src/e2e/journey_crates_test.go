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
			"clippy -p jrn_app -p jrn_core -p jrn_other --all-targets --no-deps --locked --release --keep-going --message-format=json -- -D warnings",
			"build -p jrn_other --locked --release",
			"test -p jrn_other --locked --release --no-run --lib --bins --tests --message-format=json-diagnostic-rendered-ansi",
			"test --doc --locked -p jrn_other --release",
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
		for _, mode := range []string{"false", "true"} {
			j.env["GITHUB_ACTIONS"] = mode
			hosted := mode == "true"
			want := "lint errors in jrn_core, jrn_other: " + either(hosted, "the failing workspaces were not built", "nothing was compiled") + ", and these are the lint errors of every part"
			if said := j.say(1, all...); !strings.Contains(said, want+"\n") || (hosted && strings.Contains(said, "nothing was compiled")) || strings.Contains(said, "another build waited") || strings.Contains(said, "went on after") {
				t.Errorf("hosted=%v: want %q without a compile-lane claim:\n%s", hosted, want, said)
			}
			doc := j.ask(1, all...)
			for _, id := range []string{"jrn_core", "jrn_other"} {
				if got := statuses(doc, id); !slices.Equal(got, []string{"b:1 fail", "build:1 not-run", "b:2 not-run"}) {
					t.Errorf("%s, which has a lint error: %v", id, got)
				}
			}
			got := statuses(doc, "jrn_app")
			did := func(phase string) bool {
				return slices.Contains(got, phase+" pass") || slices.Contains(got, phase+" cached")
			}
			if !did("b:1") || did("build:1") != hosted || did("b:2") != hosted {
				t.Errorf("hosted=%v: the lint result or independent compile policy did not hold: %v", hosted, got)
			}
			if code, stored := gateJSON(t, j.envBox, "stored", "--to", "build"); code == 0 || stored["status"] != "not-stored" {
				t.Errorf("hosted=%v: gate stored after failed lints: exit %d, %v", hosted, code, stored)
			}
			for id, not := range map[string]string{"jrn_core": "other/src", "jrn_other": "core/src"} { // linted by one command, and each is told its own error
				steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
				tail := strings.ReplaceAll(fmt.Sprint(at(steps[0], "tail")), "\\", "/")
				if !strings.Contains(tail, strings.TrimPrefix(id, "jrn_")+"/src/lib.rs") || strings.Contains(tail, not) {
					t.Errorf("what %s is told:\n%s", id, tail)
				}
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

// Many crates in one build, as RightKit's are: some name features, one has an error, and one depends on the one with the error. The clean ones were
// linted again one after another, and each read the step list of the whole repository again (24 December 2026: 38 crates, 449 s, none compiled).
func TestJourneyManyCratesAreLintedTogether(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"many_bad", "many_clean", "many_gated", "many_plain", "many_top"}
	list, asked := "", []string{"build"}
	for _, name := range names {
		id := j.ownCrate(name)
		list, asked = list+", \""+name+"\"", append(asked, "--workspace", id)
		j.write(name+"/Cargo.toml", crate(id)+either(name == "many_gated", "\n[features]\nmore = []\n", "")+
			either(name == "many_top", "\n[dependencies]\n"+j.ownCrate("many_bad")+" = { path = \"../many_bad\" }\n", ""))
		j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	}
	bad, gated := j.ownCrate("many_bad"), j.ownCrate("many_gated")
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+list[2:]+"]\n"+release)
	ownPin := pin + "# " + filepath.Base(j.tmp) + "\n" // no other run has asked rustup for it
	j.write("rust-toolchain.toml", ownPin)
	j.write(".gitignore", "target/\n")
	j.write(".gate.toml", "[workspace."+gated+"]\nfeatures = \"more\"\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	// lints is each Clippy command of one build, as the crates it named, and how each crate's lint ended.
	lints := func(t *testing.T, code int) (commands []string, ended map[string]string) {
		t.Helper()
		_ = os.Remove(calls)
		doc := j.ask(code, asked...)
		ended = map[string]string{}
		for _, name := range names {
			steps, _ := at(doc, "build", "workspaces", j.ownCrate(name), "steps").([]any)
			ended[name] = fmt.Sprint(at(steps[0], "name"), " ", at(steps[0], "status"))
		}
		for _, line := range strings.Split(readText(t, calls), "\n") {
			if _, args, _ := strings.Cut(line, "|clippy "); args != "" {
				command, _, _ := strings.Cut(args, " --all-targets")
				commands = append(commands, strings.NewReplacer("-p ", "", strings.TrimPrefix(bad, "many_bad"), "").Replace(command))
			}
		}
		return commands, ended
	}
	want := func(t *testing.T, got []string, all ...string) {
		t.Helper()
		if !slices.Equal(got, all) {
			t.Errorf("the lints of one build:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(all, "\n"))
		}
	}
	const gatedAlone = "many_gated --features more" // beside the others its feature would be theirs

	j.step("an error in one crate has only that crate linted alone", func(t *testing.T) {
		j.write("many_bad/src/lib.rs", "pub fn one() -> u32 {\n    return 1;\n}\n")
		got, ended := lints(t, 1)
		want(t, got, "many_bad many_clean many_plain many_top", "many_clean many_plain many_top", "many_bad", gatedAlone)
		for _, name := range names {
			if ended[name] != either(name == "many_bad", "b:1 fail", "b:1 pass") {
				t.Errorf("the lint of %s: %s", name, ended[name])
			}
		}
	})
	j.step("a crate that does not compile takes with it only what depends on it", func(t *testing.T) {
		j.write("many_bad/src/lib.rs", "pub fn one() -> u32 {\n    \"1\"\n}\n")
		for _, name := range names[1:] { // else their stored lints answer
			j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    2\n}\n")
		}
		got, ended := lints(t, 1)
		want(t, got, "many_bad many_clean many_plain many_top", "many_clean many_plain many_top",
			"many_clean many_plain", "many_bad", gatedAlone, "many_top")
		for _, name := range names {
			if ended[name] != either(name == "many_bad" || name == "many_top", "b:1 fail", "b:1 pass") {
				t.Errorf("the lint of %s: %s", name, ended[name])
			}
		}
	})
	j.step("an error behind a feature is found with the others", func(t *testing.T) {
		for _, name := range names {
			j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    3\n}\n"+either(name == "many_gated", "\n#[cfg(feature = \"more\")]\npub fn two() -> u32 {\n    return 2;\n}\n", ""))
		}
		_, ended := lints(t, 1)
		for _, name := range names {
			if ended[name] != either(name == "many_gated", "b:1 fail", "b:1 pass") {
				t.Errorf("the lint of %s: %s", name, ended[name])
			}
		}
	})
	j.step("a file that changed under one crate's compile and is back as it was leaves that crate no pass", func(t *testing.T) {
		note, edits := filepath.Join(j.repo, "notes.txt"), filepath.Join(j.tmp, "cargo-shim", "edits.txt")
		j.write("notes.txt", "as it was\n")
		for _, name := range names {
			j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    6\n}\n")
		}
		clean := j.ownCrate("many_clean")
		if err := os.WriteFile(edits, []byte(clean+"\n"+note), 0o644); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(edits) }()
		doc := j.ask(5, "build", "--workspace", clean, "--workspace", j.ownCrate("many_plain"))
		if got := readText(t, note); got != "as it was\n" {
			t.Fatalf("the file was not put back: %s", got)
		}
		steps, _ := at(doc, "build", "workspaces", clean, "steps").([]any)
		if !slices.ContainsFunc(steps, func(step any) bool { return at(step, "name") == "build:1" && at(step, "status") == "changed" }) {
			t.Errorf("many_clean, compiled while a file was another: %v", steps)
		}
		if code, _ := gateJSON(t, j.envBox, "stored", "--workspace", clean, "--to", "build"); code == 0 {
			t.Error("a pass is stored for it")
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
			for _, name := range names {
				j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    "+n+"\n}\n")
			}
			_ = os.Remove(traced)
			j.env["GIT_TRACE2_EVENT"] = traced
			defer delete(j.env, "GIT_TRACE2_EVENT")
			j.ask(0, ids...)
			return strings.Count(readText(t, traced), `"cat-file","--batch"]`)
		}
		if one, five := reads("4", slices.Clone(asked[:3])...), reads("5", asked...); one == 0 || five > one {
			t.Errorf("the files of the commit were read %d times for one crate and %d times for five", one, five)
		}
	})
}

// Two crates of one build: what one turns on in a library, or in the other, is no part of the other's own build and tests. Compiled by one
// command, their features add up, and both cases passed (the review of 0.6.36, 25 December 2026).
func TestJourneyACrateIsBuiltAndTestedWithItsOwnFeatures(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"own_library", "own_asks", "own_uses", "own_quiet", "own_loud"}
	id := map[string]string{}
	list := ""
	for _, name := range names {
		id[name] = j.ownCrate(name)
		list += ", \"" + name + "\""
	}
	on := func(name, features string) string {
		return id[name] + " = { path = \"../" + name + "\"" + features + " }\n"
	}
	const extra = ", features = [\"extra\"]"
	// Each has a test of its own, as a crate that is compiled with others had.
	const tested = "\n#[cfg(test)]\nmod its {\n    #[test]\n    fn own() {\n        assert_ne!(module_path!(), \"\");\n    }\n}\n"
	feature := "\n[features]\nextra = []\n"
	j.write("own_library/Cargo.toml", crate(id["own_library"])+feature)
	j.write("own_library/src/lib.rs", "#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    9\n}\n"+tested)
	j.write("own_asks/Cargo.toml", crate(id["own_asks"])+"\n[dependencies]\n"+on("own_library", extra))
	j.write("own_asks/src/lib.rs", "pub fn asks() -> u32 {\n    "+id["own_library"]+"::extra()\n}\n"+tested)
	// The feature is asked for by its tests alone, so its lint, which reads the tests too, is clean and its build is not.
	j.write("own_uses/Cargo.toml", crate(id["own_uses"])+"\n[dependencies]\n"+on("own_library", "")+"\n[dev-dependencies]\n"+on("own_library", extra))
	j.write("own_uses/src/lib.rs", "pub fn uses() -> u32 {\n    "+id["own_library"]+"::extra()\n}\n"+tested)
	j.write("own_quiet/Cargo.toml", crate(id["own_quiet"])+feature)
	j.write("own_quiet/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n\n#[cfg(all(test, not(feature = \"extra\")))]\nmod tests {\n    #[test]\n    fn without_the_feature() {\n        assert_eq!(super::one(), 2);\n    }\n}\n"+tested)
	j.write("own_loud/Cargo.toml", crate(id["own_loud"])+"\n[dependencies]\n"+on("own_quiet", extra))
	j.write("own_loud/src/lib.rs", "pub fn loud() -> u32 {\n    "+id["own_quiet"]+"::one()\n}\n"+tested)
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+list[2:]+"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	// failed is the first failed step of each crate of a build of these.
	failed := func(t *testing.T, crates ...string) map[string]string {
		t.Helper()
		asked := []string{"build"}
		for _, name := range crates {
			asked = append(asked, "--workspace", id[name])
		}
		doc, out := j.ask(1, asked...), map[string]string{}
		for _, name := range crates {
			steps, _ := at(doc, "build", "workspaces", id[name], "steps").([]any)
			for _, step := range steps {
				if at(step, "status") == "fail" && out[name] == "" {
					out[name] = fmt.Sprint(at(step, "name"))
				}
			}
			rows, _ := at(doc, "test", "outcomes").([]any)
			for _, row := range rows {
				if at(row, "workspace") == id[name] && at(row, "status") == "fail" && out[name] == "" {
					out[name] = "test"
				}
			}
		}
		return out
	}
	j.step("a feature its tests alone ask for does not build it", func(t *testing.T) {
		if got := failed(t, "own_library", "own_asks", "own_uses"); len(got) != 1 || got["own_uses"] != "build:1" {
			t.Errorf("the failed steps: %v, want build:1 of own_uses", got)
		}
	})
	j.step("a test that another crate's feature would leave out is run", func(t *testing.T) {
		if got := failed(t, "own_quiet", "own_loud"); len(got) != 1 || got["own_quiet"] != "test" {
			t.Errorf("the failed steps: %v, want the test of own_quiet", got)
		}
	})
}
