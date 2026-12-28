package main

import "testing"

func TestCargoSelectionAliasesKeepOnlyEquivalentProof(t *testing.T) {
	const long = "cargo test --release --package hello --features a,b --test selected"
	const short = "cargo test -r -p hello -F a,b --test selected"
	want, _ := parseCargoTest(long)
	got, ok := parseCargoTest(short)
	if !ok || got.key() != want.key() || got.docKey() != want.docKey() {
		t.Fatalf("same Cargo flags need the same artifact and doctest proof: %q != %q", got.key(), want.key())
	}
	raw := short + " --no-run"
	if rewritten, _, accepted := noRunCommand(raw); !accepted || rewritten != raw+" "+messageFormat {
		t.Fatalf("producer's actual short arguments changed: %q (%v)", rewritten, accepted)
	}
	for _, different := range []string{
		"cargo test --profile dev --package hello --features a,b --test selected",
		"cargo test --release --package other --features a,b --test selected",
		"cargo test --release --package hello --features b,a --test selected",
		"cargo test --release --package hello --features a --test selected",
		"cargo test --release --package hello --features a,b --target host-tuple --test selected",
	} {
		s, ok := parseCargoTest(different)
		if !ok || s.key() == want.key() || s.docKey() == want.docKey() {
			t.Errorf("unsafe alias normalization changed a different artifact selection: %q vs %q", s.key(), want.key())
		}
	}
}
