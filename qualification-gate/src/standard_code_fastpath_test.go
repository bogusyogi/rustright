package main

import (
	"regexp"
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
