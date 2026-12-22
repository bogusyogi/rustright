package e2e_test

import (
	"encoding/json"
	"fmt"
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

// ssot2UntilB polls until ok, under the harness's hang guard.
func ssot2UntilB(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(hangGuard); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

// ssot2LaneB is a box with one Cargo-lane workspace whose build step notes "built" and then waits while hold is there.
func ssot2LaneB(t *testing.T, b *envBox, hold string, timeoutS int) {
	t.Helper()
	b.write("src.txt", "x\n")
	standardStub(b.write)
	ws := map[string]any{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass", "cargo")}, // only what may compile Rust takes the lane
		"build": []string{stepCmd("check", b.ledger, "built") + " && " + stepCmd("hold", hold)}}
	if timeoutS > 0 {
		ws["timeout_s"] = timeoutS
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{ws}})
	b.commit("a build in the compile lane")
}

func ssot2SaysB(t *testing.T, b *envBox, id, text string) bool {
	t.Helper()
	log, _ := os.ReadFile(fmt.Sprint(runStatusOf(t, b, id)["log"]))
	return strings.Contains(string(log), text)
}

func ssot2NamedB(b *envBox, name string) (n int) {
	for _, ev := range b.ledgerEvents("check") {
		if ev["name"] == name {
			n++
		}
	}
	return n
}

// ssot2RanB is the build steps of a workspace that ran (a reused step has no seconds).
func ssot2RanB(t *testing.T, b *envBox, sha, ws string) (names []string) {
	t.Helper()
	space := readResult(t, stageDir(t, b, sha), "build")["workspaces"].(map[string]any)[ws].(map[string]any)
	for _, s := range space["steps"].([]any) {
		if step := s.(map[string]any); step["seconds"] != nil {
			names = append(names, step["name"].(string))
		}
	}
	return names
}

// L96
func TestSSOTWaitingInTheCompileLaneStopsNoJob(t *testing.T) {
	first := newBox(t)
	hold := first.held(filepath.Join(first.tmp, "hold"))
	ssot2LaneB(t, first, hold, 0)
	ahead := detached(t, first, "build", "--workspace", "ws")
	ssot2UntilB(t, "the first build holds the lane", func() bool { return ssot2NamedB(first, "built") == 1 })

	second := newBox(t)
	ssot2LaneB(t, second, filepath.Join(second.tmp, "no-hold"), 5)
	waiting := detached(t, second, "build", "--workspace", "ws")
	ssot2UntilB(t, "the second build waits in line", func() bool { return ssot2SaysB(t, second, waiting, "waiting for the machine's compile lane") })
	time.Sleep(7 * time.Second) // longer than the second workspace's whole time cap
	if state := runStatusOf(t, second, waiting)["state"]; state != "running" {
		t.Fatalf("a build was ended for waiting in line: %v", state)
	}
	_ = os.Remove(hold)
	for b, id := range map[*envBox]string{first: ahead, second: waiting} {
		if code, out, errOut := b.gate("wait", id, "--timeout", "1800"); code != 0 {
			t.Fatalf("a build that waited its turn did not pass: %d %s %s", code, out, errOut)
		}
	}
}

// L97
func TestSSOTNoPackageRunsAfterAFailure(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ check, test string }{
		"a failing check":     {stepCmd("fail", "1"), stepCmd("pass")},
		"a failing unit test": {stepCmd("pass"), stepCmd("fail", "1")},
	} {
		name, c := name, c
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.write("src.txt", "x\n")
			b.write("qualification-gate/src/main.go", "package main\n") // R5: only the gate itself and RightKit declare package steps
			b.writeConfig(map[string]any{
				"checks": []map[string]any{{"id": "fast", "cmd": c.check}},
				"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
					"package": []string{stepCmd("check", b.ledger, "packaged")}, "tests": []string{c.test}}},
			})
			b.commit(name)
			if code, out, errOut := b.gate("build", "--workspace", "app", "--to", "package", "--json"); code != 1 {
				t.Fatalf("%s: exit %d %s %s", name, code, out, errOut)
			}
			if n := ssot2NamedB(b, "packaged"); n != 0 {
				t.Fatalf("%s: the package command started %d times", name, n)
			}
		})
	}
}

