package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ssotStoredD is `gate stored` as a consumer reads it: the exit code and the document.
func ssotStoredD(t *testing.T, b *envBox, args ...string) (int, map[string]any) {
	t.Helper()
	return gateJSON(t, b, append([]string{"stored"}, args...)...)
}

// ssotNotStoredD is the steps of a workspace that `gate stored` names as not stored.
func ssotNotStoredD(doc map[string]any, ws string) string {
	space, _ := doc["workspaces"].(map[string]any)[ws].(map[string]any)
	raw, _ := json.Marshal(space["not_stored"])
	return string(raw)
}

// ssotOtherRepoD is a second repository in the box, with one cargo-kind workspace whose build step notes itself and then holds.
func ssotOtherRepoD(t *testing.T, b *envBox, label, hold string) string {
	t.Helper()
	dir := filepath.Join(b.tmp, "repo-"+label)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(rel, text string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gate.toml", planTOML(t, ssotLanePlanD(b, label, hold)))
	write("src.txt", "one\n")
	standardStub(write)
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "e2e@orthic.local"}, {"config", "user.name", "E2E"}, {"config", "commit.gpgsign", "false"}, {"add", "-A"}, {"commit", "-q", "-m", label}} {
		b.gitIn(dir, args...)
	}
	return dir
}

func ssotLanePlanD(b *envBox, label, hold string) map[string]any {
	return map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass", "cargo")},
			"build": []string{stepCmd("step", b.ledger, label+"-build", "src.txt", "0") + " && " + stepCmd("hold", hold)},
			"tests": []string{stepCmd("pass")}}},
	}
}

func ssotRanD(b *envBox, label string) bool {
	return slices.ContainsFunc(b.ledgerEvents(""), func(ev map[string]any) bool { return ev["label"] == label })
}

// ssotInLineD waits until the process has a ticket in the line for the machine's compile lane.
func ssotInLineD(t *testing.T, b *envBox, pid int) {
	t.Helper()
	queue := b.sharedDir("compile-lane.lock.queue")
	for end := time.Now().Add(hangGuard); ; time.Sleep(50 * time.Millisecond) {
		tickets, _ := os.ReadDir(queue)
		if slices.ContainsFunc(tickets, func(d os.DirEntry) bool { return strings.HasSuffix(d.Name(), "-"+strconv.Itoa(pid)) }) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("process %d never waited in line", pid)
		}
	}
}

func ssotWaitRanD(t *testing.T, b *envBox, label string) {
	t.Helper()
	for end := time.Now().Add(hangGuard); !ssotRanD(b, label); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s never ran", label)
		}
	}
}

// L207
func TestSSOTGateNeverRewritesTheAppsWorkflow(t *testing.T) {
	s := newStage4Box(t)
	path := filepath.Join(s.repo, ".github", "workflows", "ci.yml")
	custom := startableWorkflow + "  product-action:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps:\n      - run: echo keep-this-product-step\n"
	s.write(".github/workflows/ci.yml", custom)
	s.sha = s.commit("a workflow with a product step of its own")
	s.run("completed " + s.sha + " success")
	for _, args := range [][]string{{"remote", "--json"}, {"ci", "--workspace", "ws", "--json"}, {"remote", "--json"}} {
		if code, doc := gateJSON(t, s.envBox, args...); code != 0 {
			t.Fatalf("gate %v: %d %v", args, code, doc)
		}
		if got := readText(t, path); got != custom {
			t.Fatalf("gate %v rewrote the app's workflow:\n%s", args, got)
		}
		if dirty := s.git("status", "--porcelain"); dirty != "" {
			t.Fatalf("gate %v left the checkout changed: %s", args, dirty)
		}
	}
}

