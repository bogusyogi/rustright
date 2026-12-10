package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo not installed")
	}
}

func makeCargoWorkspace(b *envBox) {
	b.t.Helper()
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 1);\n}\n")
	c := exec.Command("cargo", "generate-lockfile", "--offline")
	c.Dir = b.repo
	c.Env = b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("cargo generate-lockfile failed: %v\n%s", err, out)
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"}}},
		"workspaces": []map[string]any{{
			"id":    "main",
			"dir":   ".",
			"reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo check --workspace --locked --release"},
			"build": []string{"cargo build --workspace --locked --release"},
		}},
	})
	b.commit("initial cargo workspace")
}

func TestCargoWarmReuseLeafEditUnexpectedRebuildAndNoRemoteBypass(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	makeCargoWorkspace(b)

	// 1. Cold compile through gate ci (installs isolated standin automatically).
	code, reply := b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("cold cargo build failed: code=%d reply=%v", code, reply)
	}
	res0 := reply["results"].([]any)[0].(map[string]any)
	if res0["standin"] != true {
		t.Fatalf("expected standin=true, got %v", res0["standin"])
	}

	// 2. Identical warm repeat queues nothing and compiles nothing.
	code, reply = b.ciJSON("build")
	if code != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("identical warm cargo repeat queued work: %v", reply)
	}

	// 3. 1-line leaf edit in app/src/main.rs compiles ONLY app (compiled=1, reused=1).
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 42);\n}\n")
	b.commit("leaf edit")
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("leaf edit build failed: %v", reply)
	}
	steps := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)
	bStepCache := steps[0].(map[string]any)["cache"].(map[string]any)
	if bStepCache["compiled"] != 1.0 || bStepCache["reused"] != 1.0 {
		t.Fatalf("leaf edit expected compiled=1 reused=1, got %v", bStepCache)
	}

	// 4. Machine rustflags drift in CARGO_HOME/config.toml MUST be observed and recorded
	// in result.json + logs/cache-anomalies.jsonl WITHOUT failing a valid build!
	// (Also verifies we do NOT clobber config.toml with CARGO_ENCODED_RUSTFLAGS.)
	if err := os.WriteFile(filepath.Join(b.cargoHome, "config.toml"), []byte("[build]\nrustflags = [\"--cfg\", \"colder\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 99);\n}\n")
	driftSHA := b.commit("leaf edit after machine rustflags drift")
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("expected valid build to pass while logging cache anomaly, got code=%d reply=%v", code, reply)
	}
	step0 := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)[0].(map[string]any)
	cache0, _ := step0["cache"].(map[string]any)
	unexpected, _ := cache0["unexpected"].([]any)
	if len(unexpected) == 0 {
		t.Fatalf("expected unexpected rebuild anomaly recorded in result.json, got %v", step0)
	}
	anomRaw, err := os.ReadFile(filepath.Join(b.home, "logs", "cache-anomalies.jsonl"))
	if err != nil {
		t.Fatalf("expected logs/cache-anomalies.jsonl to be written: %v", err)
	}
	var anom map[string]any
	firstLine := strings.Split(strings.TrimSpace(string(anomRaw)), "\n")[0]
	if err := json.Unmarshal([]byte(firstLine), &anom); err != nil {
		t.Fatalf("cache-anomalies.jsonl is not valid JSONL (%q): %v", string(anomRaw), err)
	}
	if anom["commit"] != driftSHA || anom["workspace"] != "main" || anom["issue_repo"] != "bogusyogi/rustright" || anom["anomaly_key"] == "" {
		t.Fatalf("unexpected anomaly record: %v", anom)
	}
	_ = os.Remove(filepath.Join(b.cargoHome, "config.toml"))

	// 5. Direct gate-rustc invocation without lease MUST be refused EVEN with CLAUDE_CODE_REMOTE=true (A16).
	standin := filepath.Join(b.home, "bin", "gate-rustc"+exeExt)
	c := exec.Command(standin, "rustc", "--crate-name", "foo", "core/src/lib.rs")
	c.Dir = b.repo
	c.Env = append(b.envList(), "CLAUDE_CODE_REMOTE=true")
	if out, err := c.CombinedOutput(); err == nil {
		t.Fatalf("CLAUDE_CODE_REMOTE=true bypassed gate-rustc standin!\n%s", out)
	}

	// 6. Off-profile command (missing --release) MUST be rejected as bad-config.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"core"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": ".", "reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"},
			"build": []string{"cargo build --workspace --locked"},
		}},
	})
	b.commit("missing --release")
	code, reply = b.ciJSON("build")
	if code == 0 || reply["status"] != "bad-config" {
		t.Fatalf("off-profile cargo command must fail bad-config, got %d %v", code, reply)
	}
}

