package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Round 2 of the preflight-b rows: what the first round left "still not observed".

// ssot2PreflightBLockApp is a Cargo workspace app that meets the standard, with one lock check written as the test
// wants it. The real standard is pinned as the box's floor.
func ssot2PreflightBLockApp(b *envBox, id, cmd string) {
	b.t.Helper()
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	if _, err := os.Stat(filepath.Join(b.repo, "Cargo.lock")); err != nil {
		cargoIn(b, b.repo, "generate-lockfile", "--offline")
	}
	reads := []string{"Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "core"}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": id, "cmd": cmd, "reads": reads}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": reads,
			"b": []string{"cargo clippy --workspace --release --locked", "cargo test --workspace --no-run --release --locked"}, "tests": []string{}}},
	})
}

// L200 (breadth): 31 checks in 12 repositories used cargo metadata with no resolution (--no-deps, or without
// --locked --offline) or a second command that cannot validate the first. Twelve apps, each with its lock check
// written one way, through the real gate with the real standard pinned: every shape that skips resolution is refused
// by name before any check runs, and the shapes that resolve are admitted and run.
func TestL200TwelveLockChecksThatSkipResolutionAreRefusedAndTheResolvingOnesRun(t *testing.T) {
	program := ""
	for n, shape := range []struct {
		id, cmd string
		refused bool
	}{
		{"lock-app", "cargo metadata --locked --offline --no-deps", true},
		{"app-lock", "cargo metadata --no-deps --format-version 1 --locked", true},
		{"app-lock", "cargo metadata --offline --format-version 1", true},
		{"lock-app", "cargo metadata --locked --format-version 1", true},
		{"lock", "cargo metadata --format-version 1", true},
		{"lock-app", `cargo metadata --locked --offline "--no-deps"`, true},
		{"lock-app", "cargo metadata --locked --offline --format-version 1 && cargo tree --locked", true},
		{"lock-app", "cargo metadata --offline; cargo tree --locked --offline", true},
		{"lock-app", "cargo metadata --locked --offline --format-version 1", false},
		{"app-lock", "cargo metadata --locked --offline --format-version 1", false},
		{"lock", "cargo metadata --frozen --format-version 1", false},
		{"lock-core", "cargo metadata --offline --locked --format-version 1", false},
	} {
		b := newBox(t)
		program = ssotPreflightBPinRealStandard(b)
		ssot2PreflightBLockApp(b, shape.id, shape.cmd)
		b.commit(fmt.Sprintf("repository %d: %s", n, shape.cmd))
		code, said := ssotPreflightBStandardCheck(b, program)
		code2, reply := b.ciJSON("check")
		if shape.refused {
			if code != 1 || !strings.Contains(said, "[R1]") && !strings.Contains(said, "R1 ") || !strings.Contains(said, "resolve dependencies with cargo metadata --locked --offline --format-version 1") {
				t.Fatalf("shape %d %q: the standard said %d %q", n, shape.cmd, code, said)
			}
			if code2 == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "not-admitted") || len(b.ledgerEvents("")) != 0 {
				t.Fatalf("shape %d %q: the gate: %d %v", n, shape.cmd, code2, reply)
			}
			continue
		}
		if reply["class_a"] == nil {
			t.Fatalf("shape %d %q: standard %d %q; gate %d %v", n, shape.cmd, code, said, code2, reply)
		}
		rows, _ := classA(reply)
		if code != 0 || code2 != 0 || reply["final"] != "pass" || len(rows) != 1 || rows[0]["id"] != shape.id || rows[0]["status"] != "pass" {
			t.Fatalf("shape %d %q: standard %d %q; gate %d %v", n, shape.cmd, code, said, code2, reply)
		}
		// A member added without refreshing the lock turns the same real preflight red, and refreshing the lock
		// recovers it: the check resolves the lock, it does not only key on it.
		reads := []string{"Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "core", "extra"}
		b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"extra\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
		b.write("extra/Cargo.toml", "[package]\nname = \"extra_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
		b.write("extra/src/lib.rs", "pub fn three() -> u32 {\n    3\n}\n")
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": shape.id, "cmd": shape.cmd, "reads": reads}},
			"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": reads,
				"b": []string{"cargo clippy --workspace --release --locked", "cargo test --workspace --no-run --release --locked"}, "tests": []string{}}},
		})
		b.commit(fmt.Sprintf("repository %d: a member added, the lock not refreshed", n))
		code2, reply = b.ciJSON("check")
		if rows, _ = classA(reply); code2 == 0 || reply["final"] == "pass" || len(rows) != 1 || rows[0]["id"] != shape.id || rows[0]["status"] != "fail" {
			t.Fatalf("shape %d %q: a member added without the lock did not turn the check red: %d %v", n, shape.cmd, code2, reply)
		}
		cargoIn(b, b.repo, "generate-lockfile", "--offline")
		b.commit(fmt.Sprintf("repository %d: the lock refreshed", n))
		code2, reply = b.ciJSON("check")
		if rows, _ = classA(reply); code2 != 0 || reply["final"] != "pass" || len(rows) != 1 || rows[0]["status"] != "pass" {
			t.Fatalf("shape %d %q: refreshing the lock did not recover the check: %d %v", n, shape.cmd, code2, reply)
		}
	}
}

