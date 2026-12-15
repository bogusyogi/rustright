package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Round 2, batch ci. The first round proved, on one machine, that what a hosted cache saves at the paths the gate reports is
// enough for the next runner to reuse compiled units. What it could not do is run on two runners with the real cache service
// between them. These tests are written as runner phases: each phase is what one hosted job does on a runner that has run
// nothing, reading the snapshot the cache service restored into SSOT2_CI_STAGE_IN and leaving the snapshot the service will save
// in SSOT2_CI_STAGE_OUT. With SSOT2_CI_PHASE unset the test runs every phase itself, each on a runner that is a new folder at the
// same path, with a plain folder as the service. The hosted wiring (workflow, jobs, steps) is in the report of the batch.

// ssot2CiBoxAt is newBox with a folder that is the same path on every runner: Cargo keeps the path of a vendored registry in
// what it compiles, so a compiled unit restored under another path is not the same unit. The folder is emptied first.
func ssot2CiBoxAt(t *testing.T, root string) *envBox {
	t.Helper()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	b := &envBox{
		t:         t,
		tmp:       root,
		home:      filepath.Join(root, "home"),
		cargoHome: filepath.Join(root, "cargo-home"),
		repo:      filepath.Join(root, "repo"),
		ledger:    filepath.Join(root, "ledger.jsonl"),
		bin:       gateBin,
		env:       map[string]string{},
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			b.env[k] = v
		}
	}
	if n := runtime.NumCPU(); n > 5 && os.Getenv("GATE_E2E_FULL_BUDGET") == "" {
		b.env["GATE_CORE_SHARE"] = fmt.Sprint(4.01 / float64(n))
	}
	b.env["GATE_UNKNOWN_MEMORY_SHARE"] = "0.02"
	b.env["GATE_DISK_FLOOR_MB"] = "256"
	for _, clear := range []string{"GATE_HOME", "GATE_OWNER_KEY", "GATE_OWNER_ONLY", "GATE_REFUSE_COLD", "GATE_ALLOW_COLD", "GATE_LEASE", "GATE_LANE", "GATE_TOKENS", "GATE_REFUSAL_WITNESS", "GATE_JOBS", "GATE_TARGET_DIR", "RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"} {
		delete(b.env, clear)
	}
	b.env["GATE_HOME"] = b.home
	b.env["LOCALAPPDATA"], b.env["XDG_CACHE_HOME"] = filepath.Join(root, "cache"), filepath.Join(root, "cache")
	if runtime.GOOS == "darwin" {
		if b.env["RUSTUP_HOME"] == "" {
			realHome, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			b.env["RUSTUP_HOME"] = filepath.Join(realHome, ".rustup")
		}
		b.env["HOME"] = filepath.Join(root, "user-home")
		if err := os.MkdirAll(b.env["HOME"], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env["CARGO_HOME"] = b.cargoHome
	b.env["CARGO_NET_OFFLINE"] = "true"
	b.env["GATE_TEST_LEDGER"] = b.ledger
	_ = os.MkdirAll(b.home, 0o755)
	_ = os.MkdirAll(b.cargoHome, 0o755)
	_ = os.MkdirAll(b.repo, 0o755)
	_ = os.WriteFile(b.ledger, nil, 0o644)
	b.pinFloor("pass")
	for _, stage := range []string{"setup", "b", "build", "test", "package"} {
		b.timed(stage, 1)
	}
	b.git("init", "-q")
	b.git("config", "user.email", "e2e@orthic.local")
	b.git("config", "user.name", "E2E")
	b.git("config", "core.autocrlf", "false")
	b.git("config", "commit.gpgsign", "false")
	b.git("config", "tag.gpgsign", "false")
	t.Cleanup(func() {
		b.stopServices()
		b.settle()
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if os.RemoveAll(root) == nil || time.Now().After(deadline) {
				break
			}
		}
	})
	return b
}