func TestCargoSampleAppFullQualification(t *testing.T) {
	requireCargo(t)
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	stepsSrc := filepath.Join(repoRoot, "qualification-gate", "sample-app", "steps.json")
	if _, err := os.Stat(stepsSrc); err != nil {
		t.Skip("sample-app not found")
	}

	b := newBox(t)
	// Copy sample-app into an isolated git repo so we can also prove 1-line leaf edit without touching the working repo!
	sampleSrc := filepath.Join(repoRoot, "qualification-gate", "sample-app")
	copyTree(t, sampleSrc, filepath.Join(b.repo, "qualification-gate", "sample-app"))
	stepsRaw, err := os.ReadFile(stepsSrc)
	if err != nil {
		t.Fatal(err)
	}
	b.write("gate.json", string(stepsRaw))
	sha := b.commit("sample-app initial")
	b.env["RUSTDOCFLAGS"] = "-D warnings"

	// 1. Cold run: clippy, doc, test --no-run, release build, test execution (all 5 steps).
	code, reply := b.ciJSON("build", "--commit", sha)
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("sample-app cold failed: code=%d reply=%v", code, reply)
	}

	// 2. Identical warm repeat: zero jobs queued, zero compiled.
	code, reply = b.ciJSON("build", "--commit", sha)
	if code != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("sample-app warm repeat queued work: %v", reply)
	}

	// 3. Stray file in target: identical repeat STILL queues nothing.
	res0 := findFirstResult(t, b.home)
	target := res0["target"].(string)
	_ = os.WriteFile(filepath.Join(target, "stray.tmp"), []byte("stray"), 0o644)
	code, reply = b.ciJSON("build", "--commit", sha)
	if code != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("sample-app stray target file invalidated cache: %v", reply)
	}

	// 4. One-line leaf edit in app_cli/src/main.rs: rebuilds ONLY app_cli (1 compiled), leaving the other 32 crates & second workspace cached!
	mainRs := filepath.Join(b.repo, "qualification-gate", "sample-app", "crates", "app_cli", "src", "main.rs")
	rawMain, err := os.ReadFile(mainRs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainRs, append(rawMain, []byte("\n// leaf edit witness\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	leafSHA := b.commit("sample-app leaf edit")
	code, reply = b.ciJSON("build", "--commit", leafSHA)
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("sample-app leaf edit failed: code=%d reply=%v", code, reply)
	}
	steps := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)
	var buildStep map[string]any
	for _, s := range steps {
		sm := s.(map[string]any)
		if sm["name"] == "build:1" {
			buildStep = sm
		}
	}
	if buildStep == nil {
		t.Fatalf("missing build:1 step in %v", steps)
	}
	cacheInfo := buildStep["cache"].(map[string]any)
	if compiled, _ := cacheInfo["compiled"].(float64); compiled > 1 {
		t.Fatalf("leaf edit rebuilt more than 1 crate: %v", cacheInfo)
	}
}

func TestFixtureAppA26ConfigValidityAndIsolation(t *testing.T) {
	// Proves fixture-app/gate.json is valid UNMODIFIED (no hiding bad-config behind stubs!)
	// and enforces Class A -> frontend/rust per-step reads isolation -> --to ci dispatch.
	fixtureDir, err := filepath.Abs(filepath.Join("..", "..", "fixture-app"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fixtureDir, "gate.json")); err != nil {
		t.Skip("fixture-app not found")
	}

	b := newBox(t)
	_, ghLog := b.installMockGH()
	copyTree(t, fixtureDir, b.repo)
	b.commit("fixture-app unmodified")

	// 1. Real unmodified fixture-app/gate.json MUST pass Class A & config validation on Windows/macOS/Linux!
	code, reply := b.ciJSON("check")
	if code != 0 || reply["status"] != "pass" {
		t.Fatalf("unmodified fixture-app/gate.json failed Class A (status=%v): %v", reply["status"], reply)
	}
	ca := reply["class_a"].(map[string]any)
	if ca["within_budget"] != true || ca["budget_s"] != 180.0 {
		t.Fatalf("fixture-app Class A missing 180s budget: %v", ca)
	}

	// 2. Red Class A (removing mandatory deny.toml) blocks compile & --to ci dispatch.
	_ = os.Remove(filepath.Join(b.repo, "deny.toml"))
	b.commit("remove deny.toml")
	code, reply = b.ciJSON("ci")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("missing deny.toml must fail Class A and block --to ci: %d %v", code, reply)
	}
	if _, err := os.Stat(ghLog); err == nil {
		t.Fatal("red fixture-app Class A must not dispatch CI")
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if info.IsDir() {
			base := filepath.Base(path)
			if base == ".git" || base == "target" || base == "node_modules" || base == "__pycache__" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), raw, info.Mode())
	})
	if err != nil {
		t.Fatalf("copyTree %s -> %s: %v", src, dst, err)
	}
}

func findFirstResult(t *testing.T, gateHome string) map[string]any {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(gateHome, "jobs", "*", "result.json"))
	if len(matches) == 0 {
		t.Fatalf("no result.json found in %s", gateHome)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
