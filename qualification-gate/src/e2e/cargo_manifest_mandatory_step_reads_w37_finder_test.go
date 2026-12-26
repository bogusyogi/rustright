package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCargoStageTwoCacheIncludesItsManifestDespiteStepReadOverride(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a Cargo.toml-only feature change must not lend the prior retained Rust binary", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "pub fn fixture() {}\n")
		const marker = "manifest default feature reached native test"
		j.write("tests/native.rs", "#[test] fn witness() { if cfg!(feature = \"fail_test\") { panic!(\""+marker+"\"); } }\n")
		setManifest := func(enabled string) {
			j.write("Cargo.toml", crate("jrn_manifest_mandatory")+release+"\n[features]\ndefault = ["+enabled+"]\nfail_test = []\n")
		}
		setManifest("")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		lockPath := filepath.Join(j.repo, "Cargo.lock")
		oldLock, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		const command = "cargo test --locked --offline --release --test native"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "tests"},
			"b":     []map[string]any{{"cmd": command + " --no-run", "reads": []string{"src", "tests", "Cargo.lock"}}},
			"tests": []string{command},
		})))
		j.commit("passing feature-disabled release test with a step-local reads override")
		j.ask(0, "build", "--workspace", "app")
		setManifest("\"fail_test\"")
		if nowLock, err := os.ReadFile(lockPath); err != nil || string(nowLock) != string(oldLock) {
			t.Fatalf("fixture must change no lock input: %v", err)
		}
		j.commit("change only default features in the effective Cargo manifest")
		contains(t, "manifest-only feature change reached the rerun", j.say(1, "build", "--workspace", "app"), marker)
	})
}
