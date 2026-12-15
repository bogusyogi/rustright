package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// SSOT replay-a: end-to-end tests for failures whose only evidence was a unit test or one injected fault.

// ssotReplayABusyWorkspace is one workspace whose b step waits on a hold file and then records one "ws-b" event,
// with a per-file check, so that a pass kept only for the latest commit would refuse an older queued job.
func ssotReplayABusyWorkspace(b *envBox, hold string) {
	b.write("policy/mode", "ok\n")
	b.write("src/a.txt", "one\n")
	b.write("src/b.txt", "two\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "lint", "cmd": stepCmd("lint", b.ledger), "reads": []string{"src", "policy"}, "files": []string{"*.txt"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "src", "reads": []string{"src"},
			"b": []string{stepCmd("hold", hold), stepCmd("step", b.ledger, "ws-b", "a.txt")}}},
	})
	b.commit("first")
}

func ssotReplayAEdit(b *envBox, text, msg string) string {
	b.write("src/a.txt", text)
	return b.commit(msg)
}

// L75, L122: A owns the workspace (its step is running), B is asked and queues, C is checked while B waits. B must
// still run, once, after A has released the workspace.
func TestL75L122ASecondCommitQueuesBehindARunningJobAndRunsOnceAfterItWhateverIsCheckedMeanwhile(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "a-holds-the-workspace"))
	ssotReplayABusyWorkspace(b, hold)
	b.startServices()
	_, first := b.runJSON("b", "--workspace", "ws")
	if first["status"] != "queued" || len(jobIDs(first)) != 1 {
		t.Fatalf("the first request: %v", first)
	}
	a := jobIDs(first)[0]
	laneState(t, b, "running", a) // A owns the workspace: its step is running and held

	ssotReplayAEdit(b, "two\n", "B")
	code, second := b.runJSON("b", "--workspace", "ws")
	if code != 0 || second["status"] != "queued" || len(jobIDs(second)) != 1 || jobIDs(second)[0] == a {
		t.Fatalf("a second commit asked for while the first owns the workspace was not queued: %d %v", code, second)
	}
	bJob := jobIDs(second)[0]
	ssotReplayAEdit(b, "three\n", "C")
	if _, third := b.runJSON("check"); third["status"] != "pass" {
		t.Fatalf("the third commit's check: %v", third)
	}
	if state := ssotLifecycleJob(t, b, bJob); state["status"] != "queued" {
		t.Fatalf("reconnected to B after checking C: %v", state)
	}
	if res := jobResult(b, bJob); res != nil || !exists(filepath.Join(b.home, "queue", bJob+".json")) {
		t.Fatalf("the second job did not wait in the queue while the first held the workspace: %v", res)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	_, one := b.waitJobs(first)
	_, two := b.waitJobs(second)
	if one[0]["status"] != "pass" {
		t.Fatalf("the first job: %v", one[0])
	}
	if two[0]["status"] != "pass" {
		t.Fatalf("the job queued for the second commit, after the third was checked: %v", two[0])
	}
	if two[0]["started"].(float64) < one[0]["ended"].(float64) {
		t.Fatalf("the second job started at %v, before the first ended at %v", two[0]["started"], one[0]["ended"])
	}
	if n := len(b.ledgerEvents("step")); n != 2 {
		t.Fatalf("the build step ran %d times for two jobs: %v", n, stepLabels(b))
	}
	if left := queued(t, b); len(left) != 0 {
		t.Fatalf("the queue after both jobs: %v", left)
	}
}