// L98
func TestSSOTACancelledRunKeepsOneResultWithItsReason(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("check", b.ledger, "started") + " && " + stepCmd("hold", hold)}}})
	b.commit("a check that waits")
	id := detached(t, b, "preflight")
	ssot2UntilB(t, "the check runs", func() bool { return ssot2NamedB(b, "started") == 1 })
	if code, out, errOut := b.gate("cancel", id); code != 0 {
		t.Fatalf("gate cancel: %d %s %s", code, out, errOut)
	}
	doc := runStatusOf(t, b, id)
	if doc["state"] != "cancelled" || doc["exit_code"] != float64(2) || doc["finished_at"] == nil {
		t.Fatalf("a cancelled run has no terminal record: %v", doc)
	}
	if why, _ := doc["reason"].(string); !strings.Contains(why, "cancel") {
		t.Fatalf("a cancelled run does not say why it ended: %v", doc)
	}
	if again := runStatusOf(t, b, id); again["finished_at"] != doc["finished_at"] || again["state"] != doc["state"] {
		t.Fatalf("the result changed on a second read: %v then %v", doc, again)
	}
}

// L124 L98
func TestSSOTCancellingAnActiveBuildGivesTheLaneToTheNext(t *testing.T) {
	first := newBox(t)
	hold := first.held(filepath.Join(first.tmp, "hold"))
	ssot2LaneB(t, first, hold, 0)
	active := detached(t, first, "build", "--workspace", "ws")
	ssot2UntilB(t, "the first build holds the lane", func() bool { return ssot2NamedB(first, "built") == 1 })

	second := newBox(t)
	ssot2LaneB(t, second, filepath.Join(second.tmp, "no-hold"), 0)
	next := detached(t, second, "build", "--workspace", "ws")
	ssot2UntilB(t, "the second build waits in line", func() bool { return ssot2SaysB(t, second, next, "waiting for the machine's compile lane") })
	if code, out, errOut := first.gate("cancel", active); code != 0 {
		t.Fatalf("gate cancel: %d %s %s", code, out, errOut)
	}
	// the first build's hold is never removed: only the cancel can free the lane
	if code, out, errOut := second.gate("wait", next, "--timeout", "1800"); code != 0 {
		t.Fatalf("the next build did not get the lane a cancelled one held: %d %s %s", code, out, errOut)
	}
}

// L102
func TestSSOTStepsAndWorkspacesOfAnotherSystemAreNeverScheduled(t *testing.T) {
	b := newBox(t)
	other := map[string]string{"linux": "windows", "darwin": "windows", "windows": "linux"}[runtime.GOOS]
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{
		{"id": "here", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
			"build": []any{map[string]any{"cmd": stepCmd("check", b.ledger, "foreign-step"), "systems": []string{other}}, stepCmd("check", b.ledger, "native-step")}},
		{"id": "there", "dir": ".", "reads": []string{"src.txt"}, "systems": []string{other}, "b": []string{stepCmd("check", b.ledger, "foreign-workspace")}},
	}})
	b.commit("work of two systems")
	if code, doc := gateJSON(t, b, "build", "--workspace", "here", "--json"); code != 0 {
		t.Fatalf("this system's workspace: %d %v", code, doc)
	}
	if code, out, errOut := b.gate("build", "--workspace", "there", "--json"); code != 2 {
		t.Fatalf("a workspace of %s was not refused: %d %s %s", other, code, out, errOut)
	}
	if ssot2NamedB(b, "native-step") != 1 || ssot2NamedB(b, "foreign-step") != 0 || ssot2NamedB(b, "foreign-workspace") != 0 {
		t.Fatalf("work of %s was scheduled: %v", other, b.ledgerEvents("check"))
	}
}

