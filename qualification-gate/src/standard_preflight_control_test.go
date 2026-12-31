package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The uncached reference is the original standard-rs/1 algorithm.
func referenceRSSummary(body string) rsBlobSummary {
	stub := ""
	if stdCode(body, suiteOldRust) {
		stub = body
	} else if matches := rsStubKeep.FindAllString(body, -1); len(matches) > 0 {
		stub = strings.Join(matches, "\n")
	}
	if rsMayBeTest.MatchString(body) && !rsMayBeTest.MatchString(stub) {
		stub += "\n#[test]\n"
	}
	return rsBlobSummary{Lines: stdLineCount(body), Includes: stdRustIncludes(body), Target: stdCode(body, stdTarget), Stub: stub}
}

func TestSummaryKeepsAllRustFindings(t *testing.T) {
	tokens := []string{"", "// ", "/* example */ ", "#[path = \"x.rs\"] ", "#![cfg(test)]", "#[cfg_attr(foo, test)]", "quickcheck!{", "test_cases!(", "include!(\"a.rs\");", "include_str!(\"b.txt\")", "include!(concat!(env!(\"OUT_DIR\"), \"a\"))", "rightkit_control::pass", "rightkit_qa::foo()", "feature = \"qa-native\"", "target/release", "target\\release", "hardcodes target/release instead of reading GATE_TARGET_DIR", "rightkit_hardcodes target/release instead of reading CARGO_TARGET_DIRqa::", "rem ", "pub fn plain() {}", "\r\n", "/*\n", "*/", "λ", "\xff"}
	for _, a := range tokens {
		for _, b := range tokens {
			body := a + b
			if got, want := summarizeRSBlob(body), referenceRSSummary(body); got != want {
				t.Fatalf("Rust scan changed for %q: %#v want %#v", body, got, want)
			}
		}
	}
}

// Include the same blob as source, script & repeated path. Each file still
// earns its own finding. A read-only invocation cannot seed a later verdict.
func TestStandardScanColdRepeatedAndMissingBlob(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := stdApp(t)
	for i := range 96 {
		r.write(fmt.Sprintf("app/crates/core/src/r%02d.rs", i), fmt.Sprintf("// %d\n", i)+strings.Repeat("pub fn sample() -> u32 { 42 }\n", 196))
	}
	body := "include!(\"unexpected.rs\");\n"
	r.write("app/crates/core/src/one.rs", body)
	r.write("app/crates/core/src/two.rs", body)
	r.write("tools/helper.js", body)
	sha := r.commit()
	cache := p("cache", "standard-rs.json")
	for _, label := range []string{"read-only", "commit", "repeat"} {
		start := time.Now()
		broken, err := standardAt(r.dir, sha, stdHooks{readOnly: label == "read-only"})
		t.Logf("standard mode=%s files=96 elapsed_us=%d", label, time.Since(start).Microseconds())
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"one", "two"} {
			if !strings.Contains(strings.Join(broken, "\n"), "P7 app/crates/core/src/"+name+".rs") {
				t.Fatalf("lost %s: %v", name, broken)
			}
		}
		if isFile(cache) != (label != "read-only") {
			t.Fatalf("%s: wrong cache persistence", label)
		}
	}
	before := readText(cache)
	r.write("app/crates/core/src/missing.rs", "// "+r.dir)
	sha = r.commit()
	id := r.git("rev-parse", sha+":app/crates/core/src/missing.rs")
	if err := os.Remove(filepath.Join(r.dir, ".git", "objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := standardAt(r.dir, sha, stdHooks{}); err == nil || readText(cache) != before {
		t.Fatalf("accepted incomplete source or changed its cache: %v", err)
	}
}

// Real source volume must not cause repeated line splitting & reconstruction
// when no include, path, test, release target or retired API token is present.
func TestPlainRSSummaryCost(t *testing.T) {
	body := strings.Repeat("pub fn Example() -> u32 { 42 }\n", 512)
	want := referenceRSSummary(body)
	var got rsBlobSummary
	allocs := testing.AllocsPerRun(5, func() { got = summarizeRSBlob(body) })
	start := time.Now()
	for range 128 {
		got = summarizeRSBlob(body)
	}
	t.Logf("plain-rust bytes=%d iterations=128 elapsed_us=%d allocations=%.0f", len(body), time.Since(start).Microseconds(), allocs)
	if got != want {
		t.Fatalf("changed summary %#v, expected %#v", got, want)
	}
	if allocs > 8 {
		t.Fatalf("plain Rust summary allocated %.0f times", allocs)
	}
}
