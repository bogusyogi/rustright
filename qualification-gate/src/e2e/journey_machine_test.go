package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func lineWith(t *testing.T, out, with string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, with) {
			return strings.TrimSpace(l)
		}
	}
	t.Errorf("no line with %q: %s", with, out)
	return ""
}

// One machine with several Claude profiles: Gate is installed and replaced, and all of them share one record and one build folder.
func TestJourneyOneMachineManyProfiles(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	installed := filepath.Join(j.tmp, "installed", "gate"+exeExt)
	const folder = "one build folder for this machine: "

	j.step("Gate installs, is replaced while it runs, and says what it is", func(t *testing.T) {
		if out := j.say(0, "version"); !strings.HasPrefix(out, "simple-gate 0.6.39 ") {
			t.Errorf("gate version: %q", out)
		}
		if j.say(0, "version", "--install-bin", "--to", installed); fileSHA(t, installed) != fileSHA(t, gateBin) {
			t.Error("the installed bytes are not the program's")
		}
		blocker := filepath.Join(j.tmp, "a-file")
		_ = os.WriteFile(blocker, nil, 0o644)
		if code, out, _ := j.gate("version", "--install-bin", "--to", filepath.Join(blocker, "gate"+exeExt)); code == 0 || strings.Contains(out, "simple-gate") {
			t.Errorf("an install that failed reads as done: %d %s", code, out)
		}
		pinned := must(json.Marshal(map[string]any{"cmd": []string{installed}, "sha256": []string{fileSHA(t, installed)}}))
		if err := os.WriteFile(filepath.Join(j.home, "floor.json"), pinned, 0o644); err != nil {
			t.Fatal(err)
		}
		hold := j.held(filepath.Join(j.tmp, "hold"))
		j.plan(planOf([]map[string]any{check("slow", stepCmd("hold", hold))}))
		id := detached(t, j.envBox, "preflight")
		j.bin = installed
		using := j.start(j.repo, "wait", id, "--timeout", "2400") // the installed program is in use while it is replaced
		before := fileSHA(t, installed)
		j.bin = gateAltBin
		if j.say(0, "status", id); fileSHA(t, installed) != before {
			t.Error("running a candidate changed the installed program")
		}
		j.say(0, "version", "--install-bin", "--to", installed)
		letGo(t, hold)
		using.passes("the program that was replaced while it ran")
		if fileSHA(t, installed) != fileSHA(t, gateAltBin) {
			t.Error("the installed bytes are not the candidate's")
		}
		j.bin = installed
		if out := j.say(0, "version"); !strings.HasPrefix(out, "simple-gate 9.9.9 ") {
			t.Errorf("the installed program reports another version than its bytes: %q", out)
		}
		j.say(0, "preflight")
		_, _, _ = j.gate("standin", "block", j.cargoHome)
		contains(t, "doctor", j.say(0, "doctor"), "simple-gate 9.9.9")
		if left, _ := filepath.Glob(installed + ".tmp.*"); len(left) != 0 || exists(filepath.Join(j.home, "state", "gate.alive")) {
			t.Errorf("the install left files behind, or doctor started a service: %v", left)
		}
		_, _, _ = j.gate("standin", "unblock")
	})

	j.step("its own place is fixed and the build folder takes no override", func(t *testing.T) {
		account := filepath.Join(j.tmp, "account")
		j.env["HOME"], j.env["USERPROFILE"], j.env["LOCALAPPDATA"] = account, account, filepath.Join(account, "AppData", "Local")
		place := map[string]string{
			"darwin":  filepath.Join(account, "Library", "RustRight", "bin", "gate"),
			"windows": filepath.Join(account, "AppData", "Local", "RustRight", "bin", "gate.exe"),
			"linux":   filepath.Join(account, ".local", "bin", "gate"),
		}[runtime.GOOS]
		version := j.say(0, "version")
		_, doctor, _ := j.gate("doctor")
		if j.say(0, "version", "--install-bin"); !exists(place) {
			t.Fatalf("not installed at %s", place)
		}
		j.bin = place
		j.env["GATE_CACHE_DIR"], j.env["CARGO_TARGET_DIR"] = account, account
		_, again, _ := j.gate("doctor")
		if j.say(0, "version") != version || lineWith(t, again, folder) != lineWith(t, doctor, folder) {
			t.Errorf("the installed gate is another one: %s", again)
		}
		j.say(2, "doctor", "--set-cache", account)
		j.say(2, "doctor", "--set-home", "relative/home")
	})

	j.step("every profile reads the account's record and builds in its folder", func(t *testing.T) {
		raw, err := os.ReadFile(gateBin)
		if err != nil {
			t.Fatal(err)
		}
		// The fixture's disposable Cargo home provides the guard. The two profiles
		// share it and the runner's installed Rust toolchain, not a real user's config.
		j.say(0, "standin", "block", j.cargoHome)
		defer j.say(0, "standin", "unblock")
		doctor := func(profile, home string) string {
			profile = "doctor-" + profile
			own := filepath.Join(j.tmp, "profile-"+profile)
			bin := filepath.Join(own, "RustRight", "bin", filepath.Base(gateBin)) // a copy of its own
			if !exists(bin) {
				if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(bin, raw, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			c := exec.Command(bin, "doctor")
			c.Dir, c.Env = j.tmp, append(j.asProfile(profile), "GATE_HOME="+home)
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("doctor from %s (GATE_HOME=%q): %v\n%s", profile, home, err, out)
			}
			return string(out)
		}
		one, two := doctor("one", ""), doctor("two", "")
		for _, with := range []string{"is writable", folder} {
			if a, b := lineWith(t, one, with), lineWith(t, two, with); a != b || strings.Contains(a, j.tmp) {
				t.Errorf("two profiles differ, or one has a folder of its own:\n%s\n%s", a, b)
			}
		}
		own := filepath.Join(j.tmp, "from-env")
		if out := doctor("two", own); !strings.Contains(lineWith(t, out, "is writable"), own) || lineWith(t, out, folder) != lineWith(t, one, folder) {
			t.Errorf("GATE_HOME did not win, or it changed the build folder: %s", out)
		}
	})

	// Two checkouts of one project: the crates have the same names.
	project := func(b *envBox, says string) {
		b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"base\", \"app\"]\n"+release)
		b.write("base/Cargo.toml", crate("jrn_base"))
		b.write("base/src/lib.rs", "pub fn says() -> &'static str {\n    \""+says+"\"\n}\n")
		b.write("app/Cargo.toml", crate("jrn_top", `jrn_base = { path = "../base" }`))
		b.write("app/src/lib.rs", "pub fn says() -> &'static str {\n    jrn_base::says()\n}\n")
		b.write(".gitignore", "target/\n")
		cargoIn(b, b.repo, "generate-lockfile", "--offline")
		b.plan(planOf([]map[string]any{check("ok", stepCmd("pass"))}, map[string]any{"id": "app", "dir": ".", "kind": "cargo",
			"b": []string{stepCmd("pass")}, "build": []string{"cargo build --release --locked --offline --workspace"}}))
	}
	r1, r2 := j.project("r-one"), j.project("r-two")
	project(r1, "one")
	project(r2, "two")
	build := func(t *testing.T, b *envBox, env []string, want string) {
		t.Helper()
		r := b.startWith(env, nil, b.repo, "build", "--workspace", "app")
		if code := r.ends(); code != 0 || !strings.Contains(r.out(), want) {
			t.Fatalf("%s: exit %d, want %q in\n%s%s", b.repo, code, want, r.out(), r.err())
		}
	}
	owner := func(t *testing.T) any {
		var registry map[string]map[string]any
		_ = json.Unmarshal([]byte(readText(t, j.sharedDir("members.json"))), &registry)
		if got := registry["jrn_base"]; got["rel_dir"] != "base" || got["repo_key"] == "" {
			t.Errorf("whose crate this is: %v", got)
		}
		return registry["jrn_base"]["repo_key"]
	}
	plant := func(t *testing.T) (marks []string) { // a file in each unit folder of the crate tells whether the folder was taken out
		t.Helper()
		units, _ := filepath.Glob(filepath.Join(j.buildDir(), "*", "release", "build", "jrn_base", "*")) // under the machine's triple: every Cargo step names it
		if len(units) == 0 {
			t.Fatal("no units of jrn_base in the shared build folder")
		}
		for _, unit := range units {
			marks = append(marks, filepath.Join(unit, "planted"))
			if err := os.WriteFile(marks[len(marks)-1], nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return marks
	}

	j.step("what one profile compiled another uses", func(t *testing.T) {
		build(t, r1, j.asProfile("one"), "crates: 2 built, 0 reused (0%)")
		asked := r1.startWith(j.asProfile("two"), nil, r1.repo, "stored", "--to", "build")
		if code := asked.ends(); code != 0 || !strings.Contains(asked.out(), `"not_stored": []`) {
			t.Errorf("what profile one built is not stored for profile two: %d %s", code, asked.out())
		}
		build(t, r1, j.asProfile("two"), "cached   build:1")
		r1.write("app/src/lib.rs", "//! edited\n"+readText(t, filepath.Join(r1.repo, "app", "src", "lib.rs")))
		build(t, r1, j.asProfile("two"), "crates: 1 built, 1 reused (50%)")
		for _, profile := range []string{"one", "two"} {
			if own := filepath.Join(j.tmp, "profile-"+profile, "cache"); exists(own) {
				t.Errorf("profile %s has a build folder of its own: %s", profile, own)
			}
		}
	})

	j.step("a second checkout takes the crates over, once", func(t *testing.T) {
		first, marks := owner(t), plant(t)
		build(t, r2, j.envList(), "crates: 2 built")
		if slices.ContainsFunc(marks, exists) {
			t.Error("the first checkout's units were still there when the second compiled")
		}
		if owner(t) == first {
			t.Error("the second checkout did not take the name over")
		}
		marks = plant(t)
		r2.write("app/src/lib.rs", "//! edited\n"+readText(t, filepath.Join(r2.repo, "app", "src", "lib.rs")))
		build(t, r2, j.envList(), "crates: 1 built, 1 reused")
		if !slices.ContainsFunc(marks, exists) {
			t.Error("a second compile by the same owner took its units out")
		}
		r1.write("app/src/lib.rs", "//! edited again\n"+readText(t, filepath.Join(r1.repo, "app", "src", "lib.rs")))
		build(t, r1, j.envList(), "crates: 2 built")
		if slices.ContainsFunc(marks, exists) {
			t.Error("the first checkout's return did not take the second's units out")
		}
	})

	j.step("a runner that lost its own folder still uses the shared one", func(t *testing.T) {
		marks := plant(t)
		if err := os.RemoveAll(j.home); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(j.home, 0o755)
		build(t, r1, j.envList(), "crates: 0 built, 2 reused")
		if !slices.ContainsFunc(marks, exists) || !exists(filepath.Join(r1.repo, "app", "src", "lib.rs")) {
			t.Error("losing the private folder took out shared units or the checkout")
		}
	})

	j.step("programs left by a test run that died are removed", func(t *testing.T) {
		gone := exec.Command(testStepBin, "pass")
		if err := gone.Run(); err != nil {
			t.Fatal(err)
		}
		left := func(owner int) string {
			dir, err := os.MkdirTemp("", "gate-e2e-bins-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			_ = os.WriteFile(filepath.Join(dir, "owner"), []byte(strconv.Itoa(owner)), 0o644)
			return dir
		}
		dead, live := left(gone.Process.Pid), left(os.Getpid())
		sweepLeftPrograms()
		if exists(dead) || !exists(live) {
			t.Errorf("dead owner's folder kept: %v; live owner's folder kept: %v", exists(dead), exists(live))
		}
	})
}

// One crate made awkward in every way an app's has been, on a machine that refuses every compile outside Gate.
func TestJourneyAwkwardCrates(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	const compile, test = "cargo build --release --locked --offline", "cargo test --release --locked --offline --lib --bins --tests"
	reads := []string{"src", "src-tauri", "build.rs", "Cargo.toml", "Cargo.lock"}
	app := func(more map[string]any) {
		more["id"], more["dir"], more["kind"], more["reads"] = "app", ".", "cargo", reads
		j.plan(planOf(nil, more))
	}
	j.write("Cargo.toml", crate("jrn_shapes")+release)
	j.write("rust-toolchain.toml", pin)
	j.write("build.rs", "fn main() {}\n")
	j.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	j.write("src-tauri/notes.txt", "x\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	config := filepath.Join(j.cargoHome, "config.toml")

	j.step("Gate's block in Cargo's config is its own and nothing else", func(t *testing.T) {
		mine := "[build]\njobs = 3\n"
		if err := os.WriteFile(config, []byte(mine), 0o644); err != nil {
			t.Fatal(err)
		}
		contains(t, "standin status", j.say(0, "standin", "status"), "none")
		j.say(0, "standin", "unblock")
		if raw := readText(t, config); raw != mine {
			t.Errorf("the user's own Cargo config was changed: %q", raw)
		}
		j.say(2, "standin", "bogus")
		stale := "# simple-gate: begin (added by `gate standin block`)\n[build]\nrustc-wrapper = \"" + filepath.ToSlash(filepath.Join(j.tmp, "gone", "gate-rustc")) + "\"\n# simple-gate: end\n"
		if err := os.WriteFile(config, []byte(stale), 0o644); err != nil {
			t.Fatal(err)
		}
		app(map[string]any{"b": []string{compile}})
		j.say(0, "build", "--workspace", "app") // a block an earlier gate left, whose program is gone, does not stop a build
		contains(t, "standin unblock", j.say(0, "standin", "unblock"), "removed")
		if strings.Contains(readText(t, config), "rustc-wrapper") {
			t.Error("the block is still there")
		}
	})

	j.step("a compile outside Gate is refused on the whole machine", func(t *testing.T) {
		_ = os.WriteFile(config, []byte("[net]\nretry = 1\n"), 0o644)
		j.say(0, "standin", "block", j.cargoHome)
		j.say(0, "standin", "block", j.cargoHome) // again changes nothing
		if raw := readText(t, config); strings.Count(raw, "rustc-wrapper") != 1 || !strings.Contains(raw, "retry = 1") {
			t.Errorf("the block in Cargo's config: %s", raw)
		}
		contains(t, "gate doctor", j.say(0, "doctor"), "ok    compiles outside Gate are refused")
		j.write("src/lib.rs", "//! edited\npub fn one() -> u32 {\n    1\n}\n")
		for _, args := range [][]string{{"build", "--offline"}, {"check", "--offline"}, {"test", "--offline", "--no-run"}, {"build", "--offline", "--target-dir", filepath.Join(j.tmp, "elsewhere")}} {
			c := exec.Command("cargo", args...)
			c.Dir = j.repo
			for _, pair := range j.envList() { // a plain shell: no wrapper of Gate's
				if !strings.HasPrefix(pair, "RUSTC_W") && !strings.HasPrefix(pair, "GATE_") {
					c.Env = append(c.Env, pair)
				}
			}
			if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "started outside Gate and is refused") {
				t.Errorf("cargo %v outside Gate: %v\n%s", args, err, out)
			}
		}
	})

	j.step("a preflight compiles nothing, however the compile is spelled", func(t *testing.T) {
		shims := filepath.Join(j.tmp, "other-home", "bin", "native") // another gate's stand-ins, first on the path
		_ = os.MkdirAll(shims, 0o755)
		raw, err := os.ReadFile(testStepBin) // run as rustc -vV it exits 2
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"rustc", "cargo"} {
			if err := os.WriteFile(filepath.Join(shims, name+exeExt), raw, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		j.env["PATH"] = shims + string(os.PathListSeparator) + j.env["PATH"]
		wrapper := either(runtime.GOOS == "windows", `"%RUSTC_WRAPPER%"`, `"$RUSTC_WRAPPER"`)
		j.write("asks.args", "-vV\n")
		j.write("compiles.args", "--crate-name\nfrom_a_response_file\n--crate-type\nlib\nsrc/lib.rs\n")
		j.plan(planOf([]map[string]any{check("builds", compile), check("indirect", stepCmd("run", "cargo", "b", "--release", "--locked", "--offline")),
			check("compiles", wrapper+" rustc @compiles.args"), check("asks", wrapper+" rustc @asks.args"),
			check("metadata", "cargo metadata --locked --offline --format-version 1"), check("version", "rustc -vV && cargo -V")}))
		rows := checkRows(j.ask(1, "preflight"))
		for id, want := range map[string]string{"builds": "fail", "indirect": "fail", "compiles": "fail", "asks": "pass", "metadata": "pass", "version": "pass"} {
			log := readText(t, fmt.Sprint(rows[id]["log"]))
			if rows[id]["status"] != want {
				t.Errorf("%s: %v, want %s\n%s", id, rows[id]["status"], want, log)
			}
			if want == "fail" && id != "compiles" {
				contains(t, id, log, "preflight compiles no Rust")
			} else if id == "compiles" {
				contains(t, id, log, "from_a_response_file")
			}
		}
		for _, name := range []string{"asks.args", "compiles.args"} {
			_ = os.Remove(filepath.Join(j.repo, name))
		}
	})

	j.step("a test step may not compile, and one with nothing to compile runs", func(t *testing.T) {
		app(map[string]any{"b": []string{stepCmd("pass")}, "tests": []string{compile}})
		doc := j.ask(1, "build", "--workspace", "app")
		if at(doc, "test", "status") == "pass" {
			t.Errorf("a test step compiled outside the line: %v", doc)
		}
		app(map[string]any{"b": []string{compile}, "tests": []string{test}}) // the tests are not built
		contains(t, "a test step that has to compile", j.say(1, "build", "--workspace", "app"), "a test step compiles no Rust")
		app(map[string]any{"b": []string{compile, test + " --no-run"}, "tests": []string{test}})
		j.say(0, "build", "--workspace", "app")
	})

	j.step("a test step cannot compile with rustdoc either", func(t *testing.T) {
		rustdoc := either(runtime.GOOS == "windows", `"%RUSTDOC%"`, `"$RUSTDOC"`)
		app(map[string]any{"b": []string{stepCmd("pass")}, "tests": []string{rustdoc + " --test --crate-name stage_three_doc src/lib.rs"}})
		contains(t, "a test step that calls rustdoc", j.say(1, "build", "--workspace", "app"), "a test step compiles no Rust")
	})

	// On the Dell a setting in front made the command one Gate did not read: Cargo was run for it, with the setting, and had to compile.
	j.step("a test command with a setting in front runs the tests the build made", func(t *testing.T) {
		j.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-env-changed=SSOT_SETTING\");\n"+
			"    println!(\"cargo:rustc-env=SSOT_SEEN={}\", std::env::var(\"SSOT_SETTING\").unwrap_or_default());\n}\n")
		setting := either(runtime.GOOS == "windows", "set SSOT_SETTING=1&& ", "SSOT_SETTING=1 ")
		app(map[string]any{"b": []string{compile, test + " --no-run"}, "tests": []string{setting + test}})
		j.say(0, "build", "--workspace", "app")
	})

	j.step("a library or a file the machine withholds is the machine's fault", func(t *testing.T) {
		for _, hosted := range []bool{false, true} {
			j.env["GITHUB_ACTIONS"] = strconv.FormatBool(hosted)
			for _, why := range []string{"The system library `ssot-absent` required by crate `ssot-nolib` was not found.",
				"error: could not write output to /cache/tauri.rcgu.o: Operation not permitted (os error 1)"} {
				j.write("build.rs", "fn main() {\n    eprintln!(\""+why+"\");\n    std::process::exit(1);\n}\n")
				app(map[string]any{"b": []string{compile}})
				contains(t, "the machine failure", j.say(2, "build", "--workspace", "app"), "FLAG", "a fault of the machine")
			}
			if notices := readOr(j.ledger + ".notices"); runtime.GOOS == "darwin" && !strings.Contains(notices, "a fault of the machine") {
				t.Errorf("the notices did not go to the tests' stand-in: %q", notices)
			}
			chat := readOr(j.ledger + ".chat")
			if hosted {
				if chat != "" {
					t.Errorf("a hosted runner called the watchdog stand-in: %q", chat)
				}
			} else {
				if !strings.Contains(chat, "watchdog") || !strings.Contains(chat, "a fault of the machine") {
					t.Errorf("the flags did not go to the watchdog stand-in: %q", chat)
				}
				if err := os.Remove(j.ledger + ".chat"); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		}
	})

	j.step("generated code and a command line of 32767 characters", func(t *testing.T) {
		j.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n    let out = std::env::var(\"OUT_DIR\").unwrap();\n"+
			"    std::fs::write(out + \"/made.rs\", \"pub fn made() -> u32 { 7 }\").unwrap();\n"+
			"    for i in 0..1500 {\n        println!(\"cargo::rustc-check-cfg=cfg(ssot_wide_{i})\");\n        println!(\"cargo::rustc-cfg=ssot_wide_{i}\");\n    }\n}\n")
		j.write("src/lib.rs", "//! ```\n//! assert!(cfg!(ssot_wide_0) && cfg!(ssot_wide_1499));\n//! assert_eq!(jrn_shapes::made(), 7);\n//! ```\ninclude!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n\n"+
			`#[cfg(test)]
mod tests {
    #[test]
    fn generated() {
        assert_eq!(super::made(), 7);
        let expected: Vec<_> = std::iter::once(String::from("generated"))
            .chain((0..400).map(|i| format!("no_such_test_{i:03}")))
            .collect();
        let actual: Vec<_> = std::env::args().skip(1).collect();
        assert!(actual == expected, "wide-argv-witness: test arguments changed");
    }
}
`)
		wide := []string{"generated"}
		for i := 0; i < 400; i++ {
			wide = append(wide, fmt.Sprintf("no_such_test_%03d", i))
		}
		const libTests = "cargo test --workspace --locked --release --offline --lib"
		app(map[string]any{"b": []string{libTests + " --no-run"},
			"tests": []string{libTests + " -- " + strings.Join(wide, " ")}})
		said := j.say(0, "build", "--workspace", "app")
		log := func(step string) string {
			_, tail, _ := strings.Cut(said, "app "+step+" runs, log ")
			name, _, _ := strings.Cut(tail, "\n")
			return readText(t, strings.TrimSpace(name))
		}
		contains(t, "the wide test command", log("test:1"), "1 passed")
		if text := log("b:1"); !strings.Contains(text, "Doc-tests") || !strings.Contains(text, "1 passed") || !strings.Contains(text, "ssot_wide_1499") {
			t.Error("the doctest did not run with its end-to-end cfg controls")
		}
		// Only the middle of one unused filter changes. A zero-error build, the
		// final filter still present, or the generated test merely running must not pass.
		wide[200] = "no_such_test_changed"
		app(map[string]any{"b": []string{libTests + " --no-run"},
			"tests": []string{libTests + " -- " + strings.Join(wide, " ")}})
		said = j.say(1, "build", "--workspace", "app")
		contains(t, "the real test diagnosed the changed argument", log("test:1"), "wide-argv-witness: test arguments changed")
	})

	j.step("an app's own compile and the steps beside it share their crates", func(t *testing.T) {
		j.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-env-changed=MACOSX_DEPLOYMENT_TARGET\");\n}\n")
		j.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		for asked, want := range map[string]string{"14.0": "14.0", "": "10.13"} { // Tauri's own default is 10.13
			_ = os.WriteFile(j.ledger, nil, 0o644)
			j.write("src-tauri/tauri.conf.json", `{"bundle":{"macOS":{"minimumSystemVersion":"`+asked+`"}}}`)
			app(map[string]any{"b": []string{compile}, "tests": []string{stepCmd("envdump", j.ledger, "tests", "MACOSX_DEPLOYMENT_TARGET")},
				"build": []string{either(exeExt != "", `set "MACOSX_DEPLOYMENT_TARGET=`+want+`" && `, "MACOSX_DEPLOYMENT_TARGET="+want+" ") + compile}})
			said := j.say(0, "build", "--workspace", "app")
			_, tail, found := strings.Cut(said, "app build:1 runs, log ")
			name, _, _ := strings.Cut(tail, "\n")
			if !found {
				t.Fatalf("the app's build did not run: %s", said)
			}
			if log := readText(t, strings.TrimSpace(name)); strings.Contains(log, "Compiling jrn_shapes") || !strings.Contains(log, "Fresh jrn_shapes") {
				t.Errorf("minimum %s: the app's build compiled again what the step before it had built:\n%s", want, log)
			}
			if env := j.ledgerEvents("env"); len(env) != 1 || at(env[0], "env", "MACOSX_DEPLOYMENT_TARGET") != want {
				t.Errorf("the tests were given another target than the app: %v, want %s", env, want)
			}
		}
	})
}

// Projects with no Rust of their own: a Go tool and a web app. Neither waits for the compile line.
func TestJourneyGoAndWeb(t *testing.T) {
	j := newJourney(t)
	version := goToolchain(t)
	j.placed = true // it holds the machine's line: whoever has a place may be waiting for that
	goWorkspace := func(more map[string]any) map[string]any {
		ws := map[string]any{"id": "tool", "dir": ".", "kind": "go", "toolchain": version, "reads": []string{"go.mod", "main.go", "main_test.go", "lib"}}
		for k, v := range more {
			ws[k] = v
		}
		return ws
	}
	name := "example.org/" + filepath.Base(j.tmp)
	source := "package main\n\nimport \"" + name + "/lib\"\n\nfunc main() { println(lib.One()) }\n"
	compiled := func(t *testing.T, said string) []string {
		t.Helper()
		_, tail, found := strings.Cut(said, "tool build:1 runs, log ")
		log, _, _ := strings.Cut(tail, "\n")
		if !found {
			t.Fatalf("the Go build did not run: %s", said)
		}
		return strings.Split(strings.ReplaceAll(readText(t, strings.TrimSpace(log)), "\r\n", "\n"), "\n")
	}

	j.step("a Go project is held to Go's steps and no Rust rule", func(t *testing.T) {
		j.write("go.mod", "module "+name+"\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
		j.write("main.go", source)
		j.write("lib/lib.go", "package lib\n\nfunc One() int { return 1 }\n")
		j.write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
		j.git("add", "-A")
		j.say(0, "preflight")
		j.write(".gate.toml", "[workspace.probe]\ndir = \".\"\nkind = \"go\"\ntoolchain = \""+version+"\"\n")
		contains(t, "the steps of a Go module", j.say(0, "preflight", "--dry-run"), "go test -count=1 -timeout=55m ./...")
	})

	// ScrapeRight and RightPass, 23 December 2026: a build of Go workspaces alone was refused for a Cargo.lock that could not be refreshed.
	j.step("a Cargo lock that is out of date stops the crate it is of, and no Go workspace beside it", func(t *testing.T) {
		requireCargo(t)
		j.write("side/Cargo.toml", "[package]\nname = \"side\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
		j.write("side/Cargo.lock", "version = 4\n\n[[package]]\nname = \"side\"\nversion = \"0.0.9\"\n\n[[package]]\nname = \"moved-out\"\nversion = \"0.1.0\"\n") // and a crate that is no longer here
		j.write("side/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
		j.write(".gate.toml", "[workspace.probe]\ndir = \".\"\nkind = \"go\"\ntoolchain = \""+version+"\"\n") // the crate is found by its manifest
		if said := j.say(0, "build", "--workspace", "probe"); strings.Contains(said, "lock-side") || !strings.Contains(said, "workspace probe: pass") {
			t.Errorf("a Go workspace was asked about a crate's lock, or was not built:\n%s", said)
		}
		if code, out, errOut := j.gate("build", "--workspace", "side"); code == 0 || !strings.Contains(out+errOut, "lock-side") {
			t.Errorf("a crate with a lock that is out of date was built (exit %d):\n%s%s", code, out, errOut)
		}
		_ = os.RemoveAll(filepath.Join(j.repo, "side"))
		_ = os.Remove(filepath.Join(j.repo, "rust-toolchain.toml"))
	})

	j.step("it builds, stores and tests while another project compiles Rust", func(t *testing.T) {
		delete(j.env, "GOCACHE")
		delete(j.env, "GOFLAGS")
		release := holdLane(t, j.envBox)
		defer release()
		out := either(runtime.GOOS == "windows", `"%GATE_TARGET_DIR%\tool"`, `"$GATE_TARGET_DIR/tool"`)
		j.plan(planOf(nil, goWorkspace(map[string]any{"build": []any{makes("go build -v -o "+out+" .", "tool")}, "tests": []string{"go test -count=1 ."}}),
			map[string]any{"id": "script", "dir": ".", "reads": []string{"main.go"}, "build": []string{stepCmd("pass")}}))
		// The earlier Go workspace can already have compiled lib. Change its input before witnessing a cold compile.
		j.write("lib/lib.go", "package lib\n\nfunc One() int { return 2 }\n")
		if first := compiled(t, j.say(0, "build", "--workspace", "tool")); !slices.Contains(first, name+"/lib") {
			t.Errorf("the first build did not compile the library: %q", first)
		}
		doc := j.ask(0, "build", "--workspace", "tool")
		if at(doc, "build", "workspaces", "tool", "kind") != "go" || at(doc, "build", "workspaces", "tool", "steps", 0, "sha256", "tool") == nil || at(doc, "test", "counts", "total") != float64(1) {
			t.Errorf("the Go output or its test was not stored: %v", doc)
		}
		j.write("main.go", "// edited\n"+source)
		said := j.say(0, "build", "--workspace", "tool", "--workspace", "script")
		if second := compiled(t, said); slices.Contains(second, name+"/lib") {
			t.Errorf("an unchanged Go package was compiled again: %q", second)
		}
		if strings.Contains(said, "waiting for") || !exists(filepath.Join(j.home, "go-build")) {
			t.Errorf("a build with no Rust stood in the line, or has no Go cache of its own: %s", said)
		}
	})

	j.step("it is built and tested while its own repository compiles and tests something else, and both are stored", func(t *testing.T) {
		hold := filepath.Join(j.tmp, "hold-same-repo")
		_ = j.held(hold)
		slow := map[string]any{"id": "slow", "dir": ".", "kind": "node", "reads": []string{"main.go"}, "build": []string{stepCmd("hold", hold)}, "tests": []string{stepCmd("pass")}}
		j.plan(planOf(nil, goWorkspace(map[string]any{"build": []string{"go build -o " + os.DevNull + " ."}, "tests": []string{"go test -count=1 ."}}), slow))
		other := j.start(j.repo, "build", "--workspace", "slow")
		until(t, "the other build of the repository is at work", func() bool {
			at, _ := j.ask(0, "status", "--folder", j.repo)["running"].([]any)
			return len(at) == 1
		})
		tool := j.start(j.repo, "build", "--workspace", "tool")
		until(t, "the Go build ends or waits", func() bool {
			select {
			case <-tool.ended:
				return true
			default:
				return strings.Contains(tool.err(), "waiting for")
			}
		})
		if strings.Contains(tool.err(), "waiting for") {
			t.Errorf("a Go build waited for a build of its own repository: %s", tool.err())
		}
		letGo(t, hold) // only now can the other build end
		tool.passes("the Go build beside another of its repository")
		other.passes("the build beside a Go build")
		j.say(0, "stored", "--workspace", "tool")
		j.say(0, "stored", "--workspace", "slow")
	})

	// CodeRight's iPhone engine, 24 December 2026: a web workspace whose step is `cargo build` compiled beside the app at work.
	j.step("a web part that names Cargo in a step takes its turn in the compile line, and gives it back before its tests", func(t *testing.T) {
		release := holdLane(t, j.envBox)
		defer release()
		hold := j.held(filepath.Join(j.tmp, "hold-phone-tests"))
		lay := func(b *envBox, id, tests string) *run {
			b.clear()
			b.plan(planOf(nil, space(id, map[string]any{"kind": "node", "build": []string{b.note(id+"-compiled") + " && " + stepCmd("pass", "cargo build --release --locked")}, "tests": []string{tests}})))
			return b.start(b.repo, "build", "--workspace", id)
		}
		phone := lay(j.project("phone"), "phone", stepCmd("hold", hold))
		phone.says("waiting for the machine's compile lane")
		if j.noted() != "" {
			t.Errorf("it compiled while another project held the line: %s", j.noted())
		}
		release()
		until(t, "its tests run", func() bool { return readOr(hold+".pid") != "" })
		lay(j.project("beside"), "beside", stepCmd("pass")).passes("a build beside the tests of a web part")
		letGo(t, hold)
		phone.passes("the web part that compiles Rust")
	})

	j.step("a failing Go test is named, for the caller and in the run", func(t *testing.T) {
		j.write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"broken on purpose\") }\n")
		j.plan(planOf(nil, goWorkspace(map[string]any{"tests": []string{"go test ./..."}})))
		contains(t, "the failure", j.say(1, "build", "--workspace", "tool"), "workspace tool: fail", "test:1", "broken on purpose")
		id := detached(t, j.envBox, "build", "--workspace", "tool")
		j.say(1, "wait", id, "--timeout", "2400")
		if doc := runStatusOf(t, j.envBox, id); doc["state"] != "fail" {
			t.Errorf("the run's result: %v", doc)
		}
		_, stored := gateJSON(t, j.envBox, "stored", "--to", "build")
		record := readResult(t, j.resultsOf(stored), "test")
		if stored["tests_status"] != "fail" || record["status"] != "fail" || at(record, "counts", "fail") != float64(1) {
			t.Errorf("files whose tests failed are stored as %v: %v", stored["tests_status"], record)
		}
	})

	j.step("a failed check stops a Go build too", func(t *testing.T) {
		j.plan(planOf([]map[string]any{check("ok", stepCmd("fail"))}, goWorkspace(map[string]any{"build": []string{j.note("built")}})))
		if j.say(1, "build", "--workspace", "tool"); j.noted() != "" {
			t.Errorf("a Go build ran after a failed preflight: %s", j.noted())
		}
	})

	j.step("Rust nested in it is found and held to the Rust rules", func(t *testing.T) {
		j.write("tools/x/Cargo.toml", crate("ssot_nested"))
		j.write("tools/x/Cargo.lock", "version = 4\n\n[[package]]\nname = \"ssot_nested\"\nversion = \"0.1.0\"\n")
		j.write("tools/x/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.git("add", "-A")
		contains(t, "the standard", j.say(1, "standard"), "P1 tools/x/Cargo.toml", "P2 ")
	})

	j.step("a lint is no part of preflight, and stops a build before it compiles, with no line in the step list", func(t *testing.T) {
		j.clear()
		j.write("package.json", `{"name":"toy","private":true,"scripts":{"lint":"node lint.mjs"}}`)
		j.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
		j.write("lint.mjs", "import { readFileSync } from \"node:fs\";\nif (readFileSync(\"page.js\", \"utf8\").includes(\"debugger\")) { console.error(\"page.js: no debugger\"); process.exit(1); }\n")
		j.write("page.js", "debugger;\n")
		j.write(".gitignore", "node_modules/\n")
		j.write("app/notes.txt", "x\n")
		j.plan(planOf(nil, map[string]any{"id": "ws", "dir": "app", "kind": "node", "reads": []string{"app"}, "b": []string{j.note("built")}}))
		lint := func(code int) string {
			t.Helper()
			if row := checkRows(j.ask(0, "preflight", "--workspace", "ws"))["lint-root"]; row != nil {
				t.Errorf("preflight ran a lint: %v", row)
			}
			said := j.say(code, "build", "--workspace", "ws")
			for _, line := range strings.Split(said, "\n") {
				if f := strings.Fields(line); len(f) > 1 && f[1] == "lint-root" {
					return f[0]
				}
			}
			return "none: " + said
		}
		if got := lint(1); got != "fail" {
			t.Errorf("the lint error: %v", got)
		}
		if j.noted() != "" {
			t.Errorf("a build began with a lint error: %s", j.noted())
		}
		j.write("page.js", "// clean\n")
		if got := lint(0) + ", " + lint(0); got != "pass, cached" {
			t.Errorf("the lint of clean files, twice: %v", got)
		}
		// What lints is an input too, and a failure is never kept: it is asked again each time.
		j.write("lint.mjs", "// another release of the tool\n")
		if got := lint(0) + ", " + lint(0); got != "pass, cached" {
			t.Errorf("the lint after its tool changed, twice: %v", got)
		}
		for _, script := range []string{"lint", "typecheck"} {
			id := map[string]string{"lint": "lint-root", "typecheck": "types-root"}[script]
			j.write("package.json", `{"name":"toy","private":true,"scripts":{"`+script+`":"node lint.mjs"}}`)
			j.write("lint.mjs", "console.error(\"a stricter rule\"); process.exit(1);\n")
			for range 2 {
				contains(t, "the same "+script+" error, asked twice", j.say(1, "build", "--workspace", "ws"), "fail     "+id, "a stricter rule")
			}
			if code, doc := gateJSON(t, j.envBox, "stored", "--to", "build"); code == 0 || doc["status"] != "not-stored" {
				t.Errorf("a %s error is stored as a pass: %v", script, doc)
			}
			j.write("lint.mjs", "// the rule is gone, for "+script+"\n")
			contains(t, script+" put right", j.say(0, "build", "--workspace", "ws"), "pass     "+id)
			contains(t, script+" unchanged", j.say(0, "build", "--workspace", "ws"), "cached   "+id)
			j.say(0, "stored", "--to", "build")
		}
	})

	// RightKit, 23 December 2026: a build of its Go workspace ran the lint and type checks of every web package (OD-31).
	j.step("a package's lint is asked only of a workspace that reads that package", func(t *testing.T) {
		j.clear()
		j.write("web/package.json", `{"name":"web","private":true,"scripts":{"lint":"node lint.mjs"}}`)
		j.write("web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
		j.write("web/lint.mjs", "console.error(\"web: a lint error\"); process.exit(1);\n")
		j.write(".gitignore", "node_modules/\n")
		j.write("app/notes.txt", "beside a web package\n")
		j.write("pages/notes.txt", "x\n")
		j.plan(planOf(nil, map[string]any{"id": "ws", "dir": "app", "kind": "node", "reads": []string{"app"}, "b": []string{j.note("app-built")}},
			map[string]any{"id": "site", "dir": "pages", "kind": "node", "reads": []string{"pages", "web"}, "b": []string{j.note("site-built")}}))
		if said := j.say(0, "build", "--workspace", "ws"); strings.Contains(said, "lint-web") || j.noted() != "app-built" {
			t.Errorf("a workspace that reads nothing of web was asked its lint, or was not built (%s):\n%s", j.noted(), said)
		}
		if said := j.say(1, "build", "--workspace", "site"); !strings.Contains(said, "lint-web") || j.noted() != "app-built" {
			t.Errorf("the workspace of web was not asked its lint, or was built with the error (%s):\n%s", j.noted(), said)
		}
		if said := j.say(1, "build", "--workspace", "ws", "--workspace", "site"); !strings.Contains(said, "lint-web") { // a build names its workspaces: all of them
			t.Errorf("a build of every workspace was not asked every package's lint:\n%s", said)
		}
	})

	j.step("an error in one package, or its lock out of date, stops only the workspaces that read it", func(t *testing.T) {
		j.clear()
		for dir, text := range map[string][2]string{"web": {"", "console.error(\"web: a lint error\"); process.exit(1);\n"}, "stale": {`,"dependencies":{"not-in-the-lock":"1.0.0"}`, "process.exit(0);\n"}} {
			j.write(dir+"/package.json", `{"name":"`+dir+`","private":true,"scripts":{"lint":"node lint.mjs"}`+text[0]+`}`)
			j.write(dir+"/pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
			j.write(dir+"/lint.mjs", text[1])
		}
		j.write(".gitignore", "node_modules/\n")
		var spaces []map[string]any
		for id, reads := range map[string][]string{"ws": {"app"}, "site": {"pages", "web"}, "old": {"past", "stale"}} {
			j.write(reads[0]+"/notes.txt", "x\n")
			spaces = append(spaces, map[string]any{"id": id, "dir": reads[0], "kind": "node", "reads": reads, "b": []string{j.note(id + "-built")}})
		}
		j.plan(planOf(nil, spaces...))
		if said := j.say(1, "build", "--workspace", "site"); !strings.Contains(said, "web: a lint error") || strings.Contains(said, "OUTDATED_LOCKFILE") {
			t.Errorf("the lint error of web is not what stopped the workspace that reads it:\n%s", said)
		}
		if j.say(0, "build", "--workspace", "ws"); j.noted() != "ws-built" { // on the same files, whose lint of web just failed
			t.Errorf("a workspace that reads neither was not built: %s", j.noted())
		}
		if code, out, errOut := j.gate("build", "--workspace", "old"); code == 0 || !strings.Contains(out+errOut, "OUTDATED_LOCKFILE") {
			t.Errorf("the workspace that reads the package with the stale lock was built (exit %d):\n%s%s", code, out, errOut)
		}
	})

	// Rightsites, 24 December 2026: ten packages with type checks and no workspace, so nothing ever ran them.
	j.step("a repository with lints and no workspace is linted by a build", func(t *testing.T) {
		j.clear()
		j.write("package.json", `{"name":"sites","private":true,"scripts":{"lint":"node lint.mjs"}}`)
		j.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
		j.write("lint.mjs", "console.error(\"sites: a lint error\"); process.exit(1);\n")
		j.write(".gitignore", "node_modules/\n")
		j.write(".gate.toml", "# only lints\n")
		contains(t, "a preflight that leaves lints out", j.say(0, "preflight"), "gate build")
		stored := func(want string) {
			t.Helper()
			if code, doc := gateJSON(t, j.envBox, "stored", "--to", "build"); doc["status"] != want || (code == 0) != (want == "pass") {
				t.Errorf("gate stored: exit %d, %v, want %s", code, doc, want)
			}
		}
		stored("not-stored") // preflight passed, and nobody has asked the lint
		for range 2 {
			contains(t, "a build of lints alone", j.say(1, "build"), "fail     lint-root", "sites: a lint error")
			stored("not-stored")
		}
		j.write("lint.mjs", "process.exit(0);\n")
		contains(t, "lints put right", j.say(0, "build"), "pass     lint-root")
		contains(t, "lints unchanged", j.say(0, "build"), "cached   lint-root")
		stored("pass")
		j.write("lint.mjs", "// another release of the tool\n")
		stored("not-stored")
		contains(t, "lints whose tool changed", j.say(0, "build"), "pass     lint-root")
		stored("pass")
		j.write(".gate.toml", "[workspace.other]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"lint.mjs\"]\nsystems = [\""+either(runtime.GOOS == "windows", "macos", "windows")+"\"]\nbuild = [\"node lint.mjs\"]\n")
		contains(t, "a build where only another system builds", j.say(2, "build"), "no workspace of this commit builds on this system")
	})

	// MailRight, 23 December 2026: its Go journeys could not be built, because the app's web lint was asked of them and its install
	// failed on a pnpm lock that waited for RightKit's publish.
	j.step("a pnpm lock that is out of date stops the web part, and no Go workspace in its own folder", func(t *testing.T) {
		j.clear()
		j.write("package.json", `{"name":"app","private":true,"scripts":{"lint":"node lint.mjs"},"dependencies":{"not-in-the-lock":"1.0.0"}}`)
		j.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
		j.write("lint.mjs", "process.exit(0);\n")
		j.write(".gitignore", "node_modules/\n")
		j.write("qa/go/go.mod", "module "+name+"/qa\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
		j.write("qa/go/main.go", "package main\n\nfunc main() {}\n")
		j.write("ui/page.js", "// a page\n")
		j.plan(planOf(nil, map[string]any{"id": "journeys", "dir": "qa/go", "kind": "go", "toolchain": version, "reads": []string{"qa/go"}, "build": []string{j.note("go-built")}, "tests": []string{stepCmd("pass")}},
			map[string]any{"id": "ui", "dir": "ui", "kind": "node", "reads": []string{"ui", "package.json"}, "b": []string{j.note("ui-built")}}))
		if said := j.say(0, "build", "--workspace", "journeys"); strings.Contains(said, "lint-root") || strings.Contains(said, "pnpm") || j.noted() != "go-built" {
			t.Errorf("a Go workspace in its own folder was asked the web part's lint, pnpm ran, or it was not built (%s):\n%s", j.noted(), said)
		}
		if code, out, errOut := j.gate("build", "--workspace", "ui"); code == 0 || !strings.Contains(out+errOut, "pnpm") || j.noted() != "go-built" {
			t.Errorf("the web part was built on a pnpm lock that is out of date (exit %d, %s):\n%s%s", code, j.noted(), out, errOut)
		}
	})

	j.step("the release check is asked of the part that builds the app, and of no other", func(t *testing.T) {
		j.clear()
		j.write("app/package.json", `{"devDependencies":{"@rightkit/release":"0.6.121"}}`)
		j.write("app/right-release.config.mjs", "export default {};\n")
		j.write("app/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
		j.write("app/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`)
		j.write("app/src-tauri/src/main.rs", "fn main() {}\n")
		j.write("tool/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		for dir, name := range map[string]string{"app/src-tauri": "shell", "tool": "tool"} {
			j.write(dir+"/Cargo.toml", crate(name))
			j.write(dir+"/Cargo.lock", "version = 4\n")
		}
		asked := 0
		for id, row := range checkRows(j.ask(0, "preflight", "--dry-run")) {
			if strings.HasPrefix(id, "release-") {
				asked++
				if row["workspace"] != "app" {
					t.Errorf("%s is asked of %q, not of the app alone", id, row["workspace"])
				}
			}
		}
		if asked == 0 && runtime.GOOS != "linux" { // RightKit releases for macOS and Windows
			t.Error("no release check is planned for the app")
		}
	})

	j.step("a web project installs offline from what fetch brought", func(t *testing.T) {
		j.clear()
		var tgz bytes.Buffer
		zipped := gzip.NewWriter(&tgz)
		files := tar.NewWriter(zipped)
		manifest := `{"name":"gate-toy-dep","version":"1.0.0"}`
		_ = files.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(manifest))})
		_, _ = files.Write([]byte(manifest))
		_, _ = files.Close(), zipped.Close()
		sum := sha512.Sum512(tgz.Bytes())
		integrity, brought := "sha512-"+base64.StdEncoding.EncodeToString(sum[:]), atomic.Int32{}
		var registry *httptest.Server
		registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".tgz") {
				brought.Add(1)
				_, _ = w.Write(tgz.Bytes())
				return
			}
			fmt.Fprintf(w, `{"name":"gate-toy-dep","dist-tags":{"latest":"1.0.0"},"time":{"1.0.0":"2020-01-01T00:00:00.000Z"},"versions":{"1.0.0":{"name":"gate-toy-dep","version":"1.0.0","dist":{"integrity":%q,"tarball":"%s/gate-toy-dep/-/gate-toy-dep-1.0.0.tgz"}}}}`, integrity, registry.URL)
		}))
		defer registry.Close()
		j.write("package.json", `{"name":"toy","private":true,"dependencies":{"gate-toy-dep":"1.0.0"}}`)
		j.write(".npmrc", "registry="+registry.URL+"/\n")
		j.write("pnpm-workspace.yaml", "packages:\n  - web\nstoreDir: "+filepath.ToSlash(filepath.Join(j.tmp, "pnpm-store"))+"\n")
		j.write("web/package.json", `{"name":"web","private":true}`)
		j.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .:\n    dependencies:\n      gate-toy-dep:\n        specifier: 1.0.0\n        version: 1.0.0\n\n  web: {}\n\npackages:\n\n  gate-toy-dep@1.0.0:\n    resolution: {integrity: "+integrity+"}\n\nsnapshots:\n\n  gate-toy-dep@1.0.0: {}\n")
		j.write(".gitignore", "node_modules/\n")
		j.plan(planOf(nil, map[string]any{"id": "web", "dir": "web", "kind": "node", "reads": []string{"web", "pnpm-lock.yaml"}, "b": []string{"pnpm --dir .. install --offline --frozen-lockfile"}}))
		if j.ask(0, "fetch"); brought.Load() == 0 || exists(filepath.Join(j.repo, "node_modules")) {
			t.Errorf("gate fetch brought %d packages, or wrote to the checkout's node_modules", brought.Load())
		}
		registry.Close() // from here on nothing can be downloaded
		if j.ask(0, "build", "--workspace", "web"); !exists(filepath.Join(j.repo, "node_modules", "gate-toy-dep")) {
			t.Error("the offline install after gate fetch installed nothing")
		}
	})
}