// ssot2CiRegistryRepo is registryRepo on a box the caller made: a workspace "one" on the registry crate vend_a, the registry a
// folder beside the repository. The registry crate stands for the dependencies a hosted run would otherwise compile again.
func ssot2CiRegistryRepo(b *envBox) {
	b.t.Helper()
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		b.t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	registry := filepath.ToSlash(filepath.Join(b.tmp, "registry"))
	put := func(crate, rel, text string) {
		path := filepath.Join(registry, crate+"-1.0.0", filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			b.t.Fatal(err)
		}
	}
	put("vend_a", "build.rs", "fn main() {\n    let out = std::path::Path::new(&std::env::var(\"OUT_DIR\").unwrap()).join(\"made.rs\");\n"+
		"    std::fs::write(out, \"pub const MADE: u32 = 1;\\n\").unwrap();\n}\n")
	put("vend_a", "src/lib.rs", "include!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n\npub fn a() -> u32 {\n    MADE\n}\n")
	put("vend_c", "src/lib.rs", "pub fn a() -> u32 {\n    vend_a::a() + 1\n}\n")
	for crate, deps := range map[string]string{"vend_a": "", "vend_c": "\n[dependencies]\nvend_a = \"1\"\n"} {
		put(crate, "Cargo.toml", "[package]\nname = \""+crate+"\"\nversion = \"1.0.0\"\nedition = \"2021\"\n"+deps)
		put(crate, ".cargo-checksum.json", "{\"files\":{}}\n")
	}
	b.write(".cargo/config.toml", "[source.crates-io]\nreplace-with = \"vendored\"\n\n[source.vendored]\ndirectory = \""+registry+"\"\n")
	workspaceOn(b, "one", "vend_a")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": []map[string]any{
		{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"}, "b": []string{"cargo build --locked --offline --release"}}}})
	b.commit("workspace on a registry crate")
}

// ssot2CiEdit is the n-th commit after the first: from the first on the workspace uses a second registry crate, which only a
// runner that has not been given it compiles; the workspace crate is compiled by every runner.
func ssot2CiEdit(b *envBox, n int) {
	b.t.Helper()
	if n == 1 {
		workspaceOn(b, "one", "vend_c")
	}
	b.write("one/src/lib.rs", fmt.Sprintf("pub fn f() -> u32 {\n    vend_c::a() + %d\n}\n", n))
	b.commit(fmt.Sprintf("edit %d", n))
}

// ssot2CiBytes is what is in a snapshot folder, in bytes.
func ssot2CiBytes(dir string) (total int64) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// ssot2CiCopyTree copies a folder as the cache service's archive does, keeping modification times (Go and Cargo decide what is
// fresh by them).
func ssot2CiCopyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return ssotCiWrite(d, target, raw)
	})
	if err != nil {
		t.Fatalf("copying %s to %s: %v", from, to, err)
	}
}

// ssot2CiPhaseReport is what a phase measured: written to SSOT2_CI_REPORT on a hosted runner, and read back by the local run.
type ssot2CiPhaseReport struct {
	Phase         int      `json:"phase"`
	OS            string   `json:"os"`
	Arms          []string `json:"arms"`
	Compiled      []string `json:"compiled"`
	RestoredBytes int64    `json:"restored_bytes"`
	SavedBytes    int64    `json:"saved_bytes"`
	BuildSeconds  float64  `json:"build_seconds"`
}

