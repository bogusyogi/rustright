package e2e_test

import (
	"os"
	"strings"
	"testing"
)

func TestRetainedCargoReleaseShortAndLongShareProof(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("Cargo -r and --release select the same retained program, but dev does not", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_release_alias")+release)
		j.write("rust-toolchain.toml", pin)
		const marker = "native release alias witness ran"
		j.write("tests/native.rs", "#[test] fn witness() { assert!(!cfg!(debug_assertions)); println!(\""+marker+"\"); }\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --test native"
		for _, v := range []struct{ producer, consumer string }{
			{"--release", "--release"}, {"--release", "-r"}, {"-r", "--release"}, {"--release", "--profile dev"},
		} {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "tests"},
				"b": []string{command + " " + v.producer + " --no-run"}, "tests": []string{command + " " + v.consumer + " -- --nocapture"},
			})))
			j.commit("native release alias: producer " + v.producer + ", consumer " + v.consumer)
			code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
			if v.consumer == "--profile dev" {
				// P6 refuses non-release Cargo commands before Stage 3.
				// TestCargoSelectionAliasesKeepOnlyEquivalentProof also checks
				// that the dev profile cannot borrow release proof.
				standard := checkRows(doc)["standard"]
				log, _ := standard["log"].(string)
				raw, err := os.ReadFile(log)
				if code == 0 || standard["status"] != "fail" || err != nil ||
					!strings.Contains(string(raw), "P6 workspace") || !strings.Contains(string(raw), "--profile dev") ||
					strings.Contains(string(raw), marker) {
					t.Errorf("developer profile must be refused by the standard: %d %v %q (%v)", code, doc, raw, err)
				}
				continue
			}
			p, _ := at(doc, "test", "outcomes", 0, "log").(string)
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("required native log missing: %v (%v)", err, doc)
			}
			if code != 0 || !strings.Contains(string(raw), marker) {
				t.Errorf("equivalent Cargo flags %+v must execute the release binary: %d %s (%v)", v, code, raw, doc)
			}
		}
	})
}