// L208 LR10-2
func TestSSOTAPackageIsStoredOnlyWholeUnchangedAndOfItsCommit(t *testing.T) {
	b := newBox(t)
	plan := func(cmd string) {
		b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
			"package": []map[string]any{{"cmd": cmd, "outputs": []string{"app.zip", "app.sbom"}}}}}})
	}
	both := stepCmd("made", "app.zip", "packed") + " && " + stepCmd("made", "app.sbom", "listed")
	b.write("src.txt", "one\n")
	plan(both)
	b.commit("a package of two files")
	refusedStored := func(why string) {
		t.Helper()
		if code, doc := ssotStoredD(t, b, "--to", "package"); code == 0 || !strings.Contains(ssotNotStoredD(doc, "app"), "package:1") {
			t.Fatalf("%s is admitted as stored: %d %v", why, code, doc)
		}
	}
	refusedStored("a commit that was never packaged")
	if code, out, errOut := b.gate("build", "--workspace", "app", "--to", "package"); code != 0 {
		t.Fatalf("the package: %d %s %s", code, out, errOut)
	}
	code, doc := ssotStoredD(t, b, "--to", "package")
	if code != 0 {
		t.Fatalf("the package as built: %d %v", code, doc)
	}
	folder := doc["workspaces"].(map[string]any)["app"].(map[string]any)["stored"].([]any)[0].(map[string]any)["folder"].(string)
	zip := filepath.Join(folder, "app.zip")
	if err := os.WriteFile(zip, []byte("repacked"), 0o644); err != nil {
		t.Fatal(err)
	}
	refusedStored("a repacked archive")
	if err := os.WriteFile(zip, []byte("packed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, doc := ssotStoredD(t, b, "--to", "package"); code != 0 {
		t.Fatalf("the restored archive: %d %v", code, doc)
	}
	if err := os.Remove(filepath.Join(folder, "app.sbom")); err != nil {
		t.Fatal(err)
	}
	refusedStored("a package that lost a required file")
	b.write("src.txt", "two\n")
	b.commit("changed source")
	refusedStored("a changed commit")
	plan(stepCmd("made", "app.zip", "packed")) // the list of files is missing from what the step makes
	b.commit("a package step that no longer makes one of its files")
	if code, out, errOut := b.gate("build", "--workspace", "app", "--to", "package"); code == 0 || !strings.Contains(out, "declared output is missing: app.sbom") {
		t.Fatalf("a package without a required file passed: %d %s %s", code, out, errOut)
	}
	refusedStored("a package that failed")
}

// L212 S7.4-11
func TestSSOTAFailedCommitStaysFailedBesideALaterGreenOne(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"flag.txt"},
		"tests": []string{stepCmd("check", b.ledger, "t", "flag.txt")}}}})
	b.write("flag.txt", "BAD\n")
	bad := b.commit("a failing test")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 1 {
		t.Fatalf("the failing commit: %d %s %s", code, out, errOut)
	}
	b.write("flag.txt", "good\n")
	b.commit("a green commit")
	if _, doc := ssotStoredD(t, b, "--to", "build"); doc["tests_status"] == "fail" || doc["build_status"] != "missing" {
		t.Fatalf("the old commit's failure is reported as the current one's: %v", doc)
	}
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("the green commit: %d %s %s", code, out, errOut)
	}
	if code, doc := ssotStoredD(t, b, "--commit", bad, "--to", "build"); code == 0 || doc["tests_status"] != "fail" {
		t.Fatalf("a later green commit cleared the failed one: %d %v", code, doc)
	}
	row := readResult(t, stageDir(t, b, bad), "test")["outcomes"].([]any)[0].(map[string]any)
	if row["status"] != "fail" || !strings.Contains(readText(t, row["log"].(string)), "BAD found") {
		t.Fatalf("the failed run's step log is not kept: %v", row)
	}
}

// L213
func TestSSOTAFailureAfterACachedPreflightKeepsStepAndOutput(t *testing.T) {
	b := newBox(t)
	var say []string
	for i := 0; i < 40; i++ {
		say = append(say, stepCmd("say", "LINE-"+strconv.Itoa(100+i)))
	}
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{strings.Join(say, " && ") + " && " + stepCmd("fail", "1")}}}})
	b.commit("a build that says much and fails")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	said := func(how, text string) {
		t.Helper()
		if !strings.Contains(text, "workspace ws: fail") || !strings.Contains(text, "fail     build:1") || !strings.Contains(text, "LINE-139") || strings.Contains(text, "LINE-105") {
			t.Fatalf("%s: workspace, step or bounded tail is missing:\n%s", how, text)
		}
	}
	code, out, errOut := b.gate("build", "--workspace", "ws")
	if code != 1 {
		t.Fatalf("the build: %d %s %s", code, out, errOut)
	}
	said("after a cached preflight", out)
	_, id, _ := b.gate("build", "--workspace", "ws", "--detach")
	id = strings.TrimSpace(id)
	if code, _, _ := b.gate("wait", id, "--timeout", "2400"); code != 1 {
		t.Fatalf("the detached build: exit %d", code)
	}
	said("the detached run's log", readText(t, runStatusOf(t, b, id)["log"].(string)))
}