// L24: the compile lane is the machine's. Two gates with homes of their own on one host (one cache folder) are two
// compile workloads: their real step intervals must not overlap.
func TestL24TwoGatesOnOneHostNeverCompileAtTheSameTime(t *testing.T) {
	one := newBox(t)
	two := newBox(t)
	two.env["XDG_CACHE_HOME"], two.env["LOCALAPPDATA"] = one.env["XDG_CACHE_HOME"], one.env["LOCALAPPDATA"]
	if runtime.GOOS == "darwin" {
		two.env["HOME"] = one.env["HOME"]
	}
	for _, b := range []*envBox{one, two} {
		b.write("ws/src.txt", "x\n")
		b.writeConfig(map[string]any{
			"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("step", b.ledger, "compile", "src.txt", "1.5")}}},
		})
		b.commit("a workspace whose compile takes a while")
		b.startServices()
	}
	_, askedOne := one.runJSON("b", "--workspace", "ws")
	_, askedTwo := two.runJSON("b", "--workspace", "ws")
	if code, results := one.waitJobs(askedOne); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first gate's job: %d %v", code, results)
	}
	if code, results := two.waitJobs(askedTwo); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the second gate's job: %d %v", code, results)
	}
	span := func(b *envBox) (float64, float64) {
		events := b.ledgerEvents("step")
		if len(events) != 1 {
			t.Fatalf("the compile step of a gate ran %d times: %v", len(events), events)
		}
		return events[0]["start"].(float64), events[0]["end"].(float64)
	}
	s1, e1 := span(one)
	s2, e2 := span(two)
	if e1-s1 < 1.4 || e2-s2 < 1.4 {
		t.Fatalf("a compile step did not take its time: %v-%v and %v-%v", s1, e1, s2, e2)
	}
	if s1 < e2 && s2 < e1 {
		t.Fatalf("two gates on one host compiled at the same time: %v-%v and %v-%v", s1, e1, s2, e2)
	}
}

// L121: the gate's copy of the commit keeps the repository's tags, so a step that asks git which tag it is at
// (a build script stamping a version) gets the answer it gets in a plain clone.
func TestL121TheGatesCopyKeepsTheTagsAStepAsksGitFor(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{"git describe --tags --exact-match"}}},
	})
	b.commit("a step that asks git for the tag")
	b.startServices()
	// the control: with no tag the step fails for that reason, so the step does ask git
	_, reply := b.runJSON("b", "--workspace", "ws")
	code, results := b.waitJobs(reply)
	last := results[0]["steps"].([]any)
	tail := fmt.Sprint(last[len(last)-1].(map[string]any)["tail"])
	if code == 0 || results[0]["status"] != "fail" || !strings.Contains(tail, "No names found") {
		t.Fatalf("the commit has no tag yet: %d %v", code, results[0])
	}
	b.git("tag", "-a", "v1.2.3", "-m", "release")
	_, reply = b.runJSON("b", "--workspace", "ws")
	code, results = b.waitJobs(reply)
	last = results[0]["steps"].([]any)
	logged, _ := os.ReadFile(fmt.Sprint(last[len(last)-1].(map[string]any)["log"]))
	tail = string(logged)
	if code != 0 || results[0]["status"] != "pass" || !strings.Contains(tail, "v1.2.3") {
		t.Fatalf("a step asking git for the tag in the gate's copy (it prints %q): %d %v", tail, code, results[0])
	}
}

// L127: a setup output may sit above the workspace folder inside the repository (a Tauri frontend above
// src-tauri) and the gate keeps it; one that climbs out of the repository is refused by name before anything runs.
func TestL127ASetupOutputAboveTheWorkspaceIsKeptAndOneOutsideTheRepositoryIsRefused(t *testing.T) {
	b := newBox(t)
	b.write("app/frontend.txt", "ui v1\n")
	b.write("app/src-tauri/main.txt", "one\n")
	config := func(out string) map[string]any {
		return map[string]any{
			"checks": []map[string]any{{"id": "ok", "reads": []string{"app"}, "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{
				"id": "tauri", "dir": "app/src-tauri", "reads": []string{"app"},
				"setup": []map[string]any{{"cmd": stepCmd("setup", b.ledger, "../front", "../frontend.txt"), "reads": []string{"app/frontend.txt"}, "outputs": []string{out}}},
				"b":     []string{stepCmd("step", b.ledger, "tauri-b", "main.txt")},
			}},
		}
	}
	b.writeConfig(config("../front-installed.txt"))
	b.commit("a frontend above src-tauri")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "tauri")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || setupsRun(b) != "../front" {
		t.Fatalf("the output above the workspace folder: %d %v; setup ran %q", code, results, setupsRun(b))
	}
	if kept := b.git("ls-files", "app/frontend.txt"); kept == "" {
		t.Fatal("the control repository lost its frontend")
	}
	before := len(b.ledgerEvents(""))
	b.writeConfig(config("../../../front-installed.txt"))
	b.commit("a setup output outside the repository")
	code, bad := b.runJSON("b", "--workspace", "tauri")
	if code == 0 || bad["status"] != "bad-config" || !strings.Contains(fmt.Sprint(bad["problems"]), `output "../../../front-installed.txt" is outside the repository`) {
		t.Fatalf("a setup output outside the repository: %d %v", code, bad)
	}
	if len(jobIDs(bad)) != 0 || len(b.ledgerEvents("")) != before {
		t.Fatalf("something ran or was queued for a list that was refused: %v", bad)
	}
}