// L105
func TestSSOTEveryCheapFailureIsNamedBeforeAnythingCompiles(t *testing.T) {
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"ssot_seeded\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.dev]\nopt-level = 1\n")
	b.write("Cargo.lock", "version = 4\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "first", "cmd": stepCmd("fail", "1")}, {"id": "second", "cmd": stepCmd("fail", "3")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src"},
			"b": []string{stepCmd("check", b.ledger, "compiled")}}},
	})
	b.commit("three independent faults")
	code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json")
	if code != 1 {
		t.Fatalf("a build over three faults: %d %v", code, doc)
	}
	rows := checkRows(readResult(t, stageDir(t, b, b.git("rev-parse", "HEAD")), "preflight"))
	for _, id := range []string{"first", "second", "standard"} {
		if rows[id] == nil || rows[id]["status"] != "fail" {
			t.Fatalf("the fault %q was not named with the others: %v", id, rows)
		}
	}
	if ssot2NamedB(b, "compiled") != 0 {
		t.Fatal("a compile step started before the cheap failures were reported")
	}
}

// L111
func TestSSOTAnUnreadableRunRecordIsNamedAndNotCalledRunning(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "good", "cmd": stepCmd("pass")}}})
	b.commit("a passing check")
	id := detached(t, b, "preflight")
	if code, out, errOut := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("wait: %d %s %s", code, out, errOut)
	}
	record := filepath.Join(b.home, "runs", id+".json")
	if err := os.WriteFile(record, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, errOut := b.gate("status", id)
	if said := out + errOut; !strings.Contains(said, id+".json") || strings.Contains(said, ": running") {
		t.Fatalf("a corrupt run record is not named, or is called running: %s", said)
	}
}

// L113
func TestSSOTWaitWithholdsAnAnswerWhileTheRunStillHoldsItsLock(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("check", b.ledger, "started") + " && " + stepCmd("hold", hold)}}})
	b.commit("a check that waits")
	id := detached(t, b, "preflight")
	ssot2UntilB(t, "the check runs", func() bool { return ssot2NamedB(b, "started") == 1 })
	rec := runStatusOf(t, b, id)
	rec["state"], rec["status"], rec["exit_code"] = "pass", "pass", 0 // success written while the runner lives and holds its lock
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(b.home, "runs", id+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := b.gate("wait", id, "--timeout", "2")
	_ = os.Remove(hold)
	if code != 4 {
		t.Fatalf("wait answered %d while the run still held its lock: %s %s", code, out, errOut)
	}
}

// L116
func TestSSOTAResultThatCannotBeWrittenIsNoPass(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}}}})
	sha := b.commit("a build")
	blocked := filepath.Join(stageDir(t, b, sha), "build.json")
	if err := os.MkdirAll(filepath.Join(blocked, "in-the-way"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := b.gate("build", "--workspace", "app", "--json"); code == 0 {
		t.Fatalf("a build whose result was never written is a pass: %s %s", out, errOut)
	}
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := b.gate("build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the failed write left ownership behind: %d %s %s", code, out, errOut)
	}
}

// L119
func TestSSOTReportsAndDebugFilesLeftInTheTargetDoNotSpoilARepeat(t *testing.T) {
	b := stageBuildBox(t)
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the build: %d %v", code, doc)
	}
	sha := b.git("rev-parse", "HEAD")
	out := filepath.Join(b.home, "builds", stageKey(t, b), "out", "app")
	if !exists(out) {
		t.Fatalf("no target folder at %s", out)
	}
	for _, rel := range []string{"cargo-timings/cargo-timing.html", "release/deps/stage3.stage3.0.rcgu.dwo", "release/stage3.dSYM/Contents/Info.plist"} {
		at := filepath.Join(out, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(time.Now().String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the repeat: %d %v", code, doc)
	}
	if ran := ssot2RanB(t, b, sha, "app"); len(ran) != 0 {
		t.Fatalf("an unchanged repeat built again: %v", ran)
	}
}

// L120
func TestSSOTAReusedBuildIsMarkedAsUsedToday(t *testing.T) {
	b := stageBuildBox(t)
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the build: %d %v", code, doc)
	}
	_, out, _ := b.gate("stored", "--to", "build")
	var doc struct {
		Workspaces map[string]struct{ Stored []struct{ Folder string } }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Workspaces["app"].Stored) == 0 {
		t.Fatalf("nothing stored: %v %s", err, out)
	}
	folder := doc.Workspaces["app"].Stored[0].Folder
	old := time.Now().Add(-90 * 24 * time.Hour)
	for _, at := range []string{folder, folder + ".sums.json"} {
		if err := os.Chtimes(at, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the repeat: %d %v", code, doc)
	}
	for _, at := range []string{folder, folder + ".sums.json"} {
		if info, err := os.Stat(at); err != nil || time.Since(info.ModTime()) > time.Hour {
			t.Fatalf("a reused build was not marked as used: %s %v", at, err)
		}
	}
}

// L121
func TestSSOTANewTagRerunsOnlyWhatReadsTags(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	ws := func(id, cmd string) map[string]any {
		return map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "build": []string{cmd}}
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{
		ws("tagged", "git describe --tags --always && "+stepCmd("check", b.ledger, "tagged")), ws("plain", stepCmd("check", b.ledger, "plain"))}})
	b.commit("one workspace reads tags")
	build := func() {
		t.Helper()
		if code, doc := gateJSON(t, b, "build", "--workspace", "tagged", "--workspace", "plain", "--json"); code != 0 {
			t.Fatalf("the build: %d %v", code, doc)
		}
	}
	build()
	build()
	if ssot2NamedB(b, "tagged") != 1 || ssot2NamedB(b, "plain") != 1 {
		t.Fatalf("an unchanged repeat ran: %v", b.ledgerEvents("check"))
	}
	b.git("tag", "v1")
	build()
	if ssot2NamedB(b, "tagged") != 2 || ssot2NamedB(b, "plain") != 1 {
		t.Fatalf("after a new tag: %v", b.ledgerEvents("check"))
	}
}

