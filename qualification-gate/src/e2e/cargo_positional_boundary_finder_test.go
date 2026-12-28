package e2e_test

import (
	"os"
	"strings"
	"testing"
)

func TestRetainedCargoRequiresSeparatorBeforeSecondPositional(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("only one bare Cargo TESTNAME precedes the literal separator", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_cargo_positional_boundary")+release+`
[[test]]
name = "argv_native"
path = "tests/argv_native.rs"
harness = false
`)
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "pub fn fixture() {}\n")
		const marker = "synthetic argv launch observed"
		j.write("tests/argv_native.rs", `fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    assert_eq!(args.len(), 2);
    assert_eq!(args[0], "one");
    assert_eq!(args[1], "two");
    println!("synthetic argv launch observed");
}
`)
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --release --test argv_native"
		setPlan := func(consumer string) {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "tests"},
				"b": []string{command + " --no-run"}, "tests": []string{command + consumer},
			})))
		}
		observe := func(doc map[string]any) string {
			t.Helper()
			log, _ := at(doc, "test", "outcomes", 0, "log").(string)
			raw, err := os.ReadFile(log)
			if err != nil {
				t.Fatalf("required test log was unavailable: %v (%v)", err, doc)
			}
			return string(raw)
		}
		setPlan(" one -- two")
		j.commit("one Cargo TESTNAME and one argument after the separator")
		if text := observe(j.ask(0, "build", "--workspace", "app")); !strings.Contains(text, marker) {
			t.Fatal("valid native test arguments did not reach the executable")
		}
		setPlan(" one two")
		j.commit("two bare Cargo TESTNAME tokens are not a valid command")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		text := observe(doc)
		if code == 0 || strings.Contains(text, marker) || !strings.Contains(text, "Cargo accepts at most one bare TESTNAME; put additional test arguments after --") {
			t.Errorf("the invalid Cargo command launched a retained test: exit %d, %v", code, doc)
		}
	})
}
