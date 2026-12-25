package e2e_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A normal day with one crate: check it, build it, test it, ask again with nothing changed, edit it, commit it, package it.
func TestJourneyNormalDay(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	stage3Files(j.envBox, "assert_eq!(stage3::one(), 1);")
	j.write("README.md", "docs\n")
	j.write("qualification-gate/src/main.go", "package main\n") // R5: only RightKit and the gate itself declare package steps
	helper := filepath.Join(j.tmp, "helper.pid")
	const compile = "cargo build --release --locked --offline"
	setting := either(runtime.GOOS == "windows", `set TAURI_CONFIG={"bundle":{"externalBin":null}}&& `, `TAURI_CONFIG='{"bundle":{"externalBin":null}}' `) // as a Tauri app has it; Prana's hub was compiled again on Windows
	j.plan(planOf([]map[string]any{check("counted", j.note("counted"), "reads", []string{"src"})}, map[string]any{
		"id": "app", "dir": ".", "reads": []string{"src", "tests", "Cargo.toml", "Cargo.lock"},
		"b":     []string{setting + "cargo test --workspace --locked --release --offline --no-run"},
		"build": []map[string]any{makes(compile, "release/libstage3.rlib")},
		"tests": []string{setting + "cargo test --workspace --locked --release --offline --lib --bins --tests"},
		"package": []any{compile, makes(stepCmd("made", "pkg.txt", "packed"), "pkg.txt"),
			stepCmd("spawn", helper, "300") + " && " + j.note("packaged")},
	}))
	calls := ""
	if runtime.GOOS != "windows" {
		calls = cargoCalls(t, j.envBox)
	}
	compiled := func() int { return len(compiles(calls)) }
	var built map[string]any

	j.step("the plan is shown and nothing is made", func(t *testing.T) {
		if err := os.RemoveAll(j.home); err != nil {
			t.Fatal(err)
		}
		contains(t, "the dry run", j.say(0, "preflight", "--dry-run"), `"id": "counted"`, `.gate.toml"`)
		if exists(j.home) {
			t.Error("a dry run made the gate home")
		}
	})

	j.step("preflight checks files nobody committed", func(t *testing.T) {
		doc := j.ask(0, "preflight", "--workspace", "app")
		rows := checkRows(doc)
		if doc["schema"] != "rustright.preflight/1" || doc["status"] != "pass" || rows["counted"]["status"] != "pass" || rows["standard"]["status"] != "pass" {
			t.Errorf("preflight: %v", doc)
		}
		if counts := doc["counts"].(map[string]any); counts["total"] != float64(len(rows)) || counts["pass"] != counts["total"] || counts["fail"] != float64(0) {
			t.Errorf("the counts: %v", counts)
		}
		dir := j.resultsOf(doc)
		if disk := readResult(t, dir, "preflight"); disk["status"] != "pass" || disk["tree"] != doc["tree"] {
			t.Errorf("preflight.json: %v", disk)
		}
		if snap := readResult(t, dir, "snapshot"); snap["schema"] != "rustright.snapshot/1" || snap["tree"] != doc["tree"] || snap["steps_from"] != ".gate.toml" ||
			snap["repo_key"] != stageKey(t, j.envBox) || snap["recorded_at"] == "" {
			t.Errorf("snapshot.json: %v", snap)
		}
		if exists(filepath.Join(j.home, "verdicts")) || exists(filepath.Join(j.home, "state", "gate.alive")) {
			t.Error("a compatibility verdict was written or a service started")
		}
		if j.noted() != "counted" || calls != "" && compiled() != 0 {
			t.Errorf("preflight packed or built to run its checks: %s", j.noted())
		}
		_, stored := gateJSON(t, j.envBox, "stored", "--to", "package")
		if stored["build_status"] != "missing" || stored["tests_status"] != "missing" {
			t.Errorf("a preflight pass reads as release readiness: %v", stored)
		}
	})

	j.step("a build compiles once and its tests need no compiler", func(t *testing.T) {
		built = j.ask(0, "build", "--workspace", "app")
		dir := j.resultsOf(built)
		build, test := readResult(t, dir, "build"), readResult(t, dir, "test")
		if build["schema"] != "rustright.build/1" || build["status"] != "pass" || test["schema"] != "rustright.test/1" || test["status"] != "pass" {
			t.Errorf("build.json %v, test.json %v", build, test)
		}
		if build["preflight_digest"] != fileSHA(t, filepath.Join(dir, "preflight.json")) || test["build_digest"] != fileSHA(t, filepath.Join(dir, "build.json")) {
			t.Errorf("the digests do not chain: %v %v", build["preflight_digest"], test["build_digest"])
		}
		if counts := test["counts"].(map[string]any); counts["total"] != float64(1) || counts["pass"] != float64(1) || at(test, "outcomes", 0, "name") != "test:1" {
			t.Errorf("the tests: %v", test)
		}
		steps, _ := at(build, "workspaces", "app", "steps").([]any)
		var kept any
		for _, s := range steps {
			name := s.(map[string]any)["name"].(string)
			if name == "build:1" {
				kept = at(s, "sha256", "release/"+j.ownCrate("libstage3")+".rlib")
			}
			if strings.HasPrefix(name, "package") {
				t.Errorf("build.json lists a package step nobody asked for: %v", s)
			}
		}
		if kept == nil || at(build, "workspaces", "app", "kind") != "cargo" {
			t.Errorf("build:1 stored: %v", steps)
		}
		if j.noted() != "" { // the check passed in preflight, and package steps are not asked for
			t.Errorf("a build ran a check that had passed, or a package step: %s", j.noted())
		}
		if calls == "" {
			return
		}
		var builds, tests []string
		for _, call := range compiles(calls) {
			if strings.Contains(call, "|build ") {
				builds = append(builds, call)
			} else if strings.Contains(call, "|test ") && !strings.Contains(call, " --doc") {
				tests = append(tests, call)
			}
		}
		if len(builds) != 1 || !strings.Contains(builds[0], "|"+j.buildDir()+"|") || !strings.HasPrefix(builds[0], filepath.Join(j.home, "builds")) ||
			!strings.Contains(builds[0], filepath.Join("out", "app")) {
			t.Errorf("cargo build calls for one build step: %v", builds)
		}
		if len(tests) != 1 {
			t.Errorf("the test step compiled again instead of running what b:1 built: %v", tests)
		}
	})

	j.step("committing the same files keeps their pass", func(t *testing.T) {
		before := compiled()
		sha := j.commit("the files that were built")
		stored := j.ask(0, "stored", "--to", "build")
		if stored["commit"] != sha || stored["tree"] != built["tree"] || stored["tests_status"] != "pass" || stored["class_a"] != "pass" ||
			stored["build_digest"] != built["build_digest"] || stored["test_digest"] != built["test_digest"] || stored["preflight_digest"] != built["preflight_digest"] {
			t.Errorf("gate stored after the commit: %v\nthe build: %v", stored, built)
		}
		if doc := j.ask(0, "build", "--workspace", "app"); len(ran(doc, "app")) != 0 || compiled() != before {
			t.Errorf("committing built again: %v", ran(doc, "app"))
		}
	})

	j.step("nothing changed and nothing is built again", func(t *testing.T) {
		var stored struct {
			Workspaces map[string]struct{ Stored []struct{ Folder string } }
		}
		if err := json.Unmarshal([]byte(j.say(0, "stored", "--to", "build")), &stored); err != nil || len(stored.Workspaces["app"].Stored) == 0 {
			t.Fatalf("nothing stored: %v", err)
		}
		folder, old := stored.Workspaces["app"].Stored[0].Folder, time.Now().Add(-90*24*time.Hour)
		for _, path := range []string{folder, folder + ".sums.json"} {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
		if !exists(out) {
			t.Errorf("no target folder at %s", out)
		}
		for _, rel := range []string{"cargo-timings/cargo-timing.html", "release/deps/stage3.stage3.0.rcgu.dwo", "release/stage3.dSYM/Contents/Info.plist"} {
			path := filepath.Join(out, filepath.FromSlash(rel)) // reports and debug files a tool left there
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(time.Now().String()), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		other := filepath.Join(j.tmp, "another-launcher") // another program starts Gate, with folders and variables of its own
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		j.env["SSOT_SESSION_ID"], j.env["TMPDIR"], j.env["TMP"], j.env["TEMP"] = "another", other, other, other
		j.env["PATH"] = other + string(os.PathListSeparator) + j.env["PATH"]
		if runtime.GOOS != "windows" { // another profile's spelling of the same Cargo home
			link := filepath.Join(j.tmp, "cargo-home-link")
			if err := os.Symlink(j.cargoHome, link); err != nil {
				t.Fatal(err)
			}
			j.env["CARGO_HOME"] = link
		}
		j.write("README.md", "docs, edited\n") // and a file no step reads
		before := compiled()
		doc := j.ask(0, "build", "--workspace", "app")
		if names := ran(doc, "app"); len(names) != 0 || compiled() != before || j.noted() != "" {
			t.Errorf("an unchanged build ran %v %s", names, j.noted())
		}
		for _, path := range []string{folder, folder + ".sums.json"} {
			if info, err := os.Stat(path); err != nil || time.Since(info.ModTime()) > time.Hour {
				t.Errorf("a reused build was not marked as used: %s %v", path, err)
			}
		}
		j.bin = gateAltBin // a Gate in another place, of another version
		contains(t, "the other gate", j.say(0, "version"), "9.9.9")
		if doc := j.ask(0, "build", "--workspace", "app"); len(ran(doc, "app")) != 0 || compiled() != before || j.noted() != "" {
			t.Errorf("replacing the gate invalidated work: %v %s", ran(doc, "app"), j.noted())
		}
	})

	j.step("a push from another profile finds the pass", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			cargoHome, rustup := j.env["CARGO_HOME"], j.env["RUSTUP_HOME"]
			if rustup == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					t.Fatal(err)
				}
				rustup = filepath.Join(home, ".rustup")
			}
			if info, err := os.Stat(rustup); err != nil || !info.IsDir() {
				t.Fatalf("the Rust home must exist before linking the other profile: %s (%v)", rustup, err)
			}
			j.env = maps.Clone(j.env)
			j.env["HOME"] = filepath.Join(j.tmp, "other-profile")
			for name, folder := range map[string]string{".cargo": cargoHome, ".rustup": rustup} {
				if err := errors.Join(os.MkdirAll(j.env["HOME"], 0o755), os.Symlink(folder, filepath.Join(j.env["HOME"], name))); err != nil {
					t.Fatal(err)
				}
			}
			delete(j.env, "CARGO_HOME")
			delete(j.env, "RUSTUP_HOME")
		}
		doc := j.ask(0, "stored", "--commit", "HEAD", "--to", "build")
		if missing, _ := at(doc, "workspaces", "app", "not_stored").([]any); len(missing) > 0 {
			t.Errorf("gate stored from another profile: %v", doc)
		}
	})

	j.step("a test record with a hole in it is no pass", func(t *testing.T) {
		path := filepath.Join(j.resultsOf(built), "test.json")
		good := []byte(readText(t, path))
		defer func() { _ = os.WriteFile(path, good, 0o644) }()
		for _, status := range []string{"fail", "pending", "cancelled", "missing"} {
			var doc map[string]any
			_ = json.Unmarshal(good, &doc)
			if status == "missing" {
				doc["outcomes"] = []any{} // no row at all: a test that printed nothing leaves no line to find
			} else {
				at(doc, "outcomes", 0).(map[string]any)["status"] = status
			}
			raw, _ := json.Marshal(doc)
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			if code, stored := gateJSON(t, j.envBox, "stored", "--commit", "HEAD", "--to", "build"); code != 2 || stored["tests_status"] != status {
				t.Errorf("%s: gate stored exited %d, tests_status %v", status, code, stored["tests_status"])
			}
		}
	})

	j.step("a package waits for the commit", func(t *testing.T) {
		lib := filepath.Join(j.repo, "src", "lib.rs")
		j.write("src/lib.rs", "//! edited\n"+readText(t, lib))
		contains(t, "a package of files nobody committed", j.say(2, "build", "--workspace", "app", "--to", "package"), "commit them first")
		if j.noted() != "" {
			t.Errorf("something ran before the refusal: %s", j.noted())
		}
	})

	j.step("a source edit is built, tested and packaged", func(t *testing.T) {
		j.commit("a source edit")
		said := j.say(0, "build", "--workspace", "app", "--to", "package")
		contains(t, "a build with one crate edited", said, "crates: 1 built, 0 reused (0%)")
		if !regexp.MustCompile(`package:1 .*crates: 0 built, 1 reused`).MatchString(said) {
			t.Errorf("the package step compiled again what the build had made:\n%s", said)
		}
		if j.noted() != "counted,packaged" {
			t.Errorf("the check and the package step ran %q", j.noted())
		}
		contains(t, "gate stored --to package", j.say(0, "stored", ".", "--to", "package"), `"pkg.txt"`, `"not_stored": []`)
		pid, err := strconv.Atoi(strings.TrimSpace(readText(t, helper)))
		if err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
				t.Fatalf("helper %d outlived the package step that left it", pid)
			}
		}
	})
	// Legion links a gate to the run that is there for `gate status` and `gate cancel`, also when every step is stored (Adrian's Circle order, 25 December 2026).
	j.step("a run says its number first and in its answer", func(t *testing.T) {
		seen := map[string]bool{}
		number := regexp.MustCompile(`(?m)^run ([0-9]+-[0-9a-f]+)\r?$`)
		says := func(code int, args ...string) {
			t.Helper()
			for _, form := range [][]string{args, append(slices.Clone(args), "--json")} {
				got, out, said := j.gate(form...)
				lines := number.FindAllStringSubmatch(said, -1)
				if got != code || len(lines) != 1 || !strings.HasPrefix(said, "run ") || seen[lines[0][1]] {
					t.Fatalf("gate %v: exit %d, its number must be said once, first, and be new:\n%s", form, got, said)
				}
				seen[lines[0][1]] = true
				if strings.Contains(out, "\nrun ") {
					t.Errorf("gate %v: the number is among what programs read:\n%s", form, out)
				}
				if doc := (map[string]any{}); len(form) > len(args) {
					if err := json.Unmarshal([]byte(out), &doc); err != nil || doc["run_id"] != lines[0][1] {
						t.Errorf("gate %v: %v, run_id %v, said %s", form, err, doc["run_id"], lines[0][1])
					}
				}
			}
		}
		says(0, "preflight", "--workspace", "app")
		says(0, "build", "--workspace", "app") // all stored
		says(2, "build", "--workspace", "no-such")
		// A full disk refuses what would write on it, and not the answer that everything is stored.
		floor := j.env["GATE_DISK_FLOOR_MB"]
		defer func() { j.env["GATE_DISK_FLOOR_MB"] = floor }()
		j.env["GATE_DISK_FLOOR_MB"] = "999999999999"
		says(0, "build", "--workspace", "app")
		if _, _, said := j.gate("stored", "."); number.MatchString(said) {
			t.Errorf("gate stored runs nothing and has no number:\n%s", said)
		}
	})
	// Found by the audits of 26 December 2026: with everything else stored the package is the first compile. It waited in line, a file changed, the build was to
	// start anew, and nobody asked for that answer: "pass", and no package.
	j.step("a package whose files change while it waits in line is not said to be made", func(t *testing.T) {
		lib := filepath.Join(j.repo, "src", "lib.rs")
		j.write("src/lib.rs", "//! before the package\n"+readText(t, lib))
		j.commit("before the package")
		j.say(0, "build", "--workspace", "app")
		release := sync.OnceFunc(holdLane(t, j.envBox))
		defer release()
		going := j.start(j.repo, "build", "--workspace", "app", "--to", "package")
		until(t, "the package waits in line", func() bool { return strings.Contains(going.err(), "waiting for the machine's compile lane") })
		j.write("src/lib.rs", "//! while it waits\n"+readText(t, lib))
		release()
		if code := going.ends(); code != 2 || !strings.Contains(going.out()+going.err(), "folder-changed: src/lib.rs changed") {
			t.Errorf("exit %d for a package whose files changed:\n%s\n%s", code, going.out(), going.err())
		}
		j.commit("the edit")
		contains(t, "the package of the edit", j.say(0, "build", "--workspace", "app", "--to", "package"), "package:1")
	})

	j.step("a doctest that fails stops the build", func(t *testing.T) {
		stage3Files(j.envBox, "assert_eq!(stage3::one(), 2);")
		contains(t, "a failing doctest", j.say(1, "build", "--workspace", "app"), "fail     b:1", "doctest failed", "not-run  test:1")
	})

	j.step("fetch and lock need no service", func(t *testing.T) {
		j.ask(0, "fetch")
		j.ask(0, "lock", "--offline")
		if exists(filepath.Join(j.home, "state", "gate.alive")) {
			t.Error("a service was running")
		}
	})
}