// L123
func TestSSOTTheCallerCannotRaiseTheCoreShare(t *testing.T) {
	t.Parallel()
	for _, asked := range []string{"NaN", "100000"} {
		asked := asked
		t.Run(asked, func(t *testing.T) {
			b := newBox(t)
			delete(b.env, "GITHUB_ACTIONS") // the hosted runner's own policy is every core
			b.env["CARGO_BUILD_JOBS"], b.env["GATE_JOBS"] = asked, asked
			b.write("src.txt", "x\n")
			b.writeConfig(map[string]any{"env": []string{"CARGO_BUILD_JOBS", "GATE_JOBS"},
				"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
					"b": []string{stepCmd("envdump", b.ledger, "step", "CARGO_BUILD_JOBS", "GATE_JOBS")}}}})
			b.commit("a step that shows its share")
			if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
				t.Fatalf("the build: %d %v", code, doc)
			}
			seen := b.ledgerEvents("env")
			if len(seen) != 1 {
				t.Fatalf("the step's environment: %v", seen)
			}
			want := strconv.Itoa(max(1, runtime.NumCPU()*8/10))
			got := seen[0]["env"].(map[string]any)
			if got["CARGO_BUILD_JOBS"] != want || got["GATE_JOBS"] != want {
				t.Fatalf("the caller's share %q reached a step: %v, want %s", asked, got, want)
			}
		})
	}
}

// L125
func TestSSOTAnEditingCheckIsNamedAndItsSiblingsKeepTheirPass(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "editor", "cmd": stepCmd("sleep", "3") + " && " + stepCmd("edit", "src.txt", "changed"), "reads": []string{"src.txt"}},
		{"id": "sibling", "cmd": stepCmd("check", b.ledger, "sibling"), "reads": []string{"src.txt"}}}})
	b.commit("one check edits")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if n := ssot2NamedB(b, "sibling"); n != 1 {
		t.Fatalf("the sibling ran %d times", n)
	}
	rows := checkRows(doc)
	if code != 1 || rows["editor"]["status"] != "fail" || rows["sibling"]["status"] != "pass" {
		t.Fatalf("the editing check is not told apart from its sibling: %d %v", code, rows)
	}
}

// L126
func TestSSOTAChangedPackageCommandDoesNotRerunTests(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.write("qualification-gate/src/main.go", "package main\n") // R5
	config := func(packaged string) {
		b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
			"b": []string{stepCmd("pass")}, "package": []string{stepCmd("check", b.ledger, packaged)}, "tests": []string{stepCmd("check", b.ledger, "tested")}}}})
		b.commit(packaged)
		if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--to", "package", "--json"); code != 0 {
			t.Fatalf("%s: %d %v", packaged, code, doc)
		}
	}
	config("first-package")
	config("second-package")
	if ssot2NamedB(b, "second-package") != 1 || ssot2NamedB(b, "tested") != 1 {
		t.Fatalf("a package command's change: %v", b.ledgerEvents("check"))
	}
}

