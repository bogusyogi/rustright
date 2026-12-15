package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// OD-03: a repository with no gate.json and no .gate.toml is planned from its Cargo.toml and Cargo.lock alone, by
// the same internal/discover the real gate-standard uses, so the gate and its standard cannot disagree on the plan.

func discoverJobs(reply map[string]any) int {
	jobs, _ := reply["jobs"].([]any)
	return len(jobs)
}

func discoverPinRealStandard(b *envBox, standard string) {
	b.t.Helper()
	raw, err := os.ReadFile(standard)
	if err != nil {
		b.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin, _ := json.Marshal(map[string]any{"cmd": []string{standard}, "sha256": []string{hex.EncodeToString(sum[:])}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func TestDiscoverNativeManifestsNeedNeitherGateJSONNorGateTOML(t *testing.T) {
	requireCargo(t)
	standard := ssotReplayBStandardBinary(t)
	b := newBox(t)
	discoverPinRealStandard(b, standard)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn two_is_two() {\n        assert_eq!(super::two(), 2);\n    }\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 1);\n}\n")
	b.write("docs/readme.md", "docs\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("a Rust workspace with no step list")

	// 1. The real standard admits it and nothing compiles: the plan came from the manifests alone.
	code, reply := b.ciJSON("preflight")
	if code != 0 || reply["final"] != "pass" || reply["steps_from"] != "commit: native-manifests" || discoverJobs(reply) != 0 {
		t.Fatalf("preflight from native manifests: %d %v", code, reply)
	}

	// 2. The build compiles both crates and runs their tests.
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" || discoverJobs(reply) == 0 {
		t.Fatalf("first build from native manifests: %d %v", code, reply)
	}

	// 3. The same commit again is answered from the cache.
	if code, reply = b.ciJSON("build"); code != 0 || reply["final"] != "pass" || discoverJobs(reply) != 0 {
		t.Fatalf("warm repeat queued work: %d %v", code, reply)
	}

	// 4. A document nothing compiles reads is not a reason to compile.
	b.write("docs/readme.md", "docs, edited\n")
	b.commit("docs only")
	if code, reply = b.ciJSON("build"); code != 0 || reply["final"] != "pass" || discoverJobs(reply) != 0 {
		t.Fatalf("a docs edit queued work: %d %v", code, reply)
	}

	// 5. A leaf edit compiles the leaf and reuses the crate it uses.
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 42);\n}\n")
	b.commit("leaf edit")
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("leaf edit build: %d %v", code, reply)
	}
	steps := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)
	if cache, _ := steps[0].(map[string]any)["cache"].(map[string]any); cache["compiled"] != 1.0 || cache["reused"] != 1.0 {
		t.Fatalf("leaf edit expected compiled=1 reused=1, got %v", steps[0])
	}

	// 6. A minimal .gate.toml adds to the discovery and replaces none of it.
	b.write(".gate.toml", "env = [\"GATE_E2E_FLAVOUR\"]\n\n[[check]]\nid = \"docs\"\ncmd = '"+stepCmd("pass")+"'\nreads = [\"docs\"]\n")
	b.commit("repository exceptions")
	code, reply = b.ciJSON("preflight")
	if code != 0 || reply["final"] != "pass" || reply["steps_from"] != "commit: .gate.toml" || discoverJobs(reply) != 0 {
		t.Fatalf("preflight with a .gate.toml: %d %v", code, reply)
	}
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("build with a .gate.toml: %d %v", code, fmt.Sprint(reply))
	}
}
