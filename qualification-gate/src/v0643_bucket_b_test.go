package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStandardRatchetP7P8P9AndTwoWayFile(t *testing.T) {
	baseFiles := func() map[string]string {
		return map[string]string{
			"rust-toolchain.toml":    "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n",
			"Cargo.toml":             "[workspace]\nresolver = \"3\"\nmembers = [\"crates/demo\"]\n[profile.release]\nstrip = \"symbols\"\n",
			"Cargo.lock":             "version = 4\n\n[[package]]\nname = \"demo\"\nversion = \"0.1.0\"\n",
			"crates/demo/Cargo.toml": "[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"crates/demo/src/lib.rs": "pub fn ok() -> u32 { 1 }\n",
		}
	}
	runStd := func(repo string, m map[string]string) []string {
		files := map[string]bool{}
		for k := range m {
			files[k] = true
		}
		broken, err := standardRules(repo, files, func(k string) string { return m[k] })
		if err != nil {
			t.Fatalf("standardRules error: %v", err)
		}
		return broken
	}

	// 1. Clean crate with OUT_DIR include! and 3 tests/*.rs passes.
	clean := baseFiles()
	clean["crates/demo/src/lib.rs"] = "// include!(\"commented.rs\");\ninclude!(concat!(env!(\"OUT_DIR\"), \"/gen.rs\"));\n"
	for i := 1; i <= 3; i++ {
		clean[fmt.Sprintf("crates/demo/tests/t%d.rs", i)] = "#[test] fn t() {}\n"
	}
	if got := runStd(".", clean); len(got) != 0 {
		t.Fatalf("expected clean repo to pass, got %v", got)
	}

	// 2. Non-OUT_DIR include! in src/ fails P7; 4th tests/*.rs fails P8; >20,000 LOC fails P9.
	bad := baseFiles()
	bad["crates/demo/src/lib.rs"] = "include!(\"fragment.rs\");\n" + strings.Repeat("pub fn f() {}\n", 20001)
	for i := 1; i <= 4; i++ {
		bad[fmt.Sprintf("crates/demo/tests/t%d.rs", i)] = "#[test] fn t() {}\n"
	}
	got := strings.Join(runStd(".", bad), "\n")
	for _, rule := range []string{"P7 crates/demo/src/lib.rs", "P8 crates/demo", "P9 crates/demo"} {
		if !strings.Contains(got, rule) {
			t.Fatalf("missing %s in:\n%s", rule, got)
		}
	}

	// 3. Committed .gate-ratchet.json passes only on exact match and fails when stale (allowed > actual).
	bad[".gate-ratchet.json"] = `{"schema":"gate-ratchet/1","p7_includes":{"crates/demo/src/lib.rs":1},"p8_test_binaries":{"crates/demo":4},"p9_crate_src_loc":{"crates/demo":20002}}`
	if gotExact := runStd(".", bad); len(gotExact) != 0 {
		t.Fatalf("exact .gate-ratchet.json failed: %v", gotExact)
	}
	bad[".gate-ratchet.json"] = `{"schema":"gate-ratchet/1","p7_includes":{"crates/demo/src/lib.rs":2},"p8_test_binaries":{"crates/demo":5},"p9_crate_src_loc":{"crates/demo":20005}}`
	gotStale := strings.Join(runStd(".", bad), "\n")
	for _, rule := range []string{"P7 .gate-ratchet.json", "P8 .gate-ratchet.json", "P9 .gate-ratchet.json"} {
		if !strings.Contains(gotStale, rule) {
			t.Fatalf("stale ratchet ceiling did not fail %s:\n%s", rule, gotStale)
		}
	}
}

func TestTimingAttributionAndSlowestFlags(t *testing.T) {
	resetBuildTimings()
	start := time.Now()
	w := &cargoTimingWriter{started: start}
	w.observe(`{"reason":"compiler-artifact","package_id":"path+file:///d/alpha#0.1.0","manifest_path":"/d/alpha/Cargo.toml","fresh":false}`, start.Add(42*time.Second))
	w.observe(`{"reason":"compiler-artifact","package_id":"path+file:///d/beta#0.1.0","manifest_path":"/d/beta/Cargo.toml","fresh":true}`, start.Add(45*time.Second))
	w.observe(`{"reason":"compiler-artifact","package_id":"path+file:///d/gamma#0.1.0","manifest_path":"/d/gamma/Cargo.toml","fresh":false}`, start.Add(240*time.Second))
	noteCrateTimings(w.flush())
	noteTestBinaryTiming("gamma/integration", 125.4)

	crates, bins := snapshotBuildTimings()
	if crates["beta"] != 0 || crates["alpha"] < 40 || crates["gamma"] < 190 || bins["gamma/integration"] < 125 {
		t.Fatalf("unexpected timing snapshot: crates=%v bins=%v", crates, bins)
	}
	flags := flagsOf(M{"repo": "/Volumes/D/claude/rightkit", "commit": "1234567890abcdef", "worked_seconds": 720.0, "crate_seconds": crates, "test_binary_seconds": bins})
	if len(flags) != 1 || !strings.HasPrefix(flags[0], "rightkit at 1234567890 worked over 10 minutes (12; slowest: gamma ") || !strings.Contains(flags[0], "gamma/integration 125s") {
		t.Fatalf("unexpected >10m flag output: %v", flags)
	}
}

func TestGateCheckRunsClassBWithoutWritingBuildReceipts(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write(".gate.toml", `[[check]]
id = "ok"
cmd = "git status --porcelain"
reads = [".gate.toml"]

[workspace.demo]
extra_reads = [".gate.toml"]
dir = "."
kind = "node"
b = ["git status --porcelain"]
build = ["git rev-parse HEAD"]
tests = ["git rev-parse HEAD"]
`)
	sha := r.commit()
	if code := cliMain([]string{"check", r.dir, "--commit", sha, "--workspace", "demo", "--json"}); code != exitOK {
		t.Fatalf("gate check exit %d, want 0", code)
	}
	rkey, _ := repoKey(r.dir)
	tree, _ := treeOf(r.dir, sha)
	if isFile(resultFile(rkey, tree, "build")) || isFile(resultFile(rkey, tree, "test")) {
		t.Fatalf("gate check must never write build.json or test.json receipts")
	}
}

func TestCheckStepsLintsEveryOnePassSelection(t *testing.T) {
	only, why := checkSteps([]planStep{
		{Class: "b", Cmd: "cargo test -p alpha --all-features --locked --release"},
		{Class: "b", Cmd: "cargo test -p beta --locked"},
	}, true, true)
	if why != "" || len(only) != 2 || only[0].Cmd != "cargo clippy --package alpha --all-features --release --all-targets --no-deps --locked -- -D warnings" ||
		only[1].Cmd != "cargo clippy --package beta --release --all-targets --no-deps --locked -- -D warnings" || only[1].Name != "b:2" {
		t.Fatalf("unexpected check steps: %q %v", why, only)
	}
	if _, why := checkSteps([]planStep{{Class: "b", Cmd: "cargo build --release"}}, true, true); why == "" {
		t.Fatal("a one-pass workspace with nothing to lint must be refused")
	}
}