// ssotHoldOpenD is another process's reader of a file, one that shares deletion as the gate's own readers do.
func ssotHoldOpenD(t *testing.T, b *envBox, path string) (release func()) {
	t.Helper()
	if runtime.GOOS != "windows" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = f.Close() }
	}
	hold, ready := b.held(filepath.Join(b.tmp, "reader-hold")), filepath.Join(b.tmp, "reader-ready")
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$f=[IO.File]::Open('"+path+"','Open','Read','ReadWrite, Delete'); [IO.File]::WriteAllText('"+ready+"','1'); "+
			"while(Test-Path '"+hold+"'){Start-Sleep -Milliseconds 100}; $f.Close()")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	release = func() { _ = os.Remove(hold); _ = c.Wait() }
	t.Cleanup(func() { _ = c.Process.Kill() })
	for end := time.Now().Add(time.Minute); !exists(ready); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the reader never opened the file")
		}
	}
	return release
}

// L214
func TestSSOTAResultIsReplacedUnderAnOpenReader(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass"), "reads": []string{"src.txt"}}}})
	sha := b.commit("a check")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || checkRows(doc)["one"]["cached"] != false {
		t.Fatalf("the first run: %d %v", code, doc)
	}
	release := ssotHoldOpenD(t, b, filepath.Join(stageDir(t, b, sha), "preflight.json"))
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Fatalf("the writer failed with a reader holding the result: %d %v", code, doc)
	}
	rows := checkRows(readResult(t, stageDir(t, b, sha), "preflight"))
	release()
	if rows["one"]["cached"] != true {
		t.Fatalf("a new read does not see the replacement: %v", rows["one"])
	}
}

// LR2-3 (and L213's reason for a step that never started)
func TestSSOTASupersededBuildInLineCompilesNothingAndSaysWhy(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("src.txt", "one\n")
	standardStub(b.write)
	b.writeConfig(ssotLanePlanD(b, "holder", hold))
	b.commit("the build in front")
	old := ssotOtherRepoD(t, b, "old", filepath.Join(b.tmp, "no-hold"))
	front := exec.Command(b.bin, "build", "--workspace", "ws")
	front.Dir, front.Env = b.repo, b.envList()
	if err := front.Start(); err != nil {
		t.Fatal(err)
	}
	ssotWaitRanD(t, b, "holder-build")
	var said bytes.Buffer
	queued := exec.Command(b.bin, "build", "--workspace", "ws")
	queued.Dir, queued.Env, queued.Stdout, queued.Stderr = old, b.envList(), &said, &said
	if err := queued.Start(); err != nil {
		t.Fatal(err)
	}
	ssotInLineD(t, b, queued.Process.Pid)
	if err := os.WriteFile(filepath.Join(old, "src.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.gitIn(old, "commit", "-qam", "a newer candidate")
	_ = os.Remove(hold)
	if err := front.Wait(); err != nil {
		t.Fatalf("the build in front: %v", err)
	}
	if err := queued.Wait(); err == nil || ssotRanD(b, "old-build") {
		t.Fatalf("the superseded candidate was still compiled: %v\n%s", err, said.String())
	}
	if !strings.Contains(said.String(), "folder-moved") {
		t.Errorf("the reason the step never started is not told:\n%s", said.String())
	}
}

// LR10-4 LR12-err3 LR17A-3
func TestSSOTAKilledBuildFreesTheLaneForTheOneAlreadyInLine(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("src.txt", "one\n")
	standardStub(b.write)
	b.writeConfig(ssotLanePlanD(b, "killed", hold))
	b.commit("the build that will be killed")
	other := ssotOtherRepoD(t, b, "waiter", filepath.Join(b.tmp, "no-hold"))
	first := exec.Command(b.bin, "build", "--workspace", "ws")
	first.Dir, first.Env = b.repo, b.envList()
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	ssotWaitRanD(t, b, "killed-build")
	second := exec.Command(b.bin, "build", "--workspace", "ws")
	second.Dir, second.Env = other, b.envList()
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Process.Kill() })
	ssotInLineD(t, b, second.Process.Pid)
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	ended := make(chan error, 1)
	go func() { ended <- second.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("the build already in line, after the holder was killed: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("a killed holder stranded the lane")
	}
	if code, doc := gateJSON(t, b, "status", "--folder", b.repo, "--json"); code != 0 || len(doc["running"].([]any)) != 0 {
		t.Fatalf("a killed run still holds its folder: %d %v", code, doc)
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("the killed build asked again: %d %s %s", code, out, errOut)
	}
}

// LR10-6
func TestSSOTEveryStaticFailureIsNamedByOneRequest(t *testing.T) {
	b := newBox(t)
	b.write(".cargo/config.toml", "[build]\nrustc-wrapper = \"sccache\"\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
	b.write("scripts/dist.sh", "cp target/release/app dist/\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "first", "cmd": stepCmd("fail", "1")},
		{"id": "second", "cmd": stepCmd("fail", "2")},
		{"id": "third", "cmd": stepCmd("check", b.ledger, "third")}}})
	b.commit("five things wrong")
	code, doc := gateJSON(t, b, "preflight", "--json")
	rows := checkRows(doc)
	if code != 1 || rows["first"]["status"] != "fail" || rows["second"]["status"] != "fail" || rows["third"]["status"] != "pass" || rows["standard"]["status"] != "fail" {
		t.Fatalf("not every check was answered at once: %d %v", code, rows)
	}
	log := readText(t, rows["standard"]["log"].(string))
	for _, rule := range []string{"W1 ", "P6 ", "R3 "} {
		if !strings.Contains(log, rule) {
			t.Errorf("the standard did not name %s with the others:\n%s", rule, log)
		}
	}
}

