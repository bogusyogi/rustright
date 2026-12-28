package e2e_test

import (
	"os"
	"strings"
	"testing"
)

func TestRetainedCargoJobsDoesNotStartASecondCargoPlan(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("Cargo's jobs count still runs the retained executable directly", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_cargo_jobs_retained")+release)
		j.write("rust-toolchain.toml", pin)
		const marker = "jrn jobs retained program ran"
		j.write("tests/native.rs", "#[test] fn selected() { println!(\""+marker+"\"); }\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --release --test native"
		for _, flags := range []struct{ producer, consumer string }{
			{"", ""}, {" --jobs 1", " --jobs 1"}, {" --jobs 1", " -j 1"}, {" --jobs 1", " --jobs=1"}, {" --jobs 1", " -j1"},
		} {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "tests"},
				"b": []string{command + flags.producer + " --no-run"}, "tests": []string{command + flags.consumer + " -- --nocapture"},
			})))
			j.commit("same native executable, scheduler flag producer=" + flags.producer + " consumer=" + flags.consumer)
			code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
			path, _ := at(doc, "test", "outcomes", 0, "log").(string)
			raw, err := os.ReadFile(path)
			if code != 0 || err != nil || !strings.Contains(string(raw), "gate: 1 test executable(s) from the build") || !strings.Contains(string(raw), marker) {
				t.Errorf("scheduler flags %q should execute the retained native test, not send it back to Cargo: exit %d, log %v %q, %v", flags, code, err, raw, doc)
			}
		}
	})
}
