package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// A Stage 3 program is evidence from today's admitted Stage 2 steps, not every
// binary or retention entry ever written under this workspace's target path.
func TestRetainedProgramCannotOutliveItsStage2Producer(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a removed producer cannot certify a changed integration test", func(t *testing.T) {
		j.clear()
		const flags = " --release --locked --offline"
		const produce = "cargo test" + flags + " --test fixture --no-run"
		const consume = "cargo test" + flags + " --test fixture -- --nocapture"
		const oldPass, newFailure = "finder original fixture executed", "finder changed fixture failed"
		plan := func(command string) {
			t.Helper()
			j.plan(planOf(nil, map[string]any{
				"id": "app", "dir": ".", "kind": "cargo",
				"reads": []string{"Cargo.toml", "Cargo.lock", "src", "tests"},
				"b":     []string{command}, "tests": []string{consume},
			}))
		}
		j.write("Cargo.toml", crate("finder_retained")+release)
		j.write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"finder_retained\"\nversion = \"0.1.0\"\n")
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "pub fn answer() -> u8 {\n    42\n}\n")
		j.write("tests/fixture.rs", "#[test]\nfn selected() {\n    println!(\""+oldPass+"\");\n}\n")
		plan(produce)
		j.commit("admit the original test producer")
		args := []string{"build", "--workspace", "app", "--json"}
		outcome := func(doc map[string]any, key string) string {
			return fmt.Sprint(at(doc, "test", "outcomes", 0, key))
		}
		var firstLog string
		code, initial := gateJSON(t, j.envBox, args...)
		if log := outcome(initial, "log"); log != "" && log != "<nil>" {
			firstLog = readText(t, log)
		}
		if code != 0 || outcome(initial, "status") != "pass" || !strings.Contains(firstLog, oldPass) {
			t.Fatalf("original retained program never passed: exit %d answer %v log %q", code, initial, firstLog)
		}

		j.write("tests/fixture.rs", "#[test]\nfn selected() {\n    panic!(\""+newFailure+"\");\n}\n")
		const appBuild = "cargo build" + flags
		plan(appBuild)
		j.commit("change the test and remove its Stage 2 producer")
		code, got := gateJSON(t, j.envBox, args...)
		if log := outcome(got, "log"); log == "" || log == "<nil>" {
			t.Fatalf("not a Stage 3 outcome: exit %d, answer %v", code, got)
		}
		if log := readText(t, outcome(got, "log")); code != 1 || !strings.Contains(log, "a test step compiles no Rust") || strings.Contains(log, oldPass) {
			t.Errorf("unchanged Stage 3 command used an obsolete retained program, not a missing-producer refusal: exit %d answer %v log %q", code, got, log)
		}
		if ran := ran(got, "app"); len(ran) == 0 {
			t.Error("the new ordinary app build must reach its Stage 2 command")
		}

		plan(produce)
		j.commit("restore the producer, with the changed test")
		code, restored := gateJSON(t, j.envBox, args...)
		restoredLog := readText(t, outcome(restored, "log"))
		if code != 1 || outcome(restored, "status") != "fail" || !strings.Contains(restoredLog, newFailure) {
			t.Fatalf("current producer control did not execute the changed failing test: exit %d, answer %v, log %q", code, restored, restoredLog)
		}
	})
}