// LR16.3-b1
func TestSSOTEveryMissingCIInputIsNamedBeforeAnythingRuns(t *testing.T) {
	s := newStage4Box(t)
	s.write(".github/workflows/ci.yml", "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        required: true\njobs: {}\n")
	s.commit("a workflow that lacks two inputs")
	code, doc := gateJSON(t, s.envBox, "ci", "--workspace", "ws", "--json")
	why, _ := doc["error"].(string)
	if code != 2 || !strings.Contains(why, "expected_sha") || !strings.Contains(why, "expected_tree") {
		t.Fatalf("not both missing seams in one refusal: %d %v", code, doc)
	}
	if s.ran("preflight") || s.ran("b") || s.ran("build") || s.dispatches() != 0 {
		t.Fatalf("something ran before the refusal: %v", s.ledgerEvents(""))
	}
}

// LR16.3-b2 LR17A-4
func TestSSOTStoredKeepsCheckedBuiltAndTestedApart(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"flag.txt"},
		"build": []map[string]any{{"cmd": stepCmd("made", "out.txt", "built"), "outputs": []string{"out.txt"}}},
		"tests": []string{stepCmd("check", b.ledger, "t", "flag.txt")}}}})
	b.write("flag.txt", "good\n")
	b.commit("a commit")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	if code, doc := ssotStoredD(t, b, "--to", "build"); code == 0 || doc["class_a"] != "pass" || doc["build_status"] != "missing" || doc["tests_status"] != "missing" {
		t.Fatalf("a commit that was only checked: %d %v", code, doc)
	}
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("the build: %d %s %s", code, out, errOut)
	}
	if code, doc := ssotStoredD(t, b, "--to", "build"); code != 0 || doc["build_status"] != "pass" || doc["tests_status"] != "pass" {
		t.Fatalf("a built and tested commit: %d %v", code, doc)
	}
	b.write("flag.txt", "BAD\n")
	b.commit("a commit whose test fails")
	b.gate("build", "--workspace", "app")
	if code, doc := ssotStoredD(t, b, "--to", "build"); code != 2 || doc["tests_status"] != "fail" {
		t.Fatalf("built but not proven: %d %v", code, doc)
	}
}

// LR19N-2 S7.4-12
func TestSSOTStoredComparesOutcomeAndOutputIdentitiesNotCounts(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"build": []map[string]any{{"cmd": stepCmd("made", "a.txt", "A") + " && " + stepCmd("made", "b.txt", "B"), "outputs": []string{"a.txt", "b.txt"}}},
		"tests": []string{stepCmd("pass"), stepCmd("check", b.ledger, "two")}}}})
	sha := b.commit("two outputs and two tests")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("the build: %d %s %s", code, out, errOut)
	}
	path := filepath.Join(stageDir(t, b, sha), "test.json")
	good := []byte(readText(t, path))
	for name, change := range map[string]func(rows []any) []any{
		"one outcome twice, the other gone": func(rows []any) []any { rows[1].(map[string]any)["name"] = "test:1"; return rows },
		"a shorter list":                    func(rows []any) []any { return rows[:1] },
	} {
		var doc map[string]any
		if err := json.Unmarshal(good, &doc); err != nil {
			t.Fatal(err)
		}
		doc["outcomes"] = change(doc["outcomes"].([]any))
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if code, got := ssotStoredD(t, b, "--to", "build"); code != 2 || got["tests_status"] != "missing" {
			t.Fatalf("%s: %d %v", name, code, got)
		}
	}
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	code, doc := ssotStoredD(t, b, "--to", "build")
	if code != 0 {
		t.Fatalf("the record restored: %d %v", code, doc)
	}
	folder := doc["workspaces"].(map[string]any)["app"].(map[string]any)["stored"].([]any)[0].(map[string]any)["folder"].(string)
	for name, text := range map[string]string{"a.txt": "B", "b.txt": "A"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, doc := ssotStoredD(t, b, "--to", "build"); code == 0 || !strings.Contains(ssotNotStoredD(doc, "app"), "build:1") {
		t.Fatalf("swapped outputs are still admitted: %d %v", code, doc)
	}
}