// L115 (running to result handover): a job whose result cannot be written keeps the file that says where it is.
// The queue to running handover cannot be driven on the real gate: with state/running unwritable the broker does
// not dispatch at all, so that half stays with the unit test.
func TestL115AJobWhoseResultCannotBeWrittenKeepsItsRunningFile(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "step-holds"))
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("hold", hold)}}},
	})
	b.commit("a held step")
	b.startService("serve")
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	running := filepath.Join(b.home, "state", "running")
	b.startService("broker")
	laneState(t, b, "running", job) // the job is now running: the broker had not lost it
	// running -> result: the result cannot be written, so the running file must stay.
	result := filepath.Join(b.home, "jobs", job, "result.json")
	if err := os.MkdirAll(result, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(running, job+".json")
	runner := laneState(t, b, "running", job)["runner_pid"].(float64)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(60 * time.Second); pidAlive(int(runner)); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the runner (pid %d) did not end", int(runner))
		}
	}
	time.Sleep(300 * time.Millisecond) // the broker settles what a runner left: it must not drop the record either
	if !exists(record) {
		t.Fatalf("the running file was removed though no result was written")
	}
	if code, out, errOut := b.gate("status", job); code != 0 || strings.Contains(out+errOut, "unknown") {
		t.Fatalf("gate status of a job whose result could not be written: %d %s%s", code, out, errOut)
	}
}

// L53: the developer's checkout moves to another commit while a job for the first commit is running. What the gate
// admits is the commit it was asked about: the job's result names that commit, `gate stored` admits it only while
// HEAD is there, and the moved HEAD is not taken for it.
func TestL53ACheckoutThatMovesDuringARunIsNotAdmittedAsTheCommitAsked(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "run-holds"))
	b.write("ws/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("hold", hold), stepCmd("step", b.ledger, "ws-b", "src.txt")}}},
	})
	asked := b.commit("the commit asked for")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	laneState(t, b, "running", job)
	b.write("ws/src.txt", "two\n")
	moved := b.commit("another commit, checked out while the run is in progress")
	b.git("checkout", "-q", "--detach", asked)
	b.git("checkout", "-q", "--detach", moved) // HEAD is somewhere else when the job ends
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" || results[0]["commit"] != asked {
		t.Fatalf("the job for the commit asked, with HEAD moved: %d commit %v (asked %s, HEAD %s) %v", code, results[0]["commit"], asked, moved, results[0]["status"])
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "b", "--workspace", "ws"); code == 0 {
		t.Fatalf("the moved HEAD was admitted on the strength of the job for the commit asked: %s", out)
	}
	b.git("checkout", "-q", "--detach", asked)
	if code, out, errOut := b.gate("stored", b.repo, "--to", "b", "--workspace", "ws"); code != 0 {
		t.Fatalf("the commit that was asked for is not admitted once HEAD is back on it: %d %s%s", code, out, errOut)
	}
}

// ssotReplayAStandardProgram builds the real standard check (the program a machine pins as its floor) into dir.
func ssotReplayAStandardProgram(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(dir, "pinned-standard"+exeExt)
	c := exec.Command("go", "build", "-trimpath", "-o", out, "./standard")
	c.Dir = ".."
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the standard check could not be built: %v\n%s", err, raw)
	}
	return out
}

// ssotReplayAPinStandard pins the real standard check as this machine's floor.
func ssotReplayAPinStandard(t *testing.T, b *envBox) string {
	t.Helper()
	bin := ssotReplayAStandardProgram(t, b.tmp)
	raw, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin, _ := json.Marshal(map[string]any{"cmd": []string{bin}, "sha256": []string{hex.EncodeToString(sum[:])}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o644); err != nil {
		t.Fatal(err)
	}
	return bin
}

const ssotReplayARelease = "\n[profile.release]\nstrip = \"symbols\"\n"

// ssotReplayAApp writes an app laid out as the standard says: one Cargo workspace with a member crate, a toolchain
// file, lock files, and a step list whose checks and steps run the test step (nothing here compiles).
func ssotReplayAApp(b *envBox, reads []string) {
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	b.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+ssotReplayARelease)
	b.write("app/Cargo.lock", "version = 4\n")
	b.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("app/crates/core/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "app-check", "cmd": stepCmd("check", b.ledger, "app-check", "app/crates/core/src/lib.rs"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "app", "dir": "app", "reads": reads, "b": []string{"cargo clippy --workspace --locked --offline --release --all-targets -- -D warnings", "cargo test --workspace --locked --offline --release --no-run"}, "tests": []string{}}},
	})
}

