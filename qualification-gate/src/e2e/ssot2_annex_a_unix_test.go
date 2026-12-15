//go:build !windows

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// LR10-3 / AN01, the arm only a host that sees file modes can have: the same bytes, only the executable bit dropped by a
// step, is an edit of the commit's files (git's tree names the mode), and the file is put back as committed.
func TestAnnexLR103AStepThatOnlyDropsTheExecutableBitEditsTheCommitOnAHostThatSeesModes(t *testing.T) {
	b := newBox(t)
	b.write("ws/tool.sh", "echo tool")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{"chmod -x tool.sh"}}},
	})
	b.git("add", "-A")
	b.git("update-index", "--chmod=+x", "ws/tool.sh")
	b.git("commit", "-q", "-m", "tool.sh is committed executable")
	b.startServices()
	step := editsTheCommit(t, b)
	if fmt.Sprint(step["edited"]) != "[ws/tool.sh]" {
		t.Fatalf("a mode-only change was not named as an edit: %v", step["edited"])
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		bad := ""
		_ = filepath.Walk(filepath.Join(b.home, "builds"), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && info.Name() == "tool.sh" && info.Mode()&0o111 == 0 {
				bad = path
			}
			return nil
		})
		if bad == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was left without the committed executable bit", bad)
		}
	}
	if !strings.Contains(fmt.Sprint(step["tail"]), "put back") {
		t.Fatalf("the step's report does not say the files were put back: %v", step["tail"])
	}
}

// LR10-4 / AN02: the same four answers as the portable test, after every `ps` the gate asks fails (prints nothing,
// exits 1: the incident's failed process listing, on Linux and macOS) and a runner is killed.
func TestAnnexLR104WithEveryProcessListingFailingHealthAdmissionARealJobAndTheTrustedIdentityAreSeparateAnswers(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "ps"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.env["PATH"] = shim + string(os.PathListSeparator) + b.env["PATH"]
	b.env["GATE_TEST_SLEEP"] = "4"
	b.startServices()
	_, reply := b.runJSON("b")
	first, second := jobIDs(reply)[0], jobIDs(reply)[1]
	state := laneState(t, b, "running", first)
	kill(t, state["runner_pid"])
	if result := resultOf(t, b, first); result["status"] != "interrupted" {
		t.Fatalf("the job whose runner was killed, with no process listing: %v", result)
	}
	if code, out, errOut := b.gate("wait", second, "--timeout", "60"); code != 0 {
		t.Fatalf("the next job after the failed listing: %d %s%s", code, out, errOut)
	}
	b.env["GATE_TEST_SLEEP"] = "0"
	ssot2AnnexAFourAnswers(t, b, "after a killed runner with no process listing")
}