// ssot2CiRunnerPhase is one hosted job. It builds the repository the phase's commit has, restores stageIn (what the cache service
// brought) onto the gate's reported paths, builds through the real gate and Cargo, and saves what the gate reports into stageOut.
//
//	1  cold runner: compiles the registry crate and the workspace crate; saves A.
//	2  restores A. An equivalent request (the same commit) compiles only the workspace crate. A commit that needs one more
//	   registry crate compiles that crate and the workspace crate: this run produces B, which holds more than A.
//	3  restores B and builds the next commit: only the workspace crate. The restore of A in its place compiles vend_c again.
//	   A restore that arrives with bytes but with no shared units is not warm: the registry crates are compiled again.
func ssot2CiRunnerPhase(t *testing.T, phase int, root, stageIn, stageOut string) ssot2CiPhaseReport {
	t.Helper()
	ssotCiNeedCargo(t)
	b := ssot2CiBoxAt(t, root)
	ssot2CiRegistryRepo(b)
	for n := 1; n <= phase-2; n++ {
		ssot2CiEdit(b, n) // the commits this phase builds on, as the runner's checkout has them
	}
	layout := ssotCiReported(b)
	report := ssot2CiPhaseReport{Phase: phase, OS: runtime.GOOS}
	build := func(arm string) []string {
		started := time.Now()
		compiled, _ := ssotCiBuild(b, fmt.Sprintf("phase %d, %s", phase, arm))
		report.BuildSeconds += time.Since(started).Seconds()
		report.Arms = append(report.Arms, arm)
		report.Compiled = append(report.Compiled, sorted(compiled))
		return compiled
	}
	expect := func(arm string, got []string, want string) {
		t.Helper()
		if sorted(got) != want {
			t.Fatalf("phase %d, %s: compiled %v, want %s (restored %d bytes from %s; the gate reports %v)", phase, arm, got, want, report.RestoredBytes, stageIn, layout)
		}
	}
	restore := func() {
		t.Helper()
		ssotCiFresh(t, layout)
		ssotCiRestore(t, layout, stageIn)
		report.RestoredBytes = ssot2CiBytes(stageIn)
		if report.RestoredBytes == 0 {
			t.Fatalf("phase %d: the cache service brought nothing into %s: this runner would build cold", phase, stageIn)
		}
	}
	switch phase {
	case 1:
		expect("a cold runner", build("cold"), "[one vend_a]")
		report.SavedBytes = ssotCiSave(t, layout, ssotCiCacheFields, stageOut)
		if report.SavedBytes == 0 {
			t.Fatalf("the cold build left nothing at the paths the gate reports: %v", layout)
		}
	case 2:
		restore()
		// Two equivalent requests: this commit is the one runner 1 built, and what runner 1 built is reused whole: nothing is
		// compiled, the registry crate nor the workspace crate. (Until 15 December 2026 this arm wanted the workspace crate
		// compiled: the copy standing for the cache service made every file 0755, which voided the restored build on Linux
		// and macOS; Windows, where Go reports no such mode, compiled nothing. With the archive's modes kept, every host does.)
		expect("the same commit as runner 1 after restoring A", build("equivalent request"), "[]")
		ssot2CiEdit(b, 1)
		expect("a commit that needs one more registry crate", build("produces B"), "[one vend_c]")
		report.SavedBytes = ssotCiSave(t, layout, ssotCiCacheFields, stageOut)
		if report.SavedBytes <= report.RestoredBytes {
			t.Fatalf("B holds nothing A did not: B %d bytes, A %d bytes", report.SavedBytes, report.RestoredBytes)
		}
	case 3:
		ssot2CiEdit(b, 2)
		restore()
		expect("restored B", build("restores B"), "[one]")
		// The defect arm: the key hits and bytes arrive, but not the gate's shared units (the retired layout watched only the
		// private paths and missed the shared build folder). The next edit compiles the registry crates again: not warm.
		ssot2CiEdit(b, 3)
		restore()
		for _, field := range []string{"build_dir", "unit_use_dir", "local_identities_file"} {
			if err := os.RemoveAll(layout[field]); err != nil {
				t.Fatal(err)
			}
		}
		expect("a restore with no shared units", build("restore without units"), "[one vend_a vend_c]")
	default:
		t.Fatalf("SSOT2_CI_PHASE is 1, 2 or 3, not %d", phase)
	}
	return report
}

