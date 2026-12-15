//go:build openfailure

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

// L71 with the real gate-standard: the per-crate plans right-release generates (one gate workspace per crate, each
// reading only its own crate and what it uses) must be admitted by the machine's real standard, and the crate they
// share must be compiled once. The good control runs the same repository as one workspace.

// ssotL71PinRealStandard pins the real gate-standard binary (never the test step) as this box's floor.
func ssotL71PinRealStandard(b *envBox, stdBin string) {
	b.t.Helper()
	raw, err := os.ReadFile(stdBin)
	if err != nil {
		b.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin, _ := json.Marshal(map[string]any{"cmd": []string{stdBin}, "sha256": []string{hex.EncodeToString(sum[:])}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o644); err != nil {
		b.t.Fatal(err)
	}
}

// ssotL71Repo writes the three-crate workspace and its lock file on a fresh box that pins the real standard.
func ssotL71Repo(t *testing.T, stdBin string) *envBox {
	t.Helper()
	b := newBox(t)
	ssotL71PinRealStandard(b, stdBin)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\nresolver = \"2\"\n\n[profile.release]\npanic = \"unwind\"\nstrip = \"symbols\"\n")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("crates/core_lib/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("crates/core_lib/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("crates/app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core_lib\" }\n")
	b.write("crates/app/src/main.rs", "fn main() {\n    print!(\"{}\", core_lib::two());\n}\n")
	b.write("crates/pack_b/Cargo.toml", "[package]\nname = \"pack_b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core_lib\" }\n")
	b.write("crates/pack_b/src/lib.rs", "pub fn three() -> u32 {\n    core_lib::two() + 1\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	return b
}

func TestL71PerCratePlansWithRealGateStandardCompileSharedCrateOnce(t *testing.T) {
	ssotCompileNeedsCargo(t)
	stdBin := ssotReplayBStandardBinary(t)
	standardCheck := map[string]any{"id": "standard", "standard": true}

	// Good control: one workspace, the real standard, real Cargo 1.100.1.
	good := ssotL71Repo(t, stdBin)
	good.writeConfig(map[string]any{
		"checks": []any{standardCheck},
		"workspaces": []any{map[string]any{
			"id":    "all",
			"reads": []string{"Cargo.lock", "Cargo.toml", "rust-toolchain.toml", "crates"},
			"b":     []string{"cargo clippy --workspace --all-targets --locked --release -- -D warnings", "cargo test --workspace --locked --release --no-run"},
			"tests": []string{"cargo test --workspace --locked --release --lib --bins --tests"},
		}},
	})
	good.commit("a valid single-workspace plan")
	good.startServices()
	code, reply := good.runJSON("b")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("good control failed: the single-workspace plan was not admitted: %d %v", code, reply)
	}
	code, results := good.waitJobs(reply)
	if code != 0 {
		t.Fatalf("good control failed: %d %v", code, results)
	}
	for _, result := range results {
		if result["status"] != "pass" {
			t.Fatalf("good control failed: %v: %v %v", result["workspace"], result["status"], result["steps"])
		}
	}

	// Defect arm: the three per-crate plans, canonical flags, reads scoped to the crate and what it uses.
	b := ssotL71Repo(t, stdBin)
	base := []string{"Cargo.lock", "Cargo.toml", "rust-toolchain.toml"}
	plan := func(pkg string, uses []string, tests string) map[string]any {
		reads := append(append([]string{}, base...), "crates/"+pkg)
		for _, u := range uses {
			reads = append(reads, "crates/"+u)
		}
		return map[string]any{
			"id":    "crate-" + pkg,
			"reads": reads,
			"b": []string{
				"cargo clippy --release --keep-going -p " + pkg + " --no-deps --all-targets --locked -- -D warnings",
				"cargo test --release -p " + pkg + " --locked --no-run",
			},
			"tests": []string{"cargo test --release -p " + pkg + " --locked --no-fail-fast " + tests},
		}
	}
	b.writeConfig(map[string]any{
		"checks": []any{standardCheck},
		"workspaces": []any{
			plan("app", []string{"core_lib"}, "--bins --tests"),
			plan("core_lib", nil, "--lib --bins --tests"),
			plan("pack_b", []string{"core_lib"}, "--lib --bins --tests"),
		},
	})
	b.commit("per-crate plans as right-release generates them")
	b.startServices()
	code, reply = b.runJSON("b")
	if code != 0 || reply["status"] != "queued" {
		_, said := ssotPreflightBStandardCheck(b, stdBin)
		t.Fatalf("L71 real gate-standard refused valid per-crate plan: %d %v\nstandard check log:\n%s", code, reply, said)
	}
	code, results = b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the per-crate plans: %d %v", code, results)
	}
	by := map[string][]string{}
	for _, result := range results {
		if result["status"] != "pass" {
			t.Fatalf("%v: %v %v", result["workspace"], result["status"], result["steps"])
		}
		var crates []string
		for crate, n := range ssotCompileCompiledByJob(t, result) {
			for i := 0; i < n; i++ {
				crates = append(crates, crate)
			}
		}
		by[fmt.Sprint(result["workspace"])] = crates
	}
	if sorted(by["crate-app"]) != "[app core_lib]" || sorted(by["crate-pack_b"]) != "[pack_b]" || sorted(by["crate-core_lib"]) != "[core_lib]" {
		t.Fatalf("compiled by the per-crate plans of an app (crate-app), a package that uses core_lib (crate-pack_b) and core_lib itself: %v", by)
	}
}