// stage3Files is a crate whose tests check where and how Stage 3 runs them: with the package folder as the working directory, Cargo's
// variables set, and no cargo to be had.
func stage3Files(b *envBox, doctest string) {
	b.t.Helper()
	b.write("Cargo.toml", "[package]\nname = \"stage3\"\nversion = \"0.3.1\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("src/lib.rs", "/// ```\n/// "+doctest+"\n/// ```\npub fn one() -> u32 {\n    1\n}\n\n"+
		"#[cfg(test)]\nmod tests {\n    #[test]\n    fn the_unit_test_sees_its_package() {\n"+
		"        assert_eq!(env!(\"CARGO_PKG_VERSION\"), \"0.3.1\");\n"+
		"        assert_eq!(std::env::var(\"CARGO_PKG_NAME\").unwrap(), \"stage3\");\n"+
		"        let dir = std::env::var(\"CARGO_MANIFEST_DIR\").unwrap();\n"+
		"        assert_eq!(std::fs::canonicalize(&dir).unwrap(), std::fs::canonicalize(std::env::current_dir().unwrap()).unwrap());\n"+
		"        assert!(std::path::Path::new(&dir).join(\"Cargo.toml\").exists());\n    }\n}\n")
	b.write("tests/stage3.rs", "#[test]\nfn the_tests_have_no_cargo() {\n"+
		"    assert!(!std::process::Command::new(\"cargo\").arg(\"--version\").output().map(|o| o.status.success()).unwrap_or(false));\n"+
		"    assert!(!std::process::Command::new(\"rustc\").arg(\"-vV\").output().map(|o| o.status.success()).unwrap_or(false));\n"+
		"    assert_eq!(stage3::one(), 1);\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
}
