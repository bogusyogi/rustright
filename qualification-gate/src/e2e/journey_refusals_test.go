package e2e_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// anotherSystem is one this machine is not.
var anotherSystem = map[string]string{"linux": "windows", "darwin": "windows", "windows": "linux"}[runtime.GOOS]

// Everything Gate refuses, asked in one project: each refusal says why, and nothing has run before it.
func TestJourneyRefusals(t *testing.T) {
	j := newJourney(t)
	nothingRan := func(t *testing.T) {
		t.Helper()
		if ran := j.noted(); ran != "" {
			t.Errorf("work ran before the refusal: %s", ran)
		}
	}

	j.step("a step list Gate cannot use", func(t *testing.T) {
		j.write("src.txt", "x\n")
		contains(t, "no step list", j.say(2, "preflight", "--json"), "refused")
		for name, text := range map[string]string{
			"an unknown top-level key":          "bogus = 1\n[[check]]\nid = \"one\"\ncmd = \"x\"\n",
			"not TOML":                          "[[check]\n",
			"a check with no command":           "[[check]]\nid = \"one\"\n",
			"a misspelt key in a check":         "[[check]]\nid = \"one\"\ncmd = \"x\"\nbogus = 1\n",
			"a duplicate check id":              "[[check]]\nid = \"a\"\ncmd = \"x\"\n[[check]]\nid = \"a\"\ncmd = \"x\"\n",
			"a read that leaves the repository": "[[check]]\nid = \"a\"\ncmd = \"x\"\nreads = [\"../outside\"]\n",
			"a step longer than an hour":        "[[check]]\nid = \"a\"\ncmd = \"x\"\ntimeout_s = 99999\n",
			"a check of a workspace not there":  "[[check]]\nid = \"a\"\ncmd = \"x\"\nworkspace = \"alhpa\"\n",
			"a system that does not exist":      "[[check]]\nid = \"a\"\ncmd = \"x\"\nsystems = [\"win\"]\n",
		} {
			j.write(".gate.toml", text)
			if code, out, errOut := j.gate("preflight", "--json"); code != 2 || strings.Contains(out, `"status": "pass"`) || strings.TrimSpace(out+errOut) == "" {
				t.Errorf("%s: exit %d, not 2: %s %s", name, code, out, errOut)
			}
			if plan := j.ask(2, "preflight", "--dry-run"); plan["error"] == nil { // it said the error and ended as a success
				t.Errorf("%s: the dry run: %v", name, plan)
			}
		}
		j.write(".gate.toml", "[[check]]\nid = \"from-toml\"\ncmd = '"+stepCmd("pass")+"'\n")
		j.write("gate.json", `{"checks":[{"id":"from-json","cmd":"x"}]}`)
		contains(t, "a gate.json", j.say(2, "preflight", "--json"), "gate.json is retired; move overrides to .gate.toml")
		_ = os.Remove(filepath.Join(j.repo, "gate.json"))
		if exists(filepath.Join(j.home, "results")) {
			t.Error("a result was written for a step list that was refused")
		}
		if rows := checkRows(j.ask(0, "preflight")); rows["from-toml"] == nil {
			t.Errorf("a good step list: %v", rows)
		}
	})

	// Adrian, 23 December 2026: "who would ... block when cache is warm locally and we can build anytime when machines aren't busy?" The 0.6.18
	// refusal (ci-only) read his words about waiting behind app builds as a ban. A repository builds here whatever that file says.
	j.step("a repository that also has CI is built here like any other", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, map[string]any{"id": "ws", "dir": ".", "kind": "node", "reads": []string{"src.txt"}, "b": []string{j.note("built")}}))
		j.write("src.txt", "x\n")
		j.write(".rightkit-local-build.json", `{"allow":"build-test-publish","queue":"never","reason":"OD-35"}`)
		if j.say(0, "build", "--workspace", "ws"); j.noted() != "built" {
			t.Errorf("it was not built here: %q", j.noted())
		}
		j.clear()
	})
	// Adrian, 22 December 2026 (OD-31): "on the pre-flight also has to be named". A check of the whole repository had no way to know which
	// workspaces were asked for, so RightKit's ran every rule for a build of one Go workspace (23 December 2026).
	j.step("a named check of the whole repository is told which workspaces were asked for", func(t *testing.T) {
		j.clear()
		planned := func(beta string) {
			j.plan(planOf(nil, space("alpha", map[string]any{"build": []string{j.note("alpha-built")}}), space("beta", map[string]any{"build": []string{beta}}),
				space("gamma", map[string]any{"build": []string{j.note("gamma-built")}})))
			j.write(".gate.toml", readText(t, filepath.Join(j.repo, ".gate.toml"))+"\n[[check]]\nid = \"whole\"\ncmd = '"+stepCmd("envdump", j.ledger, "check", "GATE_WORKSPACES")+"'\nreads = [\"src.txt\"]\nnamed = true\n")
		}
		planned(j.note("beta-built"))
		j.write("src.txt", "x\n")
		told := func(args ...string) (int, any) {
			j.ask(0, append([]string{"preflight"}, args...)...)
			seen := j.ledgerEvents("env")
			if len(seen) == 0 {
				return 0, nil
			}
			return len(seen), at(seen[len(seen)-1], "env", "GATE_WORKSPACES")
		}
		if n, got := told("--workspace", "alpha"); n != 1 || got != "alpha" {
			t.Errorf("one named: it ran %d times and was told %q", n, got)
		}
		if n, got := told("--workspace", "beta", "--workspace", "alpha"); n != 2 || got != "alpha beta" {
			t.Errorf("two named: the pass for one was used, or it was told %q (ran %d)", got, n)
		}
		if n, got := told("--workspace", "alpha", "--workspace", "beta"); n != 2 || got != "alpha beta" {
			t.Errorf("the same two again: its pass was not kept, or it was told %q (ran %d)", got, n)
		}
		if n, got := told(); n != 3 || got != "" && got != nil {
			t.Errorf("none named: it was told %q (ran %d)", got, n)
		}
		// 0.6.22 to 0.6.24 refused every build of two workspaces here: the broker asked for the check's pass under one name.
		j.say(0, "build", "--workspace", "alpha", "--workspace", "beta")
		// The same checks refused B built alone after A at the same files: the preflight adds the names it already passed to the names asked for.
		j.write("src.txt", "again\n")
		j.say(0, "build", "--workspace", "alpha")
		if j.say(0, "build", "--workspace", "beta"); !strings.HasSuffix(j.noted(), "alpha-built,beta-built") {
			t.Errorf("one built after the other: %q", j.noted())
		}
		// RightKit, 23 December 2026: rightkit-logs was built in a group of 7, and "gate stored --workspace rightkit-logs" knew no preflight of it: no crate could be published.
		j.write("src.txt", "a group\n")
		j.say(0, "build", "--workspace", "alpha", "--workspace", "beta")
		for id, want := range map[string]string{"alpha": "pass", "beta": "pass", "gamma": "none"} {
			if _, doc := gateJSON(t, j.envBox, "stored", "--to", "build", "--workspace", id); doc["class_a"] != want {
				t.Errorf("stored --workspace %s after a build of alpha and beta: class_a %v, want %s", id, doc["class_a"], want)
			}
			if code, doc := gateJSON(t, j.envBox, "stored", "--to", "build", "--workspace", id); (code == 0) != (doc["status"] == "pass") || (code == 0) != (want == "pass") {
				t.Errorf("stored --workspace %s: exit %d and status %v, want %s", id, code, doc["status"], want)
			}
		}
		// What failed in the group, and what was never in it, is still no pass.
		planned(stepCmd("fail"))
		j.write("src.txt", "a group with a fault\n")
		j.say(1, "build", "--workspace", "alpha", "--workspace", "beta")
		for _, id := range []string{"beta", "gamma"} {
			if code, doc := gateJSON(t, j.envBox, "stored", "--to", "build", "--workspace", id); code == 0 || doc["status"] != "not-stored" {
				t.Errorf("stored --workspace %s is a pass, and it failed or was not in the group: %v", id, doc)
			}
		}
		planned(j.note("beta-built"))
		j.write(".gate.toml", strings.Replace(readText(t, filepath.Join(j.repo, ".gate.toml")), "id = \"whole\"\ncmd = '", "id = \"whole\"\ncmd = '"+stepCmd("fail")+" && ", 1))
		contains(t, "a build whose named check fails", j.say(1, "build", "--workspace", "alpha", "--workspace", "beta"), "whole")
		j.clear()
	})
	verbs := []string{"preflight", "check", "build", "ci", "remote", "wait", "status", "cancel", "stored", "standard", "fetch", "lock", "doctor", "standin", "version"}
	two := func() {
		j.clear()
		j.plan(planOf([]map[string]any{check("one", j.note("checked"))},
			space("alpha", map[string]any{"build": []string{j.note("alpha-built")}, "package": []string{j.note("alpha-packed")}}),
			space("beta", map[string]any{"build": []string{j.note("beta-built")}})))
	}

	j.step("help, and a verb or flag Gate does not know", func(t *testing.T) {
		two()
		help := j.say(0, "help")
		var asked [][]string
		for _, verb := range verbs {
			contains(t, "gate help", help, "gate "+verb)
			asked = append(asked, []string{verb, "--help"})
		}
		j.each(asked, func(args []string, code int, said string) {
			if code != 0 || !strings.Contains(said, "Exit codes:") {
				t.Errorf("gate %v is not the usage: %d %s", args, code, said)
			}
		})
		j.each([][]string{{"bogus"}, {"serve"}, {"run"}, {"package", "--workspace", "alpha"}, {"preflight", "--mistyped"}, {"build", "--mistyped"}, {"build", "--workspace", "alpha", "--mistyped"},
			{"stored", "--mistyped"}, {"lock", "--mistyped"}, {"build", "--to", "nowhere"}, {"build", "--workspace", "alpha", "--to", "publish"}, {"build", "--workspace", "alpha", "--to", "test"},
			{"ci", "--to", "build"}, {"ci", "--workspace", "alpha", "--to", "package"}, {"stored", "--to", "ci"}, {"status"}, {"wait"}, {"cancel"},
			{"preflight", "--commit", strings.Repeat("0", 40)}, {"build", "--workspace", "alpha", "--commit"}, {"build", "--workspace", "alpha", "--commit", "HEAD", "--commit", "HEAD"},
			{"build", "--workspace", "alpha", "--to", "build", "--to=package"},
			{"preflight", ".", "more"}, {"build", ".", "more", "--workspace", "alpha"}, {"stored", ".", "more"}},
			func(args []string, code int, said string) {
				if code != 2 || strings.Contains(said, `"status": "pass"`) {
					t.Errorf("gate %v: exit %d, not 2 (%s)", args, code, said)
				}
				if args[len(args)-1] == "--mistyped" && !strings.Contains(said, "gate "+args[0]) {
					t.Errorf("gate %v does not say how it is called: %s", args, said)
				}
			})
		j.each([][]string{{"status", "no-such-run"}, {"wait", "no-such-run"}, {"cancel", "no-such-run"}}, func(args []string, code int, said string) {
			if code != 2 || !strings.Contains(said, "no such run") {
				t.Errorf("gate %v: exit %d %s", args, code, said)
			}
		})
		nothingRan(t)
	})

	j.step("a workspace nobody named, or named wrongly", func(t *testing.T) {
		two()
		var asked [][]string
		for _, verb := range []string{"preflight", "build", "ci", "stored"} {
			for _, wrong := range [][]string{{"--workspace", ""}, {"--workspace", " "}, {"--workspace", "alpha", "--workspace", "alpha"}, {"--workspace", "nope"}} {
				asked = append(asked, append([]string{verb}, wrong...))
			}
		}
		j.each(append(asked, []string{"remote", "--workspace", "alpha"}), func(args []string, code int, said string) {
			if code != 2 {
				t.Errorf("gate %v: exit %d %s", args, code, said)
			}
		})
		j.each([][]string{{"build", "--json"}, {"ci", "--json"}}, func(args []string, code int, said string) {
			if code != 2 || !strings.Contains(said, `"refused"`) || !strings.Contains(said, "--workspace ID") || !strings.Contains(said, "alpha, beta") {
				t.Errorf("gate %v with no --workspace: %d %s", args, code, said)
			}
		})
		nothingRan(t)
	})

	j.step("only the workspaces named are built", func(t *testing.T) {
		two()
		if doc := j.ask(0, "build", "--workspace", "beta"); doc["status"] != "pass" || j.noted() != "checked,beta-built" {
			t.Errorf("naming beta ran %q", j.noted())
		}
		if j.ask(0, "build", "--workspace", "alpha", "--workspace", "beta"); j.noted() != "checked,beta-built,alpha-built" {
			t.Errorf("naming both ran %q", j.noted())
		}
	})

	j.step("a missing program is named before any work", func(t *testing.T) {
		for _, class := range []string{"build", "package"} {
			j.clear()
			j.plan(planOf(nil, space("ws", map[string]any{"b": []string{j.note("worked")}, class: []string{"ssot-no-such-extractor -x src.txt"}})))
			j.commit(class)
			contains(t, "a "+class+" step whose program is missing", j.say(2, "build", "--workspace", "ws", "--to", "package"), "ssot-no-such-extractor")
		}
		nothingRan(t)
	})

	j.step("work of another system is left out", func(t *testing.T) {
		j.clear()
		here := strings.Replace(runtime.GOOS, "darwin", "macos", 1)
		var each []any
		for _, system := range []string{"macos", "windows", "linux"} {
			each = append(each, map[string]any{"cmd": j.note("built-" + system), "systems": []string{system}})
		}
		foreign := map[string]any{"cmd": stepCmd("fail", "1"), "systems": []string{anotherSystem}}
		j.plan(planOf([]map[string]any{check("here", stepCmd("pass")), check("elsewhere", stepCmd("fail", "1"), "systems", []string{anotherSystem})},
			space("here", map[string]any{"b": []any{stepCmd("pass"), foreign}, "build": each, "tests": []any{stepCmd("pass"), foreign}}),
			space("there", map[string]any{"systems": []string{anotherSystem}, "b": []string{j.note("foreign-workspace")}}),
			space("untested", map[string]any{"build": []string{j.note("untested")}, "tests": []any{foreign}})))
		plan := j.ask(0, "preflight", "--dry-run")
		if row := checkRows(plan)["here"]; row["workspace"] != "" || row["reads_commit"] != false || row["timeout_s"].(float64) <= 0 {
			t.Errorf("a check in the plan: %v", row)
		}
		if shown, _ := at(plan, "workspaces", 0, "build").([]any); len(shown) != 1 || at(shown, 0, "cmd") != j.note("built-"+here) {
			t.Errorf("the plan for %s: %v", here, shown)
		}
		contains(t, "a workspace with no tests for this system", j.say(2, "build", "--workspace", "untested"), "has no tests for")
		j.say(2, "build", "--workspace", "there")
		nothingRan(t)
		j.ask(0, "build", "--workspace", "here")
		if j.noted() != "built-"+here {
			t.Errorf("what ran is not what the plan showed: %s", j.noted())
		}
		if rows := checkRows(j.ask(0, "preflight", "--workspace", "here")); rows["elsewhere"] != nil || rows["here"] == nil {
			t.Errorf("the checks: %v", rows)
		}
		if doc := j.ask(0, "stored", "--workspace", "here", "--to", "build"); doc["tests_status"] != "pass" {
			t.Errorf("a pass asks for a test that cannot run here: %v", doc)
		}
		j.plan(planOf(nil, space("there", map[string]any{"systems": []string{anotherSystem}, "b": []string{stepCmd("pass")}})))
		if code, out, errOut := j.gate("build"); code == 0 {
			t.Errorf("a build of nothing is reported as success: %s %s", out, errOut)
		}
	})

	j.step("a compile outside the release profile or the one build folder", func(t *testing.T) {
		j.clear()
		standardStub(j.write)
		for name, cmd := range map[string]string{
			"a debug build":              "cargo build --locked --offline",
			"a debug build by its alias": "cargo b --locked --offline",
			"a chained clean":            "cargo --version && cargo clean",
			"a wrapped clean":            stepCmd("run", "cargo", "clean"),
			"a chained own build folder": "cargo --version && cargo build --release --target-dir elsewhere",
			"a chained folder change":    "cargo --version && cd .. && cargo build --release",
		} { // preflight only: a build of these would touch the machine's shared build folder
			j.plan(planOf(nil, map[string]any{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml"}, "b": []string{cmd}}))
			if code, out, errOut := j.gate("preflight", "--workspace", "app"); code == 0 {
				t.Errorf("%s: %q was admitted: %s %s", name, cmd, out, errOut)
			}
		}
	})

	j.step("every cheap failure is named at once and nothing compiles", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("ssot_seeded")+"\n[profile.dev]\nopt-level = 1\n")
		j.write("Cargo.lock", "version = 4\n")
		j.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.write(".cargo/config.toml", "[build]\nrustc-wrapper = \"sccache\"\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
		j.write("scripts/dist.sh", "cp target/release/app dist/\n")
		j.write("scripts/sign.sh", "signtool sign /a app.exe\n")
		j.write("src-tauri/tauri.conf.json", `{"bundle":{"windows":{"signCommand":"signtool sign /a %1"}}}`)
		j.plan(planOf([]map[string]any{check("first", stepCmd("fail", "1")), check("second", stepCmd("fail", "3")), check("third", j.note("third"))},
			map[string]any{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src"}, "b": []string{j.note("compiled")}, "build": []string{j.note("compiled")}}))
		contains(t, "a build over all of these faults", j.say(1, "build", "--workspace", "app", "--json"), `"fail"`)
		if j.noted() != "third" {
			t.Errorf("a step started before the cheap failures were reported, or a check was left out: %q", j.noted())
		}
		doc := j.ask(1, "preflight", "--workspace", "app")
		rows := checkRows(doc)
		for id, want := range map[string]string{"first": "fail", "second": "fail", "third": "pass", "standard": "fail"} {
			if rows[id]["status"] != want {
				t.Errorf("%s was not answered with the others: %v", id, rows[id])
			}
		}
		contains(t, "the standard", readText(t, rows["standard"]["log"].(string)), "W1 ", "P5 ", "P6 ", "R3 ", "R4 scripts/sign.sh", "R4 src-tauri/tauri.conf.json")
		dir := j.resultsOf(doc)
		if disk := readResult(t, dir, "preflight"); disk["status"] != "fail" || exists(filepath.Join(dir, "build.json")) || exists(filepath.Join(dir, "test.json")) {
			t.Errorf("what is on record after a failed preflight: %v", disk)
		}
	})

	j.step("a disk under its floor", func(t *testing.T) {
		two()
		j.env["GATE_DISK_FLOOR_MB"] = "999999999999"
		if code, out, errOut := j.gate("build", "--workspace", "alpha"); code == 0 || !strings.Contains(out+errOut, "floor") {
			t.Errorf("a build under the floor: %d %s %s", code, out, errOut)
		}
		if strings.Contains(j.noted(), "built") {
			t.Errorf("the build ran under the floor: %s", j.noted())
		}
	})
}

// The standard every app is held to, in one app that keeps it and then breaks it.
func TestJourneyTheStandard(t *testing.T) {
	j := newJourney(t)
	broken := func(t *testing.T, what string, rules ...string) {
		t.Helper()
		contains(t, "the standard for "+what, j.say(1, "standard"), rules...)
		if row := checkRows(j.ask(1, "preflight", "--workspace", "app"))["standard"]; row["status"] != "fail" {
			t.Errorf("preflight admitted %s: %v", what, row)
		}
	}
	app := func() {
		j.clear()
		standardApp(j.envBox)
	}

	j.step("an app that keeps every rule, in any spelling Cargo reads", func(t *testing.T) {
		app()
		contains(t, "the standard", j.say(0, "standard"), "met")
		j.write("Cargo.toml", crate("std_app")+"\n[profile.release]\nstrip='symbols' # small\n")
		j.write("rust-toolchain.toml", "[toolchain]\nchannel = '1.100.1'\ncomponents = ['rustfmt', 'clippy']\n")
		j.say(0, "standard")
	})

	j.step("each broken rule is named", func(t *testing.T) {
		app()
		j.write("Cargo.toml", crate("std_app")+release+"\n[profile.dev]\nopt-level = 1\n")
		j.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.50.0\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
		j.write(".cargo/config.toml", "[build]\nrustc-wrapper = \"sccache\"\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
		broken(t, "another profile, toolchain, wrapper and flags", "P5 ", "P2 ", "W1 ", "P6 ")
		j.clear()
		standardApp(j.envBox, "Cargo.toml", "src")
		j.write("Cargo.toml", crate("std_app"))
		for _, gone := range []string{"rust-toolchain.toml", "Cargo.lock"} {
			if err := os.Remove(filepath.Join(j.repo, gone)); err != nil {
				t.Fatal(err)
			}
		}
		broken(t, "no profile, no pin and no lock", "P1 ", "P2 ", "R1 ")
	})

	j.step("a pass of an older Gate's rules is asked again", func(t *testing.T) {
		app()
		j.ask(0, "preflight", "--workspace", "app")
		j.bin = gateAltBin
		if row := checkRows(j.ask(0, "preflight", "--workspace", "app"))["standard"]; row["cached"] != false {
			t.Errorf("a changed checker reused the old checker's pass: %v", row)
		}
	})

	j.step("a message is not a lookup, and a lookup beside it is", func(t *testing.T) {
		app()
		said := `echo "hardcodes target/release instead of reading CARGO_TARGET_DIR"`
		j.write("scripts/pack.sh", said+"\n")
		j.git("add", "-A")
		j.say(0, "standard")
		j.write("scripts/pack.sh", said+"; cp target/release/app dist/\n")
		contains(t, "a real lookup on a mixed line", j.say(1, "standard"), "R3 scripts/pack.sh")
	})

	j.step("the build script exception is for the reviewed bytes only", func(t *testing.T) {
		app()
		j.write("packages/release/release.mjs", "export {};\n")
		j.write("crates/rightkit-context-runtime/build.rs", "fn main() {\n    let _ = std::process::Command::new(\"git\").arg(\"rev-parse\").status(); // not the reviewed bytes\n}\n")
		j.git("add", "-A")
		contains(t, "another script at the excepted path", j.say(1, "standard"), "B1 crates/rightkit-context-runtime/build.rs")
	})

	j.step("a nested manifest with another profile", func(t *testing.T) {
		j.clear()
		var spaces []map[string]any
		for _, dir := range []string{"a", "b"} {
			j.write(dir+"/Cargo.toml", crate("ssot_"+dir)+release)
			j.write(dir+"/Cargo.lock", "version = 4\n")
			j.write(dir+"/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
			spaces = append(spaces, map[string]any{"id": dir, "dir": dir, "kind": "cargo", "reads": []string{dir}, "b": []string{stepCmd("pass")}})
		}
		j.write("rust-toolchain.toml", pin)
		j.plan(planOf(nil, spaces...))
		j.git("add", "-A")
		j.say(0, "standard")
		j.write("b/Cargo.toml", crate("ssot_b")+release+"lto = true\n")
		contains(t, "the diverged manifest", j.say(1, "standard"), "P1 b/Cargo.toml")
		if row := checkRows(j.ask(1, "preflight", "--workspace", "a", "--workspace", "b"))["standard"]; row["status"] != "fail" {
			t.Errorf("preflight admitted a diverged profile: %v", row)
		}
	})

	j.step("a setup output nobody declared", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("ssot_setup"))
		j.write("Cargo.lock", "version = 4\n")
		j.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		j.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=dist/index.html\");\n}\n")
		j.write(".gitignore", "dist/\ntarget/\n")
		plan := func(setup map[string]any) {
			setup["cmd"], setup["reads"] = stepCmd("edit", "dist/index.html", "page"), []string{"src"}
			j.plan(planOf(nil, map[string]any{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src"}, "setup": []any{setup}, "b": []string{j.note("compiled")}}))
			j.git("add", "-A")
		}
		plan(map[string]any{"outputs": []string{"dist"}})
		j.say(0, "standard")
		plan(map[string]any{})
		contains(t, "the missing declaration", j.say(1, "standard"), "dist/index.html")
		if j.say(1, "build", "--workspace", "app"); j.noted() != "" {
			t.Errorf("work started over a missing declaration: %s", j.noted())
		}
	})
}

func standardApp(b *envBox, reads ...string) {
	b.t.Helper()
	if reads == nil {
		reads = []string{"Cargo.toml", "Cargo.lock", "src"}
	}
	flags := "--workspace --locked --offline --release"
	b.writeConfig(planOf(nil, map[string]any{"id": "app", "dir": ".", "reads": reads,
		"b":     []string{"cargo clippy " + flags + " --all-targets -- -D warnings", "cargo test " + flags + " --no-run --bins --tests"},
		"build": []string{"cargo build " + flags},
		"tests": []string{"cargo test " + flags + " --no-fail-fast --bins --tests"}}))
	b.write("Cargo.toml", crate("std_app")+release)
	b.write("Cargo.lock", "version = 4\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("rust-toolchain.toml", pin)
	b.git("add", "-A") // the command reads the files git knows
}
