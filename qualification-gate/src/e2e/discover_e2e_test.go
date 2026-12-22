package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// OD-03: a repository with no gate.json and no .gate.toml is planned from its Cargo.toml and Cargo.lock alone, by
// the same internal/discover the real gate-standard uses, so the gate and its standard cannot disagree on the plan.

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
	standard := standardProgram(t, t.TempDir())
	b := newBox(t)
	discoverPinRealStandard(b, standard)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("core/Cargo.toml", "[package]\nname = \"gate_toy_core\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn two_is_two() {\n        assert_eq!(super::two(), 2);\n    }\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"gate_toy_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ngate_toy_core = { path = \"../core\" }\n")
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", gate_toy_core::two() + 1);\n}\n")
	b.write("docs/readme.md", "docs\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("a Rust workspace with no step list")

	// 1. The real standard admits it and nothing compiles: the plan came from the manifests alone.
	code, doc := gateJSON(t, b, "preflight", "--json")
	sha := b.git("rev-parse", "HEAD")
	if code != 0 || doc["status"] != "pass" || readResult(t, stageDir(t, b, sha), "snapshot")["steps_from"] != "native" {
		t.Fatalf("preflight from native manifests: %d %v", code, doc)
	}

	// 2. The build compiles both crates and runs their tests; the same commit again compiles nothing.
	if code, doc = gateJSON(t, b, "build", "--workspace", "gate_toy_app", "--workspace", "gate_toy_core", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("first build from native manifests: %d %v", code, doc)
	}
	dir := stageDir(t, b, sha)
	if code, doc = gateJSON(t, b, "build", "--workspace", "gate_toy_app", "--workspace", "gate_toy_core", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("the warm repeat: %d %v", code, doc)
	}
	ran := func(dir, id string) (steps []any) {
		for _, step := range readResult(t, dir, "build")["workspaces"].(map[string]any)[id].(map[string]any)["steps"].([]any) {
			if step.(map[string]any)["seconds"] != nil {
				steps = append(steps, step)
			}
		}
		return steps
	}
	for _, id := range []string{"gate_toy_app", "gate_toy_core"} {
		if steps := ran(dir, id); len(steps) != 0 {
			t.Fatalf("the warm repeat ran %v", steps)
		}
	}

	// 3. A document nothing compiles reads is not a reason to compile: the new commit's build is the same work.
	b.write("docs/readme.md", "docs, edited\n")
	b.commit("docs only")
	if code, doc = gateJSON(t, b, "build", "--workspace", "gate_toy_app", "--workspace", "gate_toy_core", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("a docs edit: %d %v", code, doc)
	}

	// 4. A leaf edit builds.
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", gate_toy_core::two() + 42);\n}\n")
	leaf := b.commit("leaf edit")
	if code, doc = gateJSON(t, b, "build", "--workspace", "gate_toy_app", "--workspace", "gate_toy_core", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("leaf edit build: %d %v", code, doc)
	}
	// Each crate is its own workspace: an edit to app builds and tests app alone; gate_toy_core's steps are all reused.
	if steps := ran(stageDir(t, b, leaf), "gate_toy_core"); len(steps) != 0 {
		t.Fatalf("an edit to app ran gate_toy_core's steps: %v", steps)
	}
	if steps := ran(stageDir(t, b, leaf), "gate_toy_app"); len(steps) == 0 {
		t.Fatal("an edit to app ran none of app's steps")
	}

	// 5. A minimal .gate.toml adds to the discovery and replaces none of it.
	b.write(".gate.toml", "env = [\"GATE_E2E_FLAVOUR\"]\n\n[[check]]\nid = \"docs\"\ncmd = '"+stepCmd("pass")+"'\nreads = [\"docs\"]\n")
	sha = b.commit("repository exceptions")
	if code, doc = gateJSON(t, b, "preflight", "--json"); code != 0 || doc["status"] != "pass" || readResult(t, stageDir(t, b, sha), "snapshot")["steps_from"] != ".gate.toml" {
		t.Fatalf("preflight with a .gate.toml: %d %v", code, doc)
	}
	if code, doc = gateJSON(t, b, "build", "--workspace", "gate_toy_app", "--workspace", "gate_toy_core", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("build with a .gate.toml: %d %v", code, doc)
	}
}

// L296: a preflight, like a build, is asked for by name, and checks the crates named and no others.
func TestPreflightChecksOnlyTheCratesNamed(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"one\", \"two\", \"three\"]\n"+ssotProfile)
	for _, name := range []string{"one", "two", "three"} {
		b.write(name+"/Cargo.toml", ssotCrateC("named_"+name))
		b.write(name+"/src/lib.rs", "pub fn f() -> u32 {\n    1\n}\n")
	}
	b.write("three/src/lib.rs", "pub fn f( ) -> u32 { 1 }\n") // its format is wrong, and nobody asks about it
	b.write(".gitignore", "target/\nnode_modules/\n")
	b.write("npm.lock", "a\n")
	b.write(".gate.toml", "setup = [{ cmd = "+tomlString(stepCmd("append", b.ledger, "setup"))+", reads = [\"npm.lock\"] }]\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("three crates")
	if code, _, errOut := b.gateOnce(b.repo, "preflight"); code != 2 || !strings.Contains(errOut, "name each workspace with --workspace ID") || !strings.Contains(errOut, "named_two") {
		t.Fatalf("a preflight that names nothing: %d %s", code, errOut)
	}
	formats := func(doc map[string]any) (ran, cached []string) {
		for id, row := range checkRows(doc) {
			if strings.HasPrefix(id, "fmt-") {
				if row["cached"] == true {
					cached = append(cached, id)
				} else {
					ran = append(ran, id)
				}
			}
		}
		slices.Sort(ran)
		slices.Sort(cached)
		return ran, cached
	}
	code, doc := gateJSON(t, b, "preflight", "--workspace", "named_one", "--json")
	if ran, cached := formats(doc); code != 0 || !slices.Equal(ran, []string{"fmt-named_one"}) || cached != nil {
		t.Fatalf("one crate named: %d ran %v cached %v", code, ran, cached)
	}
	b.write("npm.lock", "b\n")
	b.commit("an npm lockfile no crate reads")
	code, doc = gateJSON(t, b, "preflight", "--workspace", "named_one", "--workspace", "named_two", "--json")
	if ran, cached := formats(doc); code != 0 || !slices.Equal(ran, []string{"fmt-named_two"}) || !slices.Equal(cached, []string{"fmt-named_one"}) {
		t.Fatalf("a crate's stored pass after the npm lockfile changed: %d ran %v cached %v", code, ran, cached)
	}
	if code, doc := gateJSON(t, b, "stored", "--to", "preflight"); code != 0 || doc["class_a"] != "pass" {
		t.Fatalf("the stored pass of the crates named: %d %v", code, doc)
	}
	if code, doc := gateJSON(t, b, "preflight", "--workspace", "named_three", "--json"); code != 1 {
		t.Fatalf("the crate whose format is wrong, named: %d %v", code, doc)
	}
	if code, doc := gateJSON(t, b, "stored", "--to", "preflight"); code == 0 {
		t.Fatalf("a commit asked about a crate that fails is stored as a pass: %v", doc)
	}
}