// LR10-5 S7.4-4
func TestSSOTStepsAndTestsOfAnotherSystemAreNeverRequired(t *testing.T) {
	b := newBox(t)
	other := map[string]string{"linux": "windows", "darwin": "windows", "windows": "linux"}[runtime.GOOS]
	foreign := map[string]any{"cmd": stepCmd("fail", "1"), "systems": []string{other}}
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"b": []any{stepCmd("pass"), foreign}, "tests": []any{stepCmd("pass"), foreign}}}})
	b.commit("steps for another system")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("a step of %s ran here: %d %s %s", other, code, out, errOut)
	}
	if code, doc := ssotStoredD(t, b, "--to", "build"); code != 0 || doc["tests_status"] != "pass" {
		t.Fatalf("admission asks for a test that cannot run here: %d %v", code, doc)
	}
}

// S12.4-2
func TestSSOTANewerGateReadsTheOlderGatesPreflight(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "counted", "cmd": stepCmd("check", b.ledger, "counted"), "reads": []string{"src.txt"}}}})
	b.commit("a check")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("the older gate: %d %v", code, doc)
	}
	b.bin = gateAltBin // the same gate under another version
	// Its own rules it asks again (L36); a check of the repository's stays passed.
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || doc["schema"] != "rustright.preflight/1" || checkRows(doc)["counted"]["cached"] != true || len(b.ledgerEvents("check")) != 1 {
		t.Fatalf("an upgrade broke a successful preflight: %d %v", code, doc)
	}
}

// S12.4-8
func TestSSOTAHelperAStepLeavesRunningIsEnded(t *testing.T) {
	b := newBox(t)
	pidFile := filepath.Join(b.tmp, "helper.pid")
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"package": []string{stepCmd("spawn", pidFile, "300")}}}})
	b.commit("a package step that leaves a helper")
	if code, out, errOut := b.gate("build", "--workspace", "app", "--to", "package"); code != 0 {
		t.Fatalf("the build: %d %s %s", code, out, errOut)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(readText(t, pidFile)))
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
			t.Fatalf("helper %d outlived its step", pid)
		}
	}
}

// LR10-1 LR19N-4
func TestSSOTInstallingReportsOnlyWhatIsReallyInstalled(t *testing.T) {
	b := newBox(t)
	dst := filepath.Join(b.tmp, "installed", "gate"+exeExt)
	if code, out, errOut := b.gate("version", "--install-bin", "--to", dst); code != 0 || fileSHA(t, dst) != fileSHA(t, gateBin) {
		t.Fatalf("the install: %d %s %s", code, out, errOut)
	}
	blocker := filepath.Join(b.tmp, "a-file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := b.gate("version", "--install-bin", "--to", filepath.Join(blocker, "gate"+exeExt)); code == 0 || strings.Contains(out, "simple-gate") {
		t.Fatalf("an install that failed reads as done: %d %s", code, out)
	}
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("hold", hold)}}})
	b.commit("a check that waits")
	id := detached(t, b, "preflight")
	running := exec.Command(dst, "wait", id, "--timeout", "2400") // the installed program is in use while it is replaced
	running.Dir, running.Env = b.repo, b.envList()
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	b.bin = gateAltBin
	if code, out, errOut := b.gate("version", "--install-bin", "--to", dst); code != 0 {
		t.Fatalf("replacing a running install: %d %s %s", code, out, errOut)
	}
	_ = os.Remove(hold)
	if err := running.Wait(); err != nil {
		t.Fatalf("the program that was running: %v", err)
	}
	b.bin = dst
	if code, out, _ := b.gate("version"); code != 0 || !strings.HasPrefix(out, "simple-gate 9.9.9 ") {
		t.Fatalf("the installed program is not the one installed last: %d %q", code, out)
	}
	if left, _ := filepath.Glob(dst + ".tmp.*"); len(left) != 0 {
		t.Fatalf("the install left files behind: %v", left)
	}
}

