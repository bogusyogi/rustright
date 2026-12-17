package e2e_test

import (
	"os"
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

func stepLog(t *testing.T, result map[string]any, name string) string {
	t.Helper()
	for _, s := range result["steps"].([]any) {
		if step := s.(map[string]any); step["name"] == name {
			data, _ := os.ReadFile(step["log"].(string))
			return string(data)
		}
	}
	t.Fatalf("no step %s in %v", name, result["steps"])
	return ""
}

// The tests run from the executables the build stage kept, so the test stage needs no cargo and no compiler: the
// crate's own tests fail if either can be run, and its doctests run in the build stage.
func TestStage3RunsNoCargo(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	stage3Repo(b, "assert_eq!(stage3::one(), 1);")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "app")
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the build and the tests: %d %v", code, results[0])
	}
	build, tests := stepLog(t, results[0], "b:1"), stepLog(t, results[0], "test:1")
	if !strings.Contains(build, "Doc-tests") && !strings.Contains(build, "doc-tests") {
		t.Fatalf("the doctests did not run in the build stage:\n%s", build)
	}
	if strings.Contains(build, `"reason"`) || strings.Contains(build, "compiler-artifact") {
		t.Fatalf("Cargo's JSON is in the log, not what a person reads:\n%s", build)
	}
	for _, want := range []string{"2 test executable(s) from the build", "the_unit_test_sees_its_package", "the_tests_have_no_cargo"} {
		if !strings.Contains(tests, want) {
			t.Fatalf("the test stage's log lacks %q:\n%s", want, tests)
		}
	}
	if strings.Contains(tests, "Compiling") || strings.Contains(tests, "Running unittests") {
		t.Fatalf("the test stage ran Cargo:\n%s", tests)
	}
}

// A doctest that fails fails the build step, inside the compile lane, and no test runs.
func TestStage3AFailingDoctestFailsTheBuildStep(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	stage3Repo(b, "assert_eq!(stage3::one(), 2);")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "app")
	code, results := b.waitJobs(reply)
	if code != 1 || results[0]["status"] != "fail" {
		t.Fatalf("a failing doctest: %d %v", code, results[0])
	}
	steps := results[0]["steps"].([]any)
	if first := steps[0].(map[string]any); first["name"] != "b:1" || first["status"] != "fail" || !strings.Contains(first["tail"].(string), "doctests failed") {
		t.Fatalf("the build step: %v", steps[0])
	}
	if last := steps[len(steps)-1].(map[string]any); last["name"] == "test:1" && last["status"] != "not-run" {
		t.Fatalf("tests ran after a failing doctest: %v", last)
	}
}