// L129
func TestSSOTAMissingGeneratedOutputNamesItsPathAndOwner(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
		"build": []any{map[string]any{"cmd": stepCmd("pass"), "outputs": []string{"gen/out.txt"}}}}}})
	b.commit("a generate step that makes nothing")
	code, out, errOut := b.gate("build", "--workspace", "app")
	if code != 1 || !strings.Contains(out, "workspace app: fail") || !strings.Contains(out, "build:1") ||
		!strings.Contains(out, "declared output is missing: gen/out.txt") {
		t.Fatalf("the missing output is not traced to its path and step: %d %s %s", code, out, errOut)
	}
}

// L130
func TestSSOTAGateInstalledElsewhereReusesEveryStep(t *testing.T) {
	b := stageBuildBox(t)
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the build: %d %v", code, doc)
	}
	b.bin = gateAltBin // another path and another version
	if _, out, _ := b.gate("version"); !strings.Contains(out, "9.9.9") {
		t.Fatalf("not the other gate: %s", out)
	}
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the other gate's build: %d %v", code, doc)
	}
	if ran := ssot2RanB(t, b, b.git("rev-parse", "HEAD"), "app"); len(ran) != 0 {
		t.Fatalf("replacing the gate invalidated work: %v", ran)
	}
}

// L134
func TestSSOTAProfileChangedInANestedManifestIsRefusedByName(t *testing.T) {
	b := newBox(t)
	manifest := func(name, extra string) string {
		return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n" + extra
	}
	var spaces []map[string]any
	for _, dir := range []string{"a", "b"} {
		b.write(dir+"/Cargo.toml", manifest("ssot_"+dir, ""))
		b.write(dir+"/Cargo.lock", "version = 4\n")
		b.write(dir+"/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		spaces = append(spaces, map[string]any{"id": dir, "dir": dir, "kind": "cargo", "reads": []string{dir}, "b": []string{stepCmd("pass")}})
	}
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	b.writeConfig(map[string]any{"workspaces": spaces})
	b.commit("two nested roots with one profile")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("the same profile in both: %d %v", code, doc)
	}
	b.write("b/Cargo.toml", manifest("ssot_b", "lto = true\n"))
	b.commit("one nested profile diverges")
	if code, out, errOut := b.gate("standard"); code != 1 || !strings.Contains(out, "P1 b/Cargo.toml") {
		t.Fatalf("the diverged manifest is not named: %d %s %s", code, out, errOut)
	}
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 1 || checkRows(doc)["standard"]["status"] != "fail" {
		t.Fatalf("preflight admitted a diverged profile: %d %v", code, doc)
	}
}

// L138
func TestSSOTAnOmittedSetupOutputIsNamedBeforeWork(t *testing.T) {
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"ssot_setup\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("Cargo.lock", "version = 4\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=dist/index.html\");\n}\n")
	b.write(".gitignore", "dist/\ntarget/\n")
	config := func(outputs []string) {
		setup := map[string]any{"cmd": stepCmd("edit", "dist/index.html", "page"), "reads": []string{"src"}}
		if outputs != nil {
			setup["outputs"] = outputs
		}
		b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"src"},
			"setup": []any{setup}, "b": []string{stepCmd("check", b.ledger, "compiled")}}}})
	}
	config([]string{"dist"})
	b.commit("setup declares what it makes")
	if code, out, errOut := b.gate("standard"); code != 0 {
		t.Fatalf("a declared setup output: %d %s %s", code, out, errOut)
	}
	config(nil)
	b.commit("the declaration is gone")
	if code, out, errOut := b.gate("standard"); code != 1 || !strings.Contains(out, "dist/index.html") {
		t.Fatalf("the missing declaration is not named: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := b.gate("build", "--workspace", "app", "--json"); code != 1 || ssot2NamedB(b, "compiled") != 0 {
		t.Fatalf("work started over a missing declaration: %d %s %s", code, out, errOut)
	}
}

