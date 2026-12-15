package e2e_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func ssotReleaseSha(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func ssotReleaseStored(entry any) (string, map[string]any) {
	m, _ := entry.(map[string]any)
	sums, _ := m["sha256"].(map[string]any)
	return fmt.Sprint(m["folder"]), sums
}

// L42: a package stage after a compile answered from the cache still gets its target and names the stored digest.
func TestL42APackageAfterACachedCompileStillGetsItsTargetAndNamesItsDigest(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatal("cargo is required for this test: ", err)
	}
	b, cfg := twoCrates(t, true)
	mainWorkspace(cfg)["build"] = []any{map[string]any{"cmd": "cargo build --workspace --locked --release", "outputs": []any{"release/app" + exeExt}}}
	mainWorkspace(cfg)["package"] = []any{map[string]any{"cmd": stepCmd("capture", "app", "said.txt"), "outputs": []any{"said.txt"}}}
	b.write("side/src.txt", "one\n")
	cfg["workspaces"] = append(cfg["workspaces"].([]any), map[string]any{"id": "side", "dir": "side", "reads": []any{"side"},
		"b": []any{stepCmd("step", b.ledger, "side-b", "src.txt")}})
	first := committed(b, cfg, "cold")
	b.startServices()
	t.Cleanup(b.stopServices)
	if r := runTo(t, b, "build", first); r["status"] != "pass" {
		t.Fatalf("cold compile: %v", r)
	}
	b.write("side/src.txt", "two\n") // only side changes: main is not recompiled
	second := b.commit("side only")
	_, reply := b.runJSON("package", "--commit", second)
	if wcode, results := b.waitJobs(reply); wcode != 0 {
		t.Fatalf("package after a cached compile of main: %d %v", wcode, results)
	} else {
		var pack map[string]any
		for _, res := range results {
			if build := stepNamed(res, "build:1"); build != nil {
				if build["status"] != "cached" {
					t.Fatalf("main was recompiled, the scenario needs it cached: %v", build)
				}
				pack = stepNamed(res, "package:1")
			}
		}
		if pack == nil || pack["status"] != "pass" {
			t.Fatalf("the package step of the cached workspace: %v", pack)
		}
		folder := fmt.Sprint(pack["artifacts"])
		if said, _ := os.ReadFile(filepath.Join(folder, "said.txt")); strings.TrimSpace(string(said)) != "2" {
			t.Fatalf("the package did not run the cached build's binary: %q", said)
		}
		if got := fmt.Sprint(pack["sha256"].(map[string]any)["said.txt"]); got != ssotReleaseSha(t, filepath.Join(folder, "said.txt")) {
			t.Fatalf("recorded digest %s is not the stored file's", got)
		}
	}
	// Warm: nothing runs, and the reply still names the stored package and its digest.
	_, warm := b.runJSON("package", "--commit", second)
	if warm["status"] != "pass" || len(warm["jobs"].([]any)) != 0 {
		t.Fatalf("the warm request ran something: %v", warm)
	}
	kept, _ := warm["stored"].(map[string]any)["main"].([]any)
	var found bool
	for _, k := range kept {
		if k.(map[string]any)["step"] == "package:1" {
			folder, sums := ssotReleaseStored(k)
			found = fmt.Sprint(sums["said.txt"]) == ssotReleaseSha(t, filepath.Join(folder, "said.txt"))
		}
	}
	if !found {
		t.Fatalf("the cached workspace names no package with the stored file's digest: %v", warm["stored"])
	}
	if code, out, _ := b.gate("stored", b.repo, "--workspace", "main"); code != 0 {
		t.Fatalf("gate stored main: %d %s", code, out)
	}
}