// ssot2PreflightBSetupRuns is how many times the setup step named `name` has run so far.
func ssot2PreflightBSetupRuns(b *envBox, name string) (n int) {
	for _, e := range b.ledgerEvents("setup") {
		if e["name"] == name {
			n++
		}
	}
	return n
}

// L138 (engine side of the reads half): a setup step that omits its `reads` is read by the engine as reading the
// whole repository, so the omission can only make it run more often and never lets a stale result stand. Beside it,
// the same step with its reads declared is left alone by a change that is none of its business. The standard is what
// then tells the author to declare them (TestL138ASetupStep...).
func TestL138ASetupStepWithNoDeclaredReadsRunsAgainOnAnyChangeAndOneWithReadsDoesNot(t *testing.T) {
	for _, withReads := range []bool{true, false} {
		b := newBox(t)
		b.write("lock.txt", "v1\n")
		b.write("ws1/src.txt", "one\n")
		s := map[string]any{"cmd": stepCmd("setup", b.ledger, "ws", "../lock.txt"), "outputs": []string{"ws-installed.txt"}}
		if withReads {
			s["reads"] = []string{"lock.txt"}
		}
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "c", "cmd": stepCmd("pass"), "reads": []string{"ws1"}}},
			"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "lock.txt"},
				"setup": []any{s},
				"b":     []string{stepCmd("step", b.ledger, "ws1-b", "src.txt")}}},
		})
		b.commit("setup step, reads declared: " + fmt.Sprint(withReads))
		if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" || ssot2PreflightBSetupRuns(b, "ws") != 1 {
			t.Fatalf("reads declared %v: first build: %d %v; setup ran %d times", withReads, code, reply, ssot2PreflightBSetupRuns(b, "ws"))
		}
		// A change to a file inside the workspace and outside what the setup step reads.
		b.write("ws1/src.txt", "two\n")
		b.commit("a change the setup step does not read")
		if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
			t.Fatalf("reads declared %v: second build: %d %v", withReads, code, reply)
		}
		want := map[bool]int{true: 1, false: 2}[withReads]
		if got := ssot2PreflightBSetupRuns(b, "ws"); got != want {
			t.Fatalf("reads declared %v: the setup step ran %d times in all, want %d (no reads means the whole repository)", withReads, got, want)
		}
	}
}

