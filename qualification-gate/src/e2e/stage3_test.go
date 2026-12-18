package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stage3Repo is a crate whose tests check where and how Stage 3 runs them: with the package folder as the working
// directory, Cargo's variables set, and no cargo to be had.
func stage3Repo(b *envBox, doctest string) {
	b.t.Helper()
	b.write("Cargo.toml", "[package]\nname = \"stage3\"\nversion = \"0.3.1\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "/// ```\n/// "+doctest+"\n/// ```\npub fn one() -> u32 {\n    1\n}\n\n"+
		"#[cfg(test)]\nmod tests {\n    #[test]\n    fn the_unit_test_sees_its_package() {\n"+
		"        assert_eq!(env!(\"CARGO_PKG_VERSION\"), \"0.3.1\");\n"+
		"        assert_eq!(std::env::var(\"CARGO_PKG_NAME\").unwrap(), \"stage3\");\n"+
		"        let dir = std::env::var(\"CARGO_MANIFEST_DIR\").unwrap();\n"+
		"        assert_eq!(std::fs::canonicalize(&dir).unwrap(), std::fs::canonicalize(std::env::current_dir().unwrap()).unwrap());\n"+
		"        assert!(std::path::Path::new(&dir).join(\"Cargo.toml\").exists());\n    }\n}\n")
	b.write("tests/stage3.rs", "#[test]\nfn the_tests_have_no_cargo() {\n"+
		"    assert!(!std::process::Command::new(\"cargo\").arg(\"--version\").output().map(|o| o.status.success()).unwrap_or(false));\n"+
		"    assert!(!std::process::Command::new(\"rustc\").arg(\"-vV\").output().map(|o| o.status.success()).unwrap_or(false));\n"+
		"    assert_eq!(stage3::one(), 1);\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "app", "dir": ".", "reads": []string{"src", "tests", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo test --workspace --locked --release --offline --no-run"},
			"tests": []string{"cargo test --workspace --locked --release --offline --lib --bins --tests"},
		}},
	})
	b.commit("stage 3 crate")
}

// The tests run from the executables the build stage kept, so the test stage needs no cargo and no compiler: the
// crate's own tests fail if either can be run, and its doctests run in the build stage.
func TestStage3RunsNoCargo(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	stage3Repo(b, "assert_eq!(stage3::one(), 1);")
	code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Fatalf("the build and the tests: %d %v", code, doc)
	}
	rows := readResult(t, stageDir(t, b, b.git("rev-parse", "HEAD")), "test")["outcomes"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["name"] != "test:1" || rows[0].(map[string]any)["status"] != "pass" {
		t.Fatalf("the test outcomes: %v", rows)
	}
}

// A doctest that fails fails the build step, and no test runs.
func TestStage3AFailingDoctestFailsTheBuildStep(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	stage3Repo(b, "assert_eq!(stage3::one(), 2);")
	code, out, _ := b.gate("build", "--workspace", "app")
	if code != 1 || !strings.Contains(out, "fail     b:1") || !strings.Contains(out, "doctest failed") || !strings.Contains(out, "not-run  test:1") {
		t.Fatalf("a failing doctest: %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(stageDir(t, b, b.git("rev-parse", "HEAD")), "test.json")); err != nil {
		t.Fatalf("test.json: %v", err)
	}
}