// L188: the archive bytes stay intact, a mandatory test with no outputs fails, and no stored pass survives.
func TestL188AFailingOutputFreeTestLeavesNoStoredPassBesideIntactArchiveBytes(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "src\n")
	b.write("ws/flag.txt", "fine\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws/src.txt"},
			"b":       []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws-b", "src.txt"), "reads": []string{"ws/src.txt"}}},
			"package": []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws-pack", "src.txt"), "outputs": []string{"ws-pack.out"}, "reads": []string{"ws/src.txt"}}},
			"tests":   []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws-test", "flag.txt"), "reads": []string{"ws/flag.txt"}}}}},
	})
	b.commit("good")
	b.startServices()
	t.Cleanup(b.stopServices)
	_, reply := b.runJSON("package", "--workspace", "ws")
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("the good package run: %v", results)
	}
	folder := fmt.Sprint(stepNamed(results[0], "package:1")["artifacts"])
	archive := filepath.Join(folder, "ws-pack.out")
	digest := ssotReleaseSha(t, archive)
	if code, out, _ := b.gate("stored", b.repo, "--to", "package", "--workspace", "ws"); code != 0 || !strings.Contains(out, digest) {
		t.Fatalf("good control, stored: %d %s", code, out)
	}
	b.write("ws/flag.txt", "FAILTEST\n") // only the test reads this
	b.commit("test fails")
	_, reply = b.runJSON("package", "--workspace", "ws")
	wcode, results = b.waitJobs(reply)
	if wcode != 1 || results[0]["status"] != "fail" || stepNamed(results[0], "test:1")["status"] != "fail" {
		t.Fatalf("the failing output-free test: %d %v", wcode, results)
	}
	if ssotReleaseSha(t, archive) != digest {
		t.Fatalf("the archive bytes were not kept intact")
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "package", "--workspace", "ws"); code != 1 || !strings.Contains(out, "test:1") {
		t.Fatalf("a stored pass survived the failed output-free test: %d %s", code, out)
	}
	_, again := b.runJSON("package", "--workspace", "ws")
	if got := fmt.Sprint(again["jobs"].([]any)[0].(map[string]any)["steps"]); got != "[test:1]" {
		t.Fatalf("asked again, the steps to run are %s, want [test:1]", got)
	}
	b.waitJobs(again)
}

// L204: blank, repeated and unknown stored workspace selectors are usage errors; a valid one verifies its digest.
func TestL204BlankDuplicateAndUnknownStoredSelectorsExitTwoAfterAGreenPreflight(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	t.Cleanup(b.stopServices)
	if _, r := b.runJSON("check"); r["status"] != "pass" {
		t.Fatalf("preflight: %v", r)
	}
	_, reply := b.runJSON("package", "--workspace", "ws1")
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("package: %v", results)
	}
	digest := ssotReleaseSha(t, filepath.Join(fmt.Sprint(stepNamed(results[0], "package:1")["artifacts"]), "ws1-pack.out"))
	if code, out, _ := b.gate("stored", b.repo, "--workspace", "ws1"); code != 0 || !strings.Contains(out, digest) {
		t.Fatalf("valid selector: %d %s", code, out)
	}
	for name, args := range map[string][]string{
		"blank":     {"--workspace", ""},
		"duplicate": {"--workspace", "ws1", "--workspace", "ws1"},
		"unknown":   {"--workspace", "nope"},
	} {
		if code, out, _ := b.gate(append([]string{"stored", b.repo}, args...)...); code != 2 || strings.Contains(out, `"class_a": "pass"`) && name != "unknown" {
			t.Fatalf("%s selector: exit %d, want 2: %s", name, code, out)
		}
	}
}

// L178: a Go-only module with no Rust build step is accepted and run; an invalid shape is refused with nothing run.
func TestL178AGoOnlyModuleIsAcceptedWithoutARustBuildStepAndAnInvalidShapeIsRefused(t *testing.T) {
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("qa/go.mod", "module example.org/"+filepath.Base(b.tmp)+"\n\ngo 1.24\n")
	b.write("qa/qa_test.go", "package qa\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
	ws := func(extra map[string]any) map[string]any {
		w := map[string]any{"id": "qa", "dir": "qa", "reads": []string{"qa"}, "kind": "go", "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test -count=1 ."}}
		for k, v := range extra {
			w[k] = v
		}
		return w
	}
	write := func(w map[string]any) {
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "check", "cmd": stepCmd("pass"), "kind": "go", "dir": "qa", "reads": []string{"qa"}}},
			"workspaces": []map[string]any{w}, "ci": map[string]any{"workflow": "ci.yml"}})
		b.commit("config")
	}
	write(ws(nil))
	code, reply := b.ciJSON("b")
	rows, _ := reply["go_qa"].([]any)
	if code != 0 || len(rows) != 1 || rows[0].(map[string]any)["status"] != "pass" {
		t.Fatalf("a valid Go-only module: %d %v", code, reply)
	}
	for name, w := range map[string]map[string]any{
		"a Class B step": ws(map[string]any{"b": []string{stepCmd("pass")}}),
		"a loose pin":    ws(map[string]any{"toolchain": "go1.24"}),
		"no tests":       ws(map[string]any{"tests": []string{}}),
	} {
		write(w)
		code, out, errOut := b.gate("ci", b.repo, "--to", "b")
		text := out + errOut
		if code == 0 || strings.Contains(text, `"go_qa"`) || !(strings.Contains(text, "a Go workspace") || strings.Contains(text, "Go workspace")) {
			t.Fatalf("%s: exit %d: %s", name, code, text)
		}
		t.Logf("%s refused: exit %d", name, code)
	}
}