// L144
func TestSSOTRepeatedGoWorkReusesItsOwnCache(t *testing.T) {
	b := newBox(t)
	delete(b.env, "GOCACHE")
	delete(b.env, "GOFLAGS")
	b.write("go.mod", "module example.org/ssotgo\n\ngo 1.21\n")
	b.write("lib/lib.go", "package lib\n\nfunc One() int { return 1 }\n")
	main := "package main\n\nimport \"example.org/ssotgo/lib\"\n\nfunc main() { println(lib.One()) }\n"
	b.write("main.go", main)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "tool", "dir": ".", "kind": "go", "toolchain": goToolchain(t),
		"reads": []string{"go.mod", "main.go", "lib"}, "build": []string{"go build -v ./..."}}}})
	seen := map[string]bool{}
	compiled := func() []string {
		t.Helper()
		if code, doc := gateJSON(t, b, "build", "--workspace", "tool", "--json"); code != 0 {
			t.Fatalf("the Go build: %d %v", code, doc)
		}
		logs, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "*build-1.log"))
		for _, log := range logs {
			if !seen[log] {
				seen[log] = true
				return strings.Split(strings.ReplaceAll(readText(t, log), "\r\n", "\n"), "\n")
			}
		}
		t.Fatalf("the build step did not run: %v", logs)
		return nil
	}
	b.commit("a Go module")
	if first := compiled(); !slices.Contains(first, "example.org/ssotgo/lib") {
		t.Fatalf("the first build did not compile the library: %q", first)
	}
	b.write("main.go", "// edited\n"+main)
	b.commit("only the program changes")
	if second := compiled(); slices.Contains(second, "example.org/ssotgo/lib") {
		t.Fatalf("an unchanged Go package was compiled again: %q", second)
	}
	if !exists(filepath.Join(b.home, "go-build")) {
		t.Fatal("no Go cache of its own beside the Rust folders")
	}
}

// L147
func TestSSOTAnotherGateHomesStandInsAreNeverReached(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	shims := filepath.Join(b.tmp, "other-home", "bin", "native")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(testStepBin) // run as rustc -vV it exits 2
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rustc", "cargo"} {
		if err := os.WriteFile(filepath.Join(shims, name+exeExt), raw, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env["PATH"] = shims + string(os.PathListSeparator) + b.env["PATH"]
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "tool", "cmd": "rustc -vV && cargo -V"}}})
	b.commit("a check that asks the tools")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 {
		log, _ := os.ReadFile(fmt.Sprint(checkRows(doc)["tool"]["log"]))
		t.Fatalf("a check reached another gate's stand-in: %d %s", code, log)
	}
}

