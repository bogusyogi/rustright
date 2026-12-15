package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

func TestCargoWarmReuseLeafEditMachineFlagsAndNoRemoteBypass(t *testing.T) {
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

	// 4. Machine rustflags in CARGO_HOME/config.toml are in every step's key (G5, 11 December: the Dell's new
	// linker kept old results). A change there runs the step again, compiles both crates, and is no anomaly;
	// the same configuration again queues nothing. The file is not rewritten by the gate.
	flags := "[build]\nrustflags = [\"--cfg\", \"colder\"]\n"
	if err := os.WriteFile(filepath.Join(b.cargoHome, "config.toml"), []byte(flags), 0o644); err != nil {
		t.Fatal(err)
	}
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" || len(reply["jobs"].([]any)) == 0 {
		t.Fatalf("after the machine's rustflags changed: code=%d reply=%v", code, reply)
	}
	step0 := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)[0].(map[string]any)
	cache0, _ := step0["cache"].(map[string]any)
	if unexpected, _ := cache0["unexpected"].([]any); cache0["compiled"] != 2.0 || len(unexpected) != 0 {
		t.Fatalf("after the machine's rustflags changed, the step: %v", step0)
	}
	if code, reply = b.ciJSON("build"); code != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the same machine configuration again queued work: %v", reply)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.cargoHome, "config.toml")); string(raw) != flags {
		t.Fatalf("the gate rewrote the machine's Cargo configuration: %q", raw)
	}
	_ = os.Remove(filepath.Join(b.cargoHome, "config.toml"))

	// 5. Direct gate-rustc invocation without lease MUST be refused EVEN with CLAUDE_CODE_REMOTE=true (A16).
	standin := filepath.Join(b.home, "bin", "gate-rustc"+exeExt)
	c := exec.Command(standin, "rustc", "--crate-name", "foo", "core/src/lib.rs")
	c.Dir = b.repo
	c.Env = append(b.envList(), "CLAUDE_CODE_REMOTE=true")
	if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "compiling Rust is only allowed inside the gate") {
		t.Fatalf("expected compiler admission refusal under CLAUDE_CODE_REMOTE=true, got %v\n%s", err, out)
	}

	// 6. Off-profile command (missing --release) MUST be rejected as bad-config.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"core"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": ".", "reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo check --workspace --locked --release"},
			"build": []string{"cargo build --workspace --locked"},
		}},
	})
	b.commit("missing --release")
	code, reply = b.ciJSON("build")
	if code == 0 || reply["status"] != "bad-config" || !strings.Contains(fmt.Sprint(reply["problems"]), "only the release profile is built: add --release") {
		t.Fatalf("off-profile cargo command must fail bad-config, got %d %v", code, reply)
	}

	// Reuse this workspace and Cargo home for the lock check. The lock check compiles no Rust.
	checkStaleCargoLock(t, b)
}

func checkStaleCargoLock(t *testing.T, b *envBox) {
	t.Helper()
	// Native qualification already built the standard from this commit. Standalone runs
	// build the same standard in the isolated box, with no network or external modules.
	standard := filepath.Join(b.tmp, "gate-standard"+exeExt)
	hosted := filepath.Join(os.Getenv("RUNNER_TEMP"), "gate-standard"+exeExt)
	if os.Getenv("GITHUB_ACTIONS") == "true" && filepath.IsAbs(hosted) && exists(hosted) {
		standard = hosted
	} else {
		c := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", standard, "../standard")
		c.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build gate-standard: %v\n%s", err, out)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	pin, err := json.Marshal(map[string]any{"cmd": []string{standard}, "sha256": []string{fmt.Sprintf("%x", sha256.Sum256(read(standard)))}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o600); err != nil {
		t.Fatal(err)
	}
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	// Fail offline before the gate can ask rustup to install a missing pinned toolchain.
	cargoIn(b, b.repo, "--version")
	reads := []string{"Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "core", "app"}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "cargo-lock", "cmd": "cargo metadata --locked --offline --format-version 1", "reads": reads}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": ".", "reads": reads,
			"b":     []string{"cargo clippy --workspace --release --locked", "cargo test --workspace --no-run --release --locked"},
			"tests": []string{},
		}},
	})
	lock := filepath.Join(b.repo, "Cargo.lock")
	check := func(msg string, stale bool) {
		t.Helper()
		sha := b.commit(msg)
		before := read(lock)
		code, reply := b.ciJSON("check")
		if reply["commit"] != sha || reply["class_a"] == nil {
			t.Fatalf("%s: no Class A verdict for %s: %d %v", msg, sha, code, reply)
		}
		rows, _ := classA(reply)
		if len(rows) != 1 || rows[0]["id"] != "cargo-lock" {
			t.Fatalf("%s: missing lock check: %v", msg, reply)
		}
		row := rows[0]
		if stale {
			tail, _ := row["tail"].(string)
			_, diagnostic, _ := strings.Cut(tail, "error:")
			if code != 1 || reply["status"] != "class-a-failed" || reply["final"] != "fail" ||
				row["status"] != "fail" || row["exit"] != 101.0 ||
				!strings.Contains(diagnostic, "--locked") || !strings.Contains(diagnostic, "update") || !strings.Contains(diagnostic, "Cargo.lock") {
				t.Fatalf("expected Cargo's locked update refusal, got %d %v", code, reply)
			}
		} else if code != 0 || reply["status"] != "pass" || reply["final"] != "pass" || row["status"] != "pass" {
			t.Fatalf("%s: expected a fresh metadata pass: %d %v", msg, code, reply)
		}
		copies, err := filepath.Glob(filepath.Join(b.home, "builds", "*", "check-src", "Cargo.lock"))
		if err != nil || len(copies) != 1 || !bytes.Equal(before, read(copies[0])) || !bytes.Equal(before, read(lock)) || row["edited"] != nil {
			t.Fatalf("%s: the check changed tracked files: %v", msg, row)
		}
	}
	check("valid locked workspace", false)
	// Only a member changes. Reusing the previous answer or passing --no-deps would hide this.
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.2.0\"\nedition = \"2021\"\n")
	check("stale lock after member version change", true)
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	check("refreshed lock for the same members", false)
}

func TestFixtureAppA26ConfigValidityAndIsolation(t *testing.T) {
	// Proves fixture-app/gate.json is valid UNMODIFIED (no hiding bad-config behind stubs!)
	// and enforces Class A -> frontend/rust per-step reads isolation -> --to ci dispatch.
	fixtureDir, err := filepath.Abs(filepath.Join("..", "..", "fixture-app"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fixtureDir, "gate.json")); err != nil {
		t.Fatalf("required fixture-app is unavailable: %v", err)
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

	// 2. Red Class A (removing mandatory deny.toml) fails the request. (The fixture names no CI workflow, so
	// `--to ci` is refused before Class A since 11 December, G6; and a runner without pnpm is refused a compile
	// before Class A, G3. Each is held by its own test.)
	_ = os.Remove(filepath.Join(b.repo, "deny.toml"))
	b.commit("remove deny.toml")
	code, reply = b.ciJSON("check")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("missing deny.toml must fail Class A: %d %v", code, reply)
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