// LR10-3
func TestSSOTAnExecutableModeIsPartOfTheCommitOnEverySystem(t *testing.T) {
	b := newBox(t)
	b.write("tool.sh", "#!/bin/sh\necho hi\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "reads", "cmd": stepCmd("pass"), "reads": []string{"tool.sh"}}}})
	b.commit("a plain file")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	if err := os.Chmod(filepath.Join(b.repo, "tool.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.git("update-index", "--chmod=+x", "tool.sh")
	sha := b.commit("only the mode changes")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || doc["tree"] != b.git("rev-parse", sha+"^{tree}") || checkRows(doc)["reads"]["cached"] != false {
		t.Fatalf("the committed mode is not what was checked: %d %v", code, doc)
	}
}

// ssotCrateD is a one-crate repository with a lock file.
func ssotCrateD(b *envBox) {
	b.write("Cargo.toml", "[package]\nname = \"gate_toy_ssot\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
}

// LR10-9
func TestSSOTATestStepCannotCompileOutsideTheLane(t *testing.T) {
	b := newBox(t)
	ssotCrateD(b)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
		"b": []string{stepCmd("pass")}, "tests": []string{"cargo build --release --locked --offline"}}}})
	sha := b.commit("a test step that compiles")
	code, out, errOut := b.gate("build", "--workspace", "app")
	if code == 0 || exists(filepath.Join(stageDir(t, b, sha), "test.json")) && readResult(t, stageDir(t, b, sha), "test")["status"] == "pass" {
		t.Fatalf("a test step compiled with no compile lane: %d %s %s", code, out, errOut)
	}
}

// L297: what a build step left unbuilt would be compiled by the test step, beside another repository's compile. A built test program runs.
func TestATestStepThatMustCompileIsRefusedAndOneThatNeedNotPasses(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	ssotCrateD(b)
	const test = "cargo test --release --locked --offline --lib --bins --tests"
	plan := func(build ...string) {
		b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
			"b": build, "tests": []string{test}}}})
	}
	plan("cargo build --release --locked --offline")
	b.commit("the tests are not built")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 1 || !strings.Contains(out+errOut, "a test step compiles no Rust") {
		t.Fatalf("a test step that has to compile: %d %s %s", code, out, errOut)
	}
	plan("cargo build --release --locked --offline", test+" --no-run")
	b.commit("the tests are built")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("a test step with nothing left to compile: %d %s %s", code, out, errOut)
	}
}

// LR17A-9
func TestSSOTPreflightRefusesACompileHoweverItIsSpelled(t *testing.T) {
	b := newBox(t)
	ssotCrateD(b)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "indirect", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
		"cmd": stepCmd("run", "cargo", "b", "--release", "--locked", "--offline")}}})
	b.commit("a compile behind a script and an alias")
	code, doc := gateJSON(t, b, "preflight", "--json")
	row := checkRows(doc)["indirect"]
	if code != 1 || row["status"] != "fail" || !strings.Contains(readText(t, row["log"].(string)), "preflight compiles no Rust") {
		t.Fatalf("a compile the command's text hides went through: %d %v", code, row)
	}
}

// LR17A-6
func TestSSOTTheStandardReadsEverySpellingCargoReads(t *testing.T) {
	t.Parallel()
	const head = "[package]\nname = \"std_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n"
	for name, tc := range map[string]struct{ file, text string }{
		"no spaces around =":  {"Cargo.toml", head + "[profile.release]\nstrip=\"symbols\"\n"},
		"a trailing comment":  {"Cargo.toml", head + "[profile.release]\nstrip = \"symbols\" # small\n"},
		"a literal string":    {"Cargo.toml", head + "[profile.release]\nstrip = 'symbols'\n"},
		"a literal toolchain": {"rust-toolchain.toml", "[toolchain]\nchannel = '1.100.1'\ncomponents = ['rustfmt', 'clippy']\n"},
	} {
		name, tc := name, tc
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			standardApp(b)
			b.write(tc.file, tc.text)
			b.git("add", "-A")
			b.git("commit", "-q", "-m", name)
			if code, out, errOut := b.gate("standard"); code != 0 {
				t.Fatalf("the same manifest in another spelling is refused: %d\n%s%s", code, out, errOut)
			}
		})
	}
}
