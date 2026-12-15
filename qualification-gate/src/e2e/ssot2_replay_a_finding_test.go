//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Tests of failures the engine still has (FINDINGS): each is the faithful test of its row and fails today.

// ssot2ReplayATagsBuildScript is core's build script: it names the repository's literal refs/tags by path,
// as build scripts that watch tag refs do (isolating refs/tags from .git/HEAD, which moves on every commit; A2).
const ssot2ReplayATagsBuildScript = "fn main() {\n    println!(\"cargo:rerun-if-changed=../.git/refs/tags\");\n}\n"

// L121 (first half): the gate's copy has the Git layout a build script that names .git/HEAD and .git/refs/tags by
// path expects, so real Cargo reruns that script when the commit or the tags change, and not on a build of the same
// refs: the tests step that follows the build compiles nothing, and an edit to app alone compiles app alone.
func TestL121ABuildScriptNamingDotGitRefsTagsByPathRunsAgainOnlyWhenTheRefsChange(t *testing.T) {
	s := newStandinBox(t)
	s.write("core/build.rs", ssot2ReplayATagsBuildScript)
	s.ws()["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	if hasRustfmt(s.envBox) {
		cargoIn(s.envBox, s.repo, "fmt", "--all")
	}
	s.recommit("a build script naming HEAD and refs/tags")
	s.startServices()
	first := s.build(t) // fails today: the build script runs again in the test lane, where compiling is refused
	if cacheOf(t, first, "b:1")["compiled"].(float64) != 2 {
		t.Fatalf("the first build did not compile core and app: %v", cacheOf(t, first, "b:1"))
	}
	src, _ := os.ReadFile(filepath.Join(s.repo, "app", "src", "main.rs"))
	s.write("app/src/main.rs", string(src)+"// an edit to app alone\n")
	s.commit("app alone")
	second := cacheOf(t, s.build(t), "b:1")
	if second["compiled"].(float64) != 1 || second["reused"].(float64) != 1 {
		t.Fatalf("an edit to app alone: %v", second)
	}
	s.nothingNoted(t)
}

// ssot2ReplayATagStamp is core's build script for the second half: it stamps the tag git describes into the crate
// and names HEAD and the packed refs the gate's copy keeps its tags in.
const ssot2ReplayATagStamp = `use std::process::Command;

fn main() {
    println!("cargo:rerun-if-changed=../.git/HEAD");
    println!("cargo:rerun-if-changed=../.git/packed-refs");
    let out = Command::new("git")
        .args(["describe", "--tags", "--always"])
        .output()
        .unwrap();
    println!(
        "cargo:rustc-env=GATE_TAG={}",
        String::from_utf8_lossy(&out.stdout).trim()
    );
}
`

// L121 (second half): a new tag on a commit that did not change is a change of refs: what reads the tags is built
// again, and what does not stays as it was.
func TestL121ANewTagOnAnUnchangedCommitBuildsAgainWhatStampsTheTag(t *testing.T) {
	s := newStandinBox(t)
	s.write("core/build.rs", ssot2ReplayATagStamp)
	s.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\npub fn tag() -> &'static str {\n    env!(\"GATE_TAG\")\n}\n")
	s.write("app/src/main.rs", "fn main() {\n    println!(\"{} {}\", core_lib::two(), core_lib::tag());\n}\n")
	s.ws()["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	if hasRustfmt(s.envBox) {
		cargoIn(s.envBox, s.repo, "fmt", "--all")
	}
	s.recommit("a crate that stamps the tag")
	s.git("tag", "v0.9.0") // a plain clone with a tag has the packed refs a build script names
	s.startServices()
	said := func(result map[string]any) string {
		out, err := exec.Command(filepath.Join(result["target"].(string), "release", "app"+exeExt)).Output()
		if err != nil {
			t.Fatalf("the app did not run: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	first := s.build(t)
	if got := said(first); got != "2 v0.9.0" {
		t.Fatalf("the first build says %q, not the tag it was built at", got)
	}
	s.answeredFromStore(t)
	s.git("tag", "-a", "v1.2.3", "-m", "release")
	code, reply := s.runJSON("build")
	if code != 0 || reply["status"] != "queued" || len(reply["jobs"].([]any)) != 1 {
		t.Fatalf("a new tag on the same commit was answered from what was built before the tag: %d %v", code, reply["status"])
	}
	_, results := s.waitJobs(reply)
	if got := said(results[0]); results[0]["status"] != "pass" || got != "2 v1.2.3" {
		t.Fatalf("after the tag the build says %q: %v", got, results[0]["status"])
	}
	s.answeredFromStore(t)
}