// ssotReplayAStandardSaid is the real standard check's own words in a refused request, with the refusal's reason.
func ssotReplayAStandardSaid(reply map[string]any) string {
	admission, _ := reply["admission"].(map[string]any)
	checks, _ := admission["checks"].([]any)
	said := fmt.Sprint(reply["error"])
	for _, c := range checks {
		if check, _ := c.(map[string]any); check["id"] == "standard" {
			said += "\n" + fmt.Sprint(check["tail"])
		}
	}
	return said
}

// L36, L134, L137: the pinned standard (the real program, not a stand-in) runs before anything the app supplies, and
// it refuses what the standard forbids: a release profile changed in a nested Cargo root (L134), a workspace that
// reads the whole repository (L137). A refused commit runs no app check and no step; a changed checker is not
// the one pinned (L36).
func TestL36L134L137TheRealStandardRunsBeforeAppCodeAndRefusesWhatItForbids(t *testing.T) {
	b := newBox(t)
	program := ssotReplayAPinStandard(t, b)
	ssotReplayAApp(b, []string{"app"})
	b.commit("an app as the standard says")
	code, reply := b.ciJSON("check")
	if code != 0 || reply["status"] != "pass" || len(b.ledgerEvents("check")) != 1 {
		t.Fatalf("the app as the standard says: %d %v; checks run %v", code, reply["status"], b.ledgerEvents("check"))
	}
	refused := func(why, rule string) {
		t.Helper()
		code, reply := b.ciJSON("check")
		said := ssotReplayAStandardSaid(reply)
		if code == 0 || reply["status"] != "refused" || !strings.Contains(said, "not-admitted: the standard check did not pass on this commit; nothing the app supplies was run") || !strings.Contains(said, rule) {
			t.Fatalf("%s: %d %v\n%s", why, code, reply["status"], said)
		}
		if len(b.ledgerEvents("")) != 1 || len(reply["jobs"].([]any)) != 0 { // only the first, good request's check ran
			t.Fatalf("%s: app code ran or a job was queued: %v %v", why, b.ledgerEvents(""), reply["jobs"])
		}
	}
	// L134: a release profile changed in a nested Cargo root
	b.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+ssotReplayARelease+"lto = \"thin\"\n")
	b.commit("a release profile of its own in app/Cargo.toml")
	refused("a changed release profile", `P1 app/Cargo.toml: [profile.release] sets lto = "thin"`)
	// L137: a workspace that reads the whole repository
	ssotReplayAApp(b, []string{"."})
	b.commit("a workspace that reads everything")
	refused("a workspace reading the whole repository", "S1 workspace app: 'reads' must name what it reads, and not the whole repository")
	// the app as it was, and the program on the machine changed after it was pinned (L36)
	ssotReplayAApp(b, []string{"app"})
	b.commit("back to the standard")
	if code, reply := b.ciJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("the app as the standard says, again: %d %v", code, reply["status"])
	}
	// Replace the path atomically. Go may have linked this executable to a
	// still-running copy, whose inode cannot be opened for writing on Unix.
	original, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	changed := append(original, []byte("changed after it was pinned")...)
	if err := os.WriteFile(program+".new", changed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(program+".new", program); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(program); err != nil || sha256.Sum256(got) != sha256.Sum256(changed) {
		t.Fatal("could not replace standard bytes at the pinned path")
	}
	code, reply = b.ciJSON("check")
	if said := ssotReplayAStandardSaid(reply); code == 0 || reply["status"] != "refused" || !strings.Contains(said, "is not the program the floor pins") {
		t.Fatalf("a standard check changed after it was pinned: %d %v\n%s", code, reply["status"], said)
	}
}
