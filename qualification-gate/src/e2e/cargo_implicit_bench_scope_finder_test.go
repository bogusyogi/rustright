package e2e_test

import (
	"os"
	"strings"
	"testing"
)

// --benches means all targets marked bench=true, not just files of target kind
// bench. Broad retention has no serialized membership bit for that projection.
func TestImplicitCargoBenchesCannotPassByDroppingBenchedLibrary(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a broader retained set cannot omit the failing library selected by Cargo --benches", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_implicit_benches")+release+"\n[lib]\nbench = true\n")
		j.write("rust-toolchain.toml", pin)
		const failure = "benched library witness ran"
		j.write("src/lib.rs", "#[test] fn relevant_library() { panic!(\""+failure+"\"); }\n")
		j.write("benches/known.rs", "#[test] fn named_bench_passes() {}\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --release"
		setPlan := func(producer, consumer string) {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "benches"},
				"b": []string{command + " " + producer + " --no-run"}, "tests": []string{command + " " + consumer},
			})))
		}
		setPlan("--all-targets", "--bench known")
		j.commit("named benchmark control using broader retained output")
		if got := at(j.ask(0, "build", "--workspace", "app"), "test", "outcomes", 0, "status"); got != "pass" {
			t.Fatalf("an explicitly named benign bench did not qualify: %v", got)
		}
		setPlan("--benches", "--benches")
		j.commit("confirm a matching native Cargo bench producer includes the library")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		log, _ := at(doc, "test", "outcomes", 0, "log").(string)
		raw, err := os.ReadFile(log)
		if code == 0 || err != nil || !strings.Contains(string(raw), failure) {
			t.Fatalf("exact producer did not run the deliberate benched library failure: exit %d, log error %v, %v", code, err, doc)
		}
		setPlan("--all-targets", "--benches")
		j.commit("broader compiler artifact evidence must not omit the failed benched library")
		code, doc = gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		log, _ = at(doc, "test", "outcomes", 0, "log").(string)
		raw, err = os.ReadFile(log)
		const exactProof = "implicit --benches requires an exact Stage 2 --benches --no-run proof"
		if code == 0 || at(doc, "test", "outcomes", 0, "status") == "pass" || err != nil ||
			(!strings.Contains(string(raw), failure) && !strings.Contains(string(raw), exactProof)) {
			t.Errorf("broader producer must run the failed library or report the exact proof needed: exit %d, log error %v, %v", code, err, doc)
		}
	})
}
