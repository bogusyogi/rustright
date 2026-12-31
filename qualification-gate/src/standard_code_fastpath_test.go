package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestStdCodeCandidatePreservesDetectorDecisions(t *testing.T) {
	for _, tt := range []struct {
		re   *regexp.Regexp
		body string
		want bool
	}{
		{stdTarget, "let path = target/release/app", true}, {stdTarget, "// target/release/app", false}, {stdTarget, "/* target/debug */\ntarget/release/app", true},
		{suiteOldRust, `#[cfg(feature = "qa-native")]`, true}, {suiteOldRust, "// rightkit_qa::run()", false},
		{suiteOldRust, `#![cfg(feature = "qa-native")]`, true}, {suiteOldRust, "# rightkit_qa::run()", false},
		{suiteOldCommand, "right-release journeys-build", true}, {suiteOldCommand, "# right-release journeys-build", false},
		{stdBespoke, "Azure.CodeSigning", true}, {stdBespoke, "/* XCRUN notarytool */", false},
	} {
		if got := stdCode(tt.body, tt.re); got != tt.want {
			t.Errorf("stdCode(%q) = %t, want %t", tt.body, got, tt.want)
		}
	}
}

// RightKit keeps old Rust app source as data in its migration test. Its
// existing evidence must stay identical, but a new live cfg must still fail.
func TestRustAttributeInExampleDoesNotChangeEvidence(t *testing.T) {
	const file = "crates/example/src/guard.rs"
	const attribute = "#[cfg(feature = \"qa-native\")]"
	const command = "rightkit_qa::embedded::Control::new();"
	const label = "Q1 " + file + " calls a retired QA route"
	files := map[string]bool{file: true}
	for _, hashes := range []string{"#", "##", "####"} {
		example := "const LEGACY: &str = r" + hashes + "\"\nfn run() {\n    " + attribute + "\n}\n\"" + hashes + ";\n"
		if stdCode(example, suiteOldRust) {
			t.Errorf("Rust example produced an active finding with %d hashes", len(hashes))
		}
		for _, live := range []bool{false, true} {
			source := command + "\n" + example
			want := []string{command}
			if live {
				source += attribute + "\nfn active() {}\n"
				want = append(want, attribute)
			}
			read := func(string) string { return source }
			evidence := suiteRetired(files, read, func(string, string, ...any) {})
			if !slices.Equal(evidence[label], want) {
				t.Errorf("raw Rust example changed active evidence: %q, want %q", evidence[label], want)
			}
			if !q1LinesAt(read, "rightkit", files)[label] {
				t.Error("lost a retired QA command from a history entry without journeys.toml")
			}
		}
	}
}

func TestStandardMarkerScansDoNotAllocatePerLine(t *testing.T) {
	const n = 2048
	text := strings.Repeat("    let target = rightkit_agent::Template::new(API_KEY_NAME);\n", n)
	found := false
	cost := testing.AllocsPerRun(4, func() {
		found = stdCode(text, stdTarget) || stdCode(text, suiteOldRust)
	})
	if found {
		t.Fatal("an ordinary crate name triggered a detector")
	}
	t.Logf("marker lines=%d allocations=%.0f", n, cost)
	if cost >= n/8 {
		t.Fatalf("marker scan allocated %.0f times for %d ordinary lines", cost, n)
	}
	for _, tt := range []struct {
		detector *regexp.Regexp
		line     string
	}{
		{stdTarget, "target\\\\release\\\\app"},
		{suiteOldRust, "rightkit_control::pass()"},
		{suiteOldRust, "rightkit_qa::run()"},
		{suiteOldRust, "rightkit_hardcodes target/release instead of reading GATE_TARGET_DIRqa::run()"},
	} {
		if !stdCode(text+tt.line, tt.detector) {
			t.Errorf("detector skipped %q", tt.line)
		}
		if stdCode("ReM "+tt.line, tt.detector) {
			t.Errorf("rem comment was counted: %q", tt.line)
		}
	}
}