// ssot2PreflightBMixedApp is a Cargo package with a frontend folder, in the shape of the testkit's mixed native
// journey: a frontend step that reads only `frontend`, and a Cargo compile that either leaves the frontend out of its
// reads (independent) or lists it because the Rust code embeds it with include_str! (embedded).
func ssot2PreflightBMixedApp(b *envBox, embedded bool) {
	b.t.Helper()
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	b.write("Cargo.toml", "[package]\nname = \"rr_native\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[workspace]\n\n[profile.release]\nstrip = \"symbols\"\n")
	main := "fn main() {\n    println!(\"rust:v1\");\n}\n"
	if embedded {
		main = "const UI: &str = include_str!(\"../frontend/ui.txt\");\nfn main() {\n    println!(\"rust:v1 {}\", UI.trim());\n}\n"
	}
	b.write("src/main.rs", main)
	b.write("frontend/ui.txt", "ui:v1\n")
	if _, err := os.Stat(filepath.Join(b.repo, "Cargo.lock")); err != nil {
		cargoIn(b, b.repo, "generate-lockfile", "--offline")
	}
	rust := []string{"Cargo.toml", "Cargo.lock", "src"}
	if embedded {
		rust = append(rust, "frontend")
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"Cargo.toml", "src", "frontend"}}},
		"workspaces": []map[string]any{{"id": "desktop", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "frontend"},
			"b": []any{
				map[string]any{"cmd": stepCmd("pass"), "reads": []string{"frontend"}},
				map[string]any{"cmd": "cargo check --release --locked", "reads": rust},
			}}},
	})
}

// ssot2PreflightBStatuses is the status of each step of the one job a request ran, by step name.
func ssot2PreflightBStatuses(t *testing.T, reply map[string]any) map[string]string {
	t.Helper()
	got := map[string]string{}
	results, _ := reply["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("want one job result: %v", reply)
	}
	for _, s := range results[0].(map[string]any)["steps"].([]any) {
		m := s.(map[string]any)
		got[fmt.Sprint(m["name"])] = fmt.Sprint(m["status"])
	}
	return got
}

// L138 (mixed native edits, engine side of the testkit's nativeFrontendRustInvalidation): a frontend edit and a Rust
// edit in one workspace invalidate exactly what declares them. With the Rust compile independent of the frontend, a
// frontend edit runs the frontend step and leaves the Cargo compile reused; when the Rust code embeds the frontend
// (include_str!) and says so in its reads, the same edit runs the compile too. A Rust edit runs the compile and
// leaves the frontend step reused in both.
func TestL138AFrontendEditAndARustEditInvalidateExactlyWhatDeclaresThem(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		b := newBox(t)
		ssot2PreflightBMixedApp(b, embedded)
		b.commit(fmt.Sprintf("mixed app, frontend embedded: %v", embedded))
		if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
			t.Fatalf("embedded=%v: first build: %d %v", embedded, code, reply)
		}
		if code, reply := b.ciJSON("b"); code != 0 || len(reply["jobs"].([]any)) != 0 {
			t.Fatalf("embedded=%v: the same commit again queued work: %v %v", embedded, reply["jobs"], ssot2PreflightBStatuses(t, reply))
		}

		b.write("frontend/ui.txt", "ui:v2\n")
		b.commit("a frontend edit")
		code, reply := b.ciJSON("b")
		got := ssot2PreflightBStatuses(t, reply)
		wantCompile := map[bool]string{false: "cached", true: "pass"}[embedded]
		if code != 0 || got["b:1"] != "pass" || got["b:2"] != wantCompile {
			t.Fatalf("embedded=%v: after a frontend edit: %d %v (want the frontend step run and the compile %s)", embedded, code, got, wantCompile)
		}

		src := "fn main() {\n    println!(\"rust:v2\");\n}\n"
		if embedded {
			src = "const UI: &str = include_str!(\"../frontend/ui.txt\");\nfn main() {\n    println!(\"rust:v2 {}\", UI.trim());\n}\n"
		}
		b.write("src/main.rs", src)
		b.commit("a Rust edit")
		code, reply = b.ciJSON("b")
		got = ssot2PreflightBStatuses(t, reply)
		if code != 0 || got["b:1"] != "cached" || got["b:2"] != "pass" {
			t.Fatalf("embedded=%v: after a Rust edit: %d %v (want the frontend step reused and the compile run)", embedded, code, got)
		}
	}
}

