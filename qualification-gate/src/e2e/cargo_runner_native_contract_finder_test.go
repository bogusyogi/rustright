package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The target and two-feature selection match RightKit's named
// dev_worker_override shape, but this package and the runner are synthetic.
func TestRetainedCargoRunnerPreservesNativeLaunchIntent(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("the configured runner receives the retained program and unchanged test arguments", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_runner_native_contract")+release+"\n[features]\ndev-worker-override = []\nrightapps = []\n")
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "pub fn fixture() {}\n")
		j.write("tests/dev_worker_override.rs", `
#[test]
fn selected_test() {
    assert!(cfg!(all(feature = "dev-worker-override", feature = "rightapps")));
}
#[test]
fn wrong_filter() {
    panic!("the runner's test filter was lost");
}
`)
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test -p jrn_runner_native_contract --locked --offline --release --features dev-worker-override,rightapps --test dev_worker_override"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "tests", ".cargo"},
			"b": []string{command + " --no-run"}, "tests": []string{command + " -- selected_test --exact"},
		})))
		ledger := filepath.Join(j.envBox.tmp, "native-runner-events.jsonl")
		args, err := json.Marshal([]string{filepath.ToSlash(testStepBin), "cargo-runner-record", filepath.ToSlash(ledger)})
		if err != nil {
			t.Fatal(err)
		}
		for _, predicate := range []string{"any()", "all()"} {
			j.write(".cargo/config.toml", "[target.'cfg("+predicate+")']\nrunner = "+string(args)+"\n")
			j.commit("synthetic Cargo runner predicate " + predicate)
			doc := j.ask(0, "build", "--workspace", "app")
			if got := at(doc, "test", "outcomes", 0, "status"); got != "pass" {
				t.Fatalf("configured predicate %s did not qualify its selected test: %v", predicate, doc)
			}
			raw, err := os.ReadFile(ledger)
			if predicate == "any()" {
				if !os.IsNotExist(err) {
					t.Fatalf("inactive runner was unexpectedly launched: %v", err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("active runner was not launched: %v", err)
			}
			var event struct {
				Kind string   `json:"kind"`
				Args []string `json:"argv"`
			}
			if err := json.Unmarshal(raw, &event); err != nil || event.Kind != "cargo-runner" || len(event.Args) != 3 ||
				!strings.HasPrefix(filepath.Base(event.Args[0]), "dev_worker_override") || event.Args[1] != "selected_test" || event.Args[2] != "--exact" {
				t.Errorf("unexpected native runner program/arguments: %+v, %v", event, err)
			}
		}
	})
}