// ssot2AnnexATauriRepo is a Tauri-shaped app the real gate can compile offline. By default its crate's build.rs does what
// tauri-build does with `bundle.externalBin` (it refuses with "resource path `binaries/<name>-<triple>` doesn't exist"
// unless a helper for the TARGET triple is there, and honours the TAURI_CONFIG override that empties the list), so the test
// needs no registry. With real set, the crate uses the real tauri-build crate instead (see the test that passes it).
func ssot2AnnexATauriRepo(b *envBox, clearBinCommands bool, real ...bool) string {
	b.t.Helper()
	host := ""
	if out, err := exec.Command("rustc", "-vV").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "host: ") {
				host = strings.TrimSpace(strings.TrimPrefix(line, "host: "))
			}
		}
	}
	if host == "" {
		b.t.Fatal("rustc -vV names no host triple")
	}
	files := ssotReplayBApp(nil)
	for name, content := range files {
		if name != "gate.json" {
			b.write(name, string(content))
		}
	}
	b.write("app/crates/core/tauri.conf.json", `{"bundle":{"externalBin":["binaries/helper"]}}`)
	b.write("app/crates/core/build.rs", `fn main() {
    println!("cargo:rerun-if-changed=tauri.conf.json");
    println!("cargo:rerun-if-env-changed=TAURI_CONFIG");
    let mut conf = std::fs::read_to_string("tauri.conf.json").unwrap();
    if let Ok(over) = std::env::var("TAURI_CONFIG") {
        if over.contains("\"externalBin\":[]") {
            conf = over;
        }
    }
    if conf.contains("binaries/helper") {
        let triple = std::env::var("TARGET").unwrap();
        let path = format!("binaries/helper-{}", triple);
        if !std::path::Path::new(&path).exists() {
            panic!("resource path `+"`"+`{}`+"`"+` doesn't exist", path);
        }
    }
}
`)
	if len(real) > 0 && real[0] { // the real tauri-build crate, with a stand-in for the `tauri` crate (which needs GTK) that only emits `cargo:dev`
		b.write("app/crates/core/build.rs", "fn main() {\n    tauri_build::build()\n}\n")
		b.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\nbuild = \"build.rs\"\n\n[dependencies]\ntauri = { path = \"../tauri-stand-in\" }\n\n[build-dependencies]\ntauri-build = { version = \"2\", default-features = false }\n")
		b.write("app/crates/tauri-stand-in/Cargo.toml", "[package]\nname = \"tauri\"\nversion = \"2.0.0\"\nedition = \"2021\"\nlinks = \"tauri\"\nbuild = \"build.rs\"\n")
		b.write("app/crates/tauri-stand-in/src/lib.rs", "\n")
		b.write("app/crates/tauri-stand-in/build.rs", "fn main() {\n    println!(\"cargo:dev=false\");\n}\n")
		b.write("app/crates/core/tauri.conf.json", `{"productName":"desk","version":"0.1.0","identifier":"dev.example.desk","bundle":{"externalBin":["binaries/helper"]}}`)
		b.env["CARGO_HOME"] = ssot2AnnexARealCargoHome()
	}
	c := exec.Command("cargo", "generate-lockfile", "--offline")
	c.Dir = filepath.Join(b.repo, "app")
	c.Env = b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("cargo generate-lockfile: %v\n%s", err, out)
	}
	clear := `TAURI_CONFIG='{"bundle":{"externalBin":[]}}' `
	if !clearBinCommands {
		clear = ""
	}
	flags := ssotReplayBFlags
	cfg := map[string]any{
		"checks": []any{map[string]any{"id": "standard", "standard": true}},
		"workspaces": []any{map[string]any{"id": "app", "dir": "app", "reads": []string{"app"},
			"b":     []string{clear + "cargo clippy " + flags + " --all-targets -- -D warnings", clear + "cargo test " + flags + " --no-run"},
			"build": []string{clear + "cargo build " + flags},
			"tests": []string{},
			"package": []map[string]any{{"cmd": "mkdir -p crates/core/binaries && echo helper > crates/core/binaries/helper-" + host +
				" && cargo build " + flags + " && cp crates/core/binaries/helper-" + host + ` "$GATE_TARGET_DIR/staged-helper.txt"`,
				"outputs": []string{"staged-helper.txt"}}}}},
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	b.write("gate.json", string(raw))
	return host
}

// LR10-5 (an app lint for the other operating systems failed when the app bundles helper programs: a Tauri build needs a
// helper per target triple). In the engine the same trigger is a crate that bundles a helper (`externalBin`): the real gate
// compiles and lints it for its own host only, with the helper cleared from b and build (S3) and staged by the package
// step; where the commands do not clear it the standard refuses before any compile, by name, and the build that would
// have failed is shown failing in the words of tauri-build.
func TestAnnexLR105ACrateThatBundlesAHelperIsLintedAndBuiltForTheHostOnlyAndTheGateRefusesWhatWouldNeedAHelperPerTarget(t *testing.T) {
	// good control: commands that clear the helper, a package step that stages it; real clippy and real compiles, host only
	b := newBox(t)
	ssotReplayAPinStandard(t, b) // the real standard program, as in L36
	host := ssot2AnnexATauriRepo(b, true)
	b.commit("a Tauri-shaped app: helper cleared from b and build, staged by package")
	code, reply := b.ciJSON("package")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("the app with its helper cleared and staged: %d %v", code, reply)
	}
	results, _ := reply["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("one workspace was asked: %v", reply["results"])
	}
	var ran []string
	for _, st := range results[0].(map[string]any)["steps"].([]any) {
		step := st.(map[string]any)
		ran = append(ran, fmt.Sprint(step["name"], ":", step["status"]))
		if step["name"] == "b:1" && !strings.HasPrefix(fmt.Sprint(step["cmd"]), "TAURI_CONFIG=") {
			t.Fatalf("the lint step is not the one that clears the helper: %v", step["cmd"])
		}
	}
	if fmt.Sprint(ran) != "[b:1:pass b:2:pass build:1:pass package:1:pass]" {
		t.Fatalf("the steps of the app that bundles a helper: %v", ran)
	}
	if log, _ := os.ReadFile(filepath.Join(b.home, "jobs", fmt.Sprint(results[0].(map[string]any)["job"]), "01-b-1.log")); !strings.Contains(string(log), "Checking core_types") && !strings.Contains(string(log), "Compiling core_types") {
		t.Fatalf("the lint step shows no real Cargo run of the crate:\n%s", log)
	}
	if staged := filepath.Join(b.repo, "app", "crates", "core", "binaries"); exists(staged) {
		t.Fatalf("the helper was staged into the repository's own folder: %s", staged)
	}
	// defect arm one: the commands do not clear the helper and no step before packaging makes it. The standard refuses by
	// name before any compile, so the build that needs a helper for another triple never starts.
	d := newBox(t)
	ssotReplayAPinStandard(t, d)
	ssot2AnnexATauriRepo(d, false)
	d.commit("the same app, b and build not clearing the helper")
	code, reply = d.ciJSON("b")
	said := ssotReplayAStandardSaid(reply)
	if code == 0 || reply["status"] != "refused" || !strings.Contains(said, "not-admitted: the standard check did not pass on this commit; nothing the app supplies was run") ||
		!strings.Contains(said, "S3 workspace app: app/crates/core/tauri.conf.json bundles app/crates/core/binaries/helper, which no step before packaging has") {
		t.Fatalf("a bundled helper no step before packaging has was not refused by the standard: %d %v\n%s", code, reply["status"], said)
	}
	if jobs, _ := reply["jobs"].([]any); len(jobs) != 0 || len(d.ledgerEvents("")) != 0 {
		t.Fatalf("a compile or a step started for a refused commit: %v %v", jobs, d.ledgerEvents(""))
	}
	// and the compile that refusal spares is the one the incident met: run on its own, the same crate fails the way tauri-build does
	c := exec.Command("cargo", "build", "--release", "--locked", "--offline", "--manifest-path", filepath.Join(d.repo, "app", "Cargo.toml"), "--target-dir", filepath.Join(d.tmp, "bare-target"))
	c.Env = d.envList()
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "resource path `binaries/helper-"+host+"` doesn't exist") {
		t.Fatalf("the unguarded build did not fail as tauri-build does (err %v):\n%s", err, out)
	}
}