// L148
func TestSSOTCleanupLeavesAProcessItDidNotStart(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("check", b.ledger, "started") + " && " + stepCmd("hold", hold)}}})
	b.commit("a check that waits")
	bystander := detached(t, b, "preflight") // a live process that leads a group of its own
	ssot2UntilB(t, "the bystander runs", func() bool { return ssot2NamedB(b, "started") == 1 })
	pid := int(runStatusOf(t, b, bystander)["pid"].(float64))

	dead := "ssot-dead-run"
	raw, _ := json.Marshal(map[string]any{"run_id": dead, "route": "preflight", "state": "running", "status": "running", "pid": 999999,
		"started_at": "2000-01-01T00:00:00Z"})
	steps := strconv.Itoa(pid) + " Thu Jan  1 00:00:00 1970\n" // the number was recorded for a process of another boot
	for name, data := range map[string][]byte{dead + ".json": raw, dead + ".steps": []byte(steps)} {
		if err := os.WriteFile(filepath.Join(b.home, "runs", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if doc := runStatusOf(t, b, dead); doc["state"] != "cancelled" {
		t.Fatalf("the dead run was not cleaned up: %v", doc)
	}
	time.Sleep(500 * time.Millisecond)
	if !pidAlive(pid) || runStatusOf(t, b, bystander)["state"] != "running" {
		t.Fatal("cleanup ended a process it did not start")
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("wait", bystander, "--timeout", "2400"); code != 0 {
		t.Fatalf("the bystander: %d %s %s", code, out, errOut)
	}
}

// L149
func TestSSOTWideCommandsResponseFilesDoctestsAndGeneratedRecords(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"ssot_shapes\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n    let out = std::env::var(\"OUT_DIR\").unwrap();\n"+
		"    std::fs::write(out + \"/made.rs\", \"pub fn made() -> u32 { 7 }\").unwrap();\n}\n")
	b.write("src/lib.rs", "//! ```\n//! assert_eq!(ssot_shapes::made(), 7);\n//! ```\ninclude!(concat!(env!(\"OUT_DIR\"), \"/made.rs\"));\n\n"+
		"#[cfg(test)]\nmod tests {\n    #[test]\n    fn generated() {\n        assert_eq!(super::made(), 7);\n    }\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	wide := []string{"generated"}
	for i := 0; i < 400; i++ {
		wide = append(wide, fmt.Sprintf("no_such_test_%03d", i))
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "build.rs", "Cargo.toml", "Cargo.lock"},
		"b":     []string{"cargo test --workspace --locked --release --offline --no-run"},
		"tests": []string{"cargo test --workspace --locked --release --offline --lib -- " + strings.Join(wide, " ")}}}})
	b.commit("generated code, a doctest and a wide command")
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("the build: %d %v", code, doc)
	}
	logs, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "*test-1.log"))
	if len(logs) != 1 || !strings.Contains(readText(t, logs[0]), "1 passed") {
		t.Fatalf("the wide test command did not run its one test: %v", logs)
	}

	wrapper := either(runtime.GOOS == "windows", `"%RUSTC_WRAPPER%"`, `"$RUSTC_WRAPPER"`)
	b.write("asks.args", "-vV\n")
	b.write("compiles.args", "--crate-name\nfrom_a_response_file\n--crate-type\nlib\nsrc/lib.rs\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "asks", "cmd": wrapper + " rustc @asks.args"}, {"id": "compiles", "cmd": wrapper + " rustc @compiles.args"}}})
	b.commit("response files")
	code, doc := gateJSON(t, b, "preflight", "--json")
	rows := checkRows(doc)
	if code != 1 || rows["asks"]["status"] != "pass" || rows["compiles"]["status"] != "fail" ||
		!strings.Contains(readText(t, fmt.Sprint(rows["compiles"]["log"])), "from_a_response_file") {
		t.Fatalf("response files were not read: %d %v", code, rows)
	}
}

// L151
func TestSSOTTheNextRunRemovesProgramsADeadRunLeft(t *testing.T) {
	gone := exec.Command(testStepBin, "pass")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	left := func(owner int) string {
		dir, err := os.MkdirTemp("", "gate-e2e-bins-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if err := os.WriteFile(filepath.Join(dir, "owner"), []byte(strconv.Itoa(owner)), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dead, live := left(gone.Process.Pid), left(os.Getpid())
	sweepLeftPrograms()
	if exists(dead) || !exists(live) {
		t.Fatalf("dead owner's folder kept: %v; live owner's folder kept: %v", exists(dead), exists(live))
	}
}

// L152
func TestSSOTAReplacedToolInvalidatesAndAFailedProbeBlocks(t *testing.T) {
	b := newBox(t)
	tool := filepath.Join(b.tmp, "tool-version")
	says := func(version string) {
		if err := os.WriteFile(tool, []byte(version), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	says("tool 1")
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"fingerprints": []string{stepCmd("print", tool)},
		"checks": []map[string]any{{"id": "uses", "cmd": stepCmd("check", b.ledger, "uses"), "reads": []string{"src.txt"}}}})
	b.commit("a check keyed on a tool")
	preflight := func(want int) {
		t.Helper()
		if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || ssot2NamedB(b, "uses") != want {
			t.Fatalf("exit %d, %d runs, want %d: %v", code, ssot2NamedB(b, "uses"), want, doc)
		}
	}
	preflight(1)
	preflight(1)
	says("tool 2")
	preflight(2)
	if err := os.Remove(tool); err != nil {
		t.Fatal(err)
	}
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "fingerprint") {
		t.Fatalf("a failed probe did not block the request: %d %v", code, doc)
	}
}