// ssot2PreflightBNodeApp is a Cargo workspace whose compile step is run by a Node script, as a desktop app's
// tools/cargo.mjs runs Cargo: the gate's validation of a command line cannot see inside the script, so the stand-in
// that stops the real compiler call is what holds it to the policy.
func ssot2PreflightBNodeApp(b *envBox, args string) {
	b.t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		b.t.Fatalf("the Node-wrapped Cargo journey needs Node on the machine: %v", err)
	}
	makeCargoWorkspace(b)
	b.write("tools/cargo.mjs", "import { spawnSync } from \"node:child_process\";\nconst r = spawnSync(\"cargo\", process.argv.slice(2), { stdio: \"inherit\", shell: false });\nprocess.exit(r.status === null ? 1 : r.status);\n")
	b.write("tools/cargo-swallow.mjs", "import { spawnSync } from \"node:child_process\";\nspawnSync(\"cargo\", process.argv.slice(2), { stdio: \"inherit\", shell: false });\nprocess.exit(0);\n")
	reads := []string{"core", "app", "Cargo.toml", "Cargo.lock", "tools"}
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": reads}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "kind": "cargo", "reads": reads, "b": []string{q(node) + " " + args}}},
	})
}

// L175 (Node-wrapped Cargo, native phases): a desktop app's Cargo runs from a Node script, so the step line names
// `node`, and the gate's reading of the command line cannot see the compile inside it. The compile is held where it
// can be seen: at the stand-in compiler. A release check run through the script is admitted and compiled in the
// gate's own folder; the dev profile through the script is refused at the compiler with the policy's words, and a
// script that swallows that refusal and exits 0 still fails the step.
func TestL175ANodeWrappedCargoIsAdmittedAndHeldToTheReleaseProfileEvenWhenTheScriptSwallowsTheRefusal(t *testing.T) {
	b := newBox(t)
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	ssot2PreflightBNodeApp(b, "tools/cargo.mjs check --workspace --locked --release")
	b.commit("a node-wrapped release check")
	code, reply := b.ciJSON("b")
	results, _ := reply["results"].([]any)
	if code != 0 || reply["final"] != "pass" || len(results) != 1 {
		t.Fatalf("a node-wrapped release check: %d %v", code, reply)
	}
	result := results[0].(map[string]any)
	step := result["steps"].([]any)[0].(map[string]any)
	if cache, _ := step["cache"].(map[string]any); cache["compiled"] != 2.0 {
		t.Fatalf("the wrapped check did not compile both crates through the gate: %v", step)
	}
	if _, err := os.Stat(filepath.Join(b.repo, "target")); err == nil {
		t.Fatal("the wrapped compile wrote a target folder into the repository")
	}

	for n, args := range []string{
		"tools/cargo.mjs check --workspace --locked",
		"tools/cargo-swallow.mjs check --workspace --locked",
	} {
		ssot2PreflightBNodeApp(b, args)
		b.write("core/src/lib.rs", fmt.Sprintf("pub fn two() -> u32 {\n    %d\n}\n", 100+n))
		b.commit("wrapped " + args)
		code, reply = b.ciJSON("b")
		results, _ = reply["results"].([]any)
		if code != 1 || reply["final"] != "fail" || len(results) != 1 {
			t.Fatalf("%s: the dev profile through the script was not refused: %d %v", args, code, reply["final"])
		}
		failed := results[0].(map[string]any)
		tail := fmt.Sprint(lastStep(failed)["tail"])
		if failed["status"] != "fail" || !strings.Contains(tail, "only the release profile is built, and this compile is in the 'debug' profile") ||
			!strings.Contains(tail, "A script run by a step is held to the same rule as the step list") {
			t.Fatalf("%s: the dev profile through the script was not refused at the compiler: %v", args, failed)
		}
	}
}