// ssot2AnnexARealCargoHome is the machine's own Cargo home, which holds the registry sources of tauri-build (a runner
// that has not fetched them needs `cargo fetch` of tauri-build 2 first; see hosted_wiring).
func ssot2AnnexARealCargoHome() string {
	if home := os.Getenv("CARGO_HOME"); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cargo")
}

// LR10-5, with the real tauri-build crate (2.x, from the machine's registry; the `tauri` crate it needs beside it is a
// stand-in that only says `cargo:dev=false`, because the real one needs GTK). The same crate, the same helper, three ways:
// raw Cargo fails in tauri-build's own words ("resource path `binaries/helper-<host>` doesn't exist"); the gate refuses the
// commands that do not clear the helper before compiling; with the helper cleared in b and build and staged by the package
// step the real gate runs a real clippy and the compiles for the host and passes.
func TestAnnexLR105TheRealTauriBuildFailsOnAMissingHelperRawAndPassesThroughTheGateWithTheHelperClearedAndStaged(t *testing.T) {
	d := newBox(t)
	ssotReplayAPinStandard(t, d)
	host := ssot2AnnexATauriRepo(d, false, true)
	d.commit("the real tauri-build, helper not cleared")
	c := exec.Command("cargo", "build", "--release", "--locked", "--offline", "--manifest-path", filepath.Join(d.repo, "app", "Cargo.toml"), "--target-dir", filepath.Join(d.tmp, "bare-target"))
	c.Env = d.envList()
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "resource path `binaries/helper-"+host+"` doesn't exist") {
		t.Fatalf("raw Cargo on the real tauri-build crate did not fail as the incident did (err %v):\n%s", err, tailOf(out))
	}
	code, reply := d.ciJSON("b")
	if said := ssotReplayAStandardSaid(reply); code == 0 || reply["status"] != "refused" || !strings.Contains(said, "S3 workspace app: app/crates/core/tauri.conf.json bundles app/crates/core/binaries/helper") {
		t.Fatalf("the gate did not refuse the uncleared helper before compiling: %d %v\n%s", code, reply["status"], said)
	}
	// the helper cleared and staged
	b := newBox(t)
	ssotReplayAPinStandard(t, b)
	ssot2AnnexATauriRepo(b, true, true)
	b.commit("the real tauri-build, helper cleared from b and build and staged by package")
	code, reply = b.ciJSON("package")
	if code != 0 || reply["final"] != "pass" {
		results, _ := reply["results"].([]any)
		t.Fatalf("the real tauri-build crate with its helper cleared and staged: %d %v %v", code, reply["final"], results)
	}
	var ran []string
	for _, st := range reply["results"].([]any)[0].(map[string]any)["steps"].([]any) {
		step := st.(map[string]any)
		ran = append(ran, fmt.Sprint(step["name"], ":", step["status"]))
	}
	if fmt.Sprint(ran) != "[b:1:pass b:2:pass build:1:pass package:1:pass]" {
		t.Fatalf("the steps of the real tauri app: %v", ran)
	}
}

func tailOf(raw []byte) string {
	if len(raw) > 1500 {
		raw = raw[len(raw)-1500:]
	}
	return string(raw)
}
