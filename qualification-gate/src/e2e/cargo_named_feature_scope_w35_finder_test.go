package e2e_test

import (
	"os"
	"strings"
	"testing"
)

func TestNamedCargoScopeCannotBorrowAFeatureSkippedWorkspaceTarget(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a named target selects same-named targets of every selected workspace member", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"one\", \"two\"]\n"+release)
		j.write("one/Cargo.toml", crate("jrn_named_scope_one")+"\n[lib]\ndoctest = false\n")
		j.write("two/Cargo.toml", crate("jrn_named_scope_two")+`[lib]
doctest = false
[features]
gated = []
[[test]]
name = "smoke"
path = "tests/smoke.rs"
required-features = ["gated"]
`)
		j.write("one/src/lib.rs", "pub fn fixture() {}\n")
		j.write("two/src/lib.rs", "pub fn fixture() {}\n")
		j.write("one/tests/smoke.rs", "#[test] fn available() {}\n")
		const marker = "feature-gated workspace test ran"
		j.write("two/tests/smoke.rs", "#[test] fn available() { println!(\""+marker+"\"); }\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const base = "cargo test --locked --offline --release"
		plan := func(flags, producer string) {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "one", "two"},
				"b":     []string{base + flags + " " + producer + " --no-run"},
				"tests": []string{base + flags + " --test smoke -- --nocapture"},
			})))
		}
		plan(" --package jrn_named_scope_one", "--all-targets")
		j.commit("explicit single package can borrow its sole same-named target")
		j.ask(0, "build", "--workspace", "app")
		plan(" --workspace --features jrn_named_scope_two/gated", "--test smoke")
		j.commit("exact named producer with both required targets enabled")
		doc := j.ask(0, "build", "--workspace", "app")
		p, _ := at(doc, "test", "outcomes", 0, "log").(string)
		raw, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(raw), marker) {
			t.Fatalf("positive did not actually execute the feature-gated test: %v %q (%v)", err, raw, doc)
		}
		plan(" --workspace", "--test smoke")
		j.commit("exact Cargo rejects a required feature missing on one named target")
		contains(t, "native named selector must require B's feature", j.say(1, "build", "--workspace", "app"), "requires the features", "gated")
		plan(" --workspace", "--all-targets")
		j.commit("broad no-run legitimately skips one matching named target")
		out := j.say(1, "build", "--workspace", "app")
		if !strings.Contains(out, "requires the features") && !strings.Contains(out, "exact Stage 2") {
			t.Errorf("named admission must give a targeted feature or exact proof reason: %s", out)
		}
	})
}