// L133 L135 L136 L142 L189: a hosted run restores the cache another runner saved, and a saved cache is worth what the compiler
// then does with it. Run as the three runners of the hosted proof (SSOT2_CI_PHASE=1|2|3 with the real cache service between
// them) or, with no phase named, as the same three phases on this machine with a folder for a service.
func TestL133L135L136L142L189CacheSavedOnOneRunnerIsReusedByCompilerStartsOnTheNext(t *testing.T) {
	if phase := os.Getenv("SSOT2_CI_PHASE"); phase != "" {
		n, err := strconv.Atoi(phase)
		if err != nil {
			t.Fatalf("SSOT2_CI_PHASE=%q", phase)
		}
		root, in, out, reportFile := os.Getenv("SSOT2_CI_ROOT"), os.Getenv("SSOT2_CI_STAGE_IN"), os.Getenv("SSOT2_CI_STAGE_OUT"), os.Getenv("SSOT2_CI_REPORT")
		if !filepath.IsAbs(root) || reportFile == "" || (n > 1 && !filepath.IsAbs(in)) || (n < 3 && !filepath.IsAbs(out)) {
			t.Fatalf("a hosted phase needs SSOT2_CI_ROOT, SSOT2_CI_STAGE_IN (phases 2 and 3), SSOT2_CI_STAGE_OUT (phases 1 and 2) and SSOT2_CI_REPORT as absolute paths")
		}
		report := ssot2CiRunnerPhase(t, n, root, in, out)
		raw, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(reportFile, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	parent, err := os.MkdirTemp("", "gate-ssot2-ci-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	root := filepath.Join(parent, "runner") // the same path for every runner
	stageA, stageB := filepath.Join(parent, "service-A"), filepath.Join(parent, "service-B")
	one := ssot2CiRunnerPhase(t, 1, root, "", stageA)
	two := ssot2CiRunnerPhase(t, 2, root, stageA, stageB)
	three := ssot2CiRunnerPhase(t, 3, root, stageB, "")
	if one.SavedBytes != two.RestoredBytes {
		t.Fatalf("what runner 2 was given is not what runner 1 saved: %d bytes against %d", two.RestoredBytes, one.SavedBytes)
	}
	if three.RestoredBytes != two.SavedBytes || two.SavedBytes <= one.SavedBytes {
		t.Fatalf("runner 3 was given %d bytes; B (%d) must be what runner 2 saved and larger than A (%d)", three.RestoredBytes, two.SavedBytes, one.SavedBytes)
	}
}

// ssot2CiGoPhase is one hosted job of the Go measurement: Go's build cache is a folder of its own, saved and restored by itself,
// beside none of the Rust paths. Phase 1 is a cold runner; phase 2 a fresh runner that restores the folder and runs the same
// module with one test changed.
func ssot2CiGoPhase(t *testing.T, phase int, root, stageIn, stageOut string, emptyService bool) (entries int, report map[string]any) {
	t.Helper()
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b := ssot2CiBoxAt(t, root)
	goCache := filepath.Join(root, "go-build-cache")
	b.env["GOCACHE"] = goCache
	b.env["GOMODCACHE"] = filepath.Join(root, "go-mod-cache")
	b.write("qa/go.mod", "module qa\n\ngo 1.24\n")
	b.write("qa/lib/lib.go", "package lib\n\nimport \"strings\"\n\nfunc Shout(s string) string { return strings.ToUpper(s) + \"!\" }\n")
	test := func(arg string) string {
		return "package app\n\nimport (\n\t\"testing\"\n\n\t\"qa/lib\"\n)\n\nfunc TestShout(t *testing.T) {\n\tif lib.Shout(\"" + arg + "\") != \"" + strings.ToUpper(arg) + "!\" {\n\t\tt.Fatal(\"no\")\n\t}\n}\n"
	}
	b.write("qa/app/app_test.go", test("a"))
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "src", "cmd": stepCmd("pass"), "reads": []string{"qa"}}},
		"workspaces": []map[string]any{
			{"id": "qa", "dir": "qa", "kind": "go", "reads": []string{"qa"}, "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test ./..."}},
		},
	})
	b.commit("go module")
	layout := ssotCiReported(b)
	count := func(dir string) (n int) {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				n++
			}
			return nil
		})
		return n
	}
	if phase == 2 {
		b.write("qa/app/app_test.go", test("b"))
		b.commit("one test changes")
		ssotCiFresh(t, layout) // a fresh runner has none of the Rust paths either
		ssot2CiCopyTree(t, stageIn, goCache)
		if count(goCache) == 0 && !emptyService {
			t.Fatalf("the cache service brought no Go cache into %s", stageIn)
		}
	}
	before := count(goCache)
	started := time.Now()
	code, reply := b.ciJSON("b")
	tests, _ := reply["go_qa"].([]any)
	if code != 0 || len(tests) != 1 || fmt.Sprint(tests[0].(map[string]any)["status"]) != "pass" {
		t.Fatalf("phase %d: Go QA did not pass: code=%d %v", phase, code, reply)
	}
	entries = count(goCache) - before
	report = map[string]any{"phase": phase, "os": runtime.GOOS, "go": strings.TrimSpace(string(version)), "go_cache_entries_added": entries, "go_cache_entries_restored": before, "seconds": time.Since(started).Seconds()}
	if phase == 1 {
		if entries < 20 {
			t.Fatalf("Go's build cache at GOCACHE gained %d entries from a cold runner: the gate's Go QA did not use the cache it was given (%s)", entries, goCache)
		}
		ssot2CiCopyTree(t, goCache, stageOut)
		for _, field := range ssotCiCacheFields {
			if rel, err := filepath.Rel(layout[field], goCache); err == nil && !strings.HasPrefix(rel, "..") {
				t.Fatalf("the Go cache %s is inside the Rust cache path %s = %s", goCache, field, layout[field])
			}
		}
	}
	return entries, report
}

