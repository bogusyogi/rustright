package main

import (
	"strings"
	"testing"
)

// TestSix3NoCommentOutsideQuotesC proves a `#` is a comment only after a space and outside quotes: a quoted "PR #1", ${#x} and a#b keep
// their text, and a workflow that runs cargo after a quoted # is still C2.
func TestSix3NoCommentOutsideQuotesC(t *testing.T) {
	for in, want := range map[string]string{
		`run: echo "PR #1" && cargo build --release`: `run: echo "PR #1" && cargo build --release`,
		`run: cargo build # note`:                    `run: cargo build`,
		`run: echo ${#x}`:                            `run: echo ${#x}`,
		`run: echo a#b`:                              `run: echo a#b`,
		`run: echo 'x #y'`:                           `run: echo 'x #y'`,
	} {
		if got := stdNoComment(in); got != want {
			t.Errorf("stdNoComment(%q) = %q, want %q", in, got, want)
		}
	}
	r := stdApp(t)
	r.write(".gate.toml", six1Baseline)
	r.write(".github/workflows/nightly.yml", "on:\n  push:\n    branches: [main]\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo \"PR #1\" && cargo build --release\n")
	stdExpect(t, r, "[C2]", "a push workflow that compiles after a quoted #")
}

// TestSix3CapLintsC proves --cap-lints and a blanket allow of warnings after `--` are refused for clippy, rustc and rustdoc, and a named
// lint allowed is not.
func TestSix3CapLintsC(t *testing.T) {
	for _, cmd := range []string{
		"cargo clippy --release --locked --all-targets -- -D warnings --cap-lints allow",
		"cargo rustc --release --locked -- --cap-lints=allow",
		"cargo clippy --release --locked -- -A warnings",
		"cargo rustdoc --release --locked -- --allow warnings",
	} {
		if why := cargoProblem(cmd, "build"); why == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	if why := cargoProblem("cargo clippy --release --locked -- -D warnings -A clippy::needless_return", "build"); why != "" {
		t.Errorf("a named lint allowed is refused: %s", why)
	}
}

// TestSix3GoToolchainQuotedC proves GOTOOLCHAIN=local is allowed with its quotes, single or double, and another toolchain is refused.
func TestSix3GoToolchainQuotedC(t *testing.T) {
	for _, cmd := range []string{`GOTOOLCHAIN="local" go build ./...`, `GOTOOLCHAIN='local' go build ./...`, "GOTOOLCHAIN=local go build ./..."} {
		if why := goProblem(cmd); why != "" {
			t.Errorf("%q is refused: %s", cmd, why)
		}
	}
	if goProblem("GOTOOLCHAIN=go1.99 go build ./...") == "" {
		t.Errorf("GOTOOLCHAIN=go1.99 is not refused")
	}
}

// TestSix3FlagWordingC proves a compiler flag after `--` is named as written, and that -C and -Z get no feature as their way out.
func TestSix3FlagWordingC(t *testing.T) {
	why := cargoProblem("cargo rustc --release --locked -- -C target-cpu=native", "build")
	if !strings.Contains(why, "-C") || strings.Contains(why, "-c ") || strings.Contains(why, "features") || !strings.Contains(why, "strip") {
		t.Errorf("-C is named or answered wrongly: %q", why)
	}
	if why := cargoProblem("cargo rustc --release --locked -- -Z unstable-options", "build"); !strings.Contains(why, "-Z") || strings.Contains(why, "features") {
		t.Errorf("-Z is named or answered wrongly: %q", why)
	}
	if why := cargoProblem("cargo rustc --release --locked -- --cfg feature_x", "build"); !strings.Contains(why, "features") {
		t.Errorf("--cfg has no feature as its way out: %q", why)
	}
}
