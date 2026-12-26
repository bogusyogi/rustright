package main

import "testing"

// Old journeys (26 December 2026): the crate journey expects that a second build with nothing changed runs no crate step, on a fresh target
// too. The list belongs to the steps that make a product (cargo build, run, rustc, package; tauri; right-release build-app and journeys-build),
// and to the steps that compile test programs (cargo test, --no-run, nextest). A lint, check, doc or fmt step makes no product and asks for no
// list: its pass is judged as before the list existed. An ignored file a lint reads cannot make a wrong product, since a lint writes none.

// TestOld1ListBelongsToProductAndTestSteps: which steps ask for a list.
func TestOld1ListBelongsToProductAndTestSteps(t *testing.T) {
	cargo := &Workspace{ID: "app", Kind: "cargo"}
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cargo build --release", true},
		{"cargo +stable --locked build", true}, // a toolchain or a flag before the verb
		{"cargo run --release", true},
		{"cargo rustc --release", true},
		{"cargo package --no-verify", true},
		{"cargo test --no-run --release", true},
		{"cargo nextest run", true},
		{"pnpm tauri build", true},
		{"pnpm exec right-release build-app --platform mac", true},
		{"pnpm exec right-release journeys-build --manifest journeys.toml", true},
		{"cargo clippy -p app --all-targets --no-deps -- -D warnings", false},
		{"cargo check --locked", false},
		{"cargo --locked check", false},
		{"cargo doc --no-deps", false},
		{"cargo fmt --check", false},
		{"cargo clippy --lib && cargo build --release", true}, // a product among lints is a product
	} {
		if got := listsReadsA(cargo, c.cmd); got != c.want {
			t.Errorf("listsReadsA(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

// TestOld2TestStepKeepsAnEmptyListWithNoDepInfo: a test step with no dep-info at all keeps an empty list, so its pass stands.
func TestOld2TestStepKeepsAnEmptyListWithNoDepInfo(t *testing.T) {
	cargo := &Workspace{ID: "app", Kind: "cargo"}
	if !keepsListA(cargo, "cargo test --no-run --release", "none") {
		t.Error("a test step with no dep-info kept no list, so its pass would run for ever")
	}
}

// TestOld3ProductWithNoDepInfoKeepsNoList: a product step with no dep-info loses its pass: a program was due and is missing.
func TestOld3ProductWithNoDepInfoKeepsNoList(t *testing.T) {
	cargo := &Workspace{ID: "app", Kind: "cargo"}
	if keepsListA(cargo, "cargo build --release", "none") {
		t.Error("a product step with no dep-info kept a list")
	}
}

// TestOld4LintPassIsJudgedAsBefore: a lint asks for no list and keeps none, so its stored pass stands on its key, as it did before lists.
func TestOld4LintPassIsJudgedAsBefore(t *testing.T) {
	cargo := &Workspace{ID: "app", Kind: "cargo"}
	for _, units := range []string{"none", "listed"} {
		if keepsListA(cargo, "cargo clippy -p app --all-targets --no-deps -- -D warnings", units) {
			t.Errorf("a lint kept a list (units %s)", units)
		}
	}
}