// L144: repeated Go work is reused from a Go cache that is saved and restored by itself. Run as two hosted runners
// (SSOT2_CI_PHASE=1|2) or, with no phase named, as two runners on this machine with a folder for the service. A second runner that
// restored Go's cache adds a fraction of the cache entries the cold one did, with every Rust cache path gone, and a second runner
// given an empty folder adds as many as the cold one: the measure is not blind.
func TestL144GoCacheSavedByItsOwnPathIsReusedByTheNextRunnersGoWork(t *testing.T) {
	if phase := os.Getenv("SSOT2_CI_PHASE"); phase != "" {
		n, err := strconv.Atoi(phase)
		root, in, out, reportFile := os.Getenv("SSOT2_CI_ROOT"), os.Getenv("SSOT2_CI_STAGE_IN"), os.Getenv("SSOT2_CI_STAGE_OUT"), os.Getenv("SSOT2_CI_REPORT")
		if err != nil || (n != 1 && n != 2) || !filepath.IsAbs(root) || reportFile == "" || (n == 1 && !filepath.IsAbs(out)) || (n == 2 && !filepath.IsAbs(in)) {
			t.Fatalf("a hosted Go phase is SSOT2_CI_PHASE=1 (with SSOT2_CI_STAGE_OUT) or 2 (with SSOT2_CI_STAGE_IN), and SSOT2_CI_ROOT and SSOT2_CI_REPORT, all absolute")
		}
		added, report := ssot2CiGoPhase(t, n, root, in, out, false)
		if cold, _ := strconv.Atoi(os.Getenv("SSOT2_CI_GO_COLD_ENTRIES")); n == 2 && cold > 0 && added*3 > cold {
			t.Fatalf("a compatible repeat on the next runner added %d Go cache entries against %d for the cold runner: the restored Go cache was not reused", added, cold)
		}
		raw, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(reportFile, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	parent, err := os.MkdirTemp("", "gate-ssot2-ci-go-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	root, service := filepath.Join(parent, "runner"), filepath.Join(parent, "service")
	cold, _ := ssot2CiGoPhase(t, 1, root, "", service, false)
	warm, _ := ssot2CiGoPhase(t, 2, root, service, "", false)
	if warm*3 > cold {
		t.Fatalf("a next runner that restored Go's cache added %d entries against %d for the cold one: the compiled packages were not reused", warm, cold)
	}
	// The control: the same next runner, given an empty folder, adds what a cold run adds.
	empty := filepath.Join(parent, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if again, _ := ssot2CiGoPhase(t, 2, root, empty, "", true); again*3 < cold*2 {
		t.Fatalf("a next runner given no Go cache added %d entries against %d for the cold one: the measure does not tell a warm runner from a cold one", again, cold)
	}
}
