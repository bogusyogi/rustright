package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 2, batch annex-a. Every identifier here starts with ssot2AnnexA.

// ssot2AnnexAFourAnswers holds that, after a recovery, the four things the 17 November reset step 4 says to tell apart
// are four separate answers: the processes are up (gate status), admission is open (a new request is taken, not
// refused), a real job after the recovery ran its steps to a pass, and the trusted gate identity is checked on its own
// (another build of the gate is refused with gate-mismatch while health still reads up and admission stays open).
func ssot2AnnexAFourAnswers(t *testing.T, b *envBox, why string) {
	t.Helper()
	st := ssotLifecycleStatus(t, b)
	if st["gate"] != true || st["broker"] != true {
		t.Fatalf("%s: process health: gate=%v broker=%v", why, st["gate"], st["broker"])
	}
	// open admission, and a real job: a request is taken (queued, not refused) and its steps run
	code, reply := b.runJSON("b", "--workspace", "ws1")
	if code != 0 || reply["status"] != "queued" || len(jobIDs(reply)) != 1 {
		t.Fatalf("%s: admission: a request after the recovery was not taken: %d %v", why, code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || len(results) != 1 || results[0]["status"] != "pass" {
		t.Fatalf("%s: the real job after the recovery: %d %v", why, wcode, results)
	}
	if got := stepLabels(b); !strings.Contains(got, "ws1-b") {
		t.Fatalf("%s: the job passed but its step did not run: %s", why, got)
	}
	// the trusted gate identity is its own answer: another build is refused while health and admission stay as they were
	before := len(b.ledgerEvents(""))
	b.bin = gateAltBin
	code, reply = b.runJSON("b", "--workspace", "ws2")
	b.bin = gateBin
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "gate-mismatch") || len(b.ledgerEvents("")) != before {
		t.Fatalf("%s: identity: another build of the gate was not refused as a mismatch, or something was scheduled: %d %v", why, code, reply)
	}
	if st := ssotLifecycleStatus(t, b); st["gate"] != true || st["broker"] != true {
		t.Fatalf("%s: the refusal of another build changed the health answer: gate=%v broker=%v", why, st["gate"], st["broker"])
	}
	if code, reply = b.runJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("%s: admission after the identity refusal: %d %v", why, code, reply)
	}
}

// LR10-4 / LR17A-3 (AN02): a failed process listing locked the Mac broker, and a Windows cutover left admission paused
// while health read healthy. The killed runner's job is recorded as interrupted and the next job runs (existing tests);
// here the four answers are asked separately afterwards, on every host.
func TestAnnexLR104LR17A3AfterARunnerIsKilledHealthAdmissionARealJobAndTheTrustedIdentityAreSeparateAnswers(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "4"
	b.startServices()
	_, reply := b.runJSON("b")
	first, second := jobIDs(reply)[0], jobIDs(reply)[1]
	state := laneState(t, b, "running", first)
	kill(t, state["runner_pid"])
	if result := resultOf(t, b, first); result["status"] != "interrupted" {
		t.Fatalf("the job whose runner was killed: %v", result)
	}
	if code, out, errOut := b.gate("wait", second, "--timeout", "60"); code != 0 {
		t.Fatalf("the next job after the kill: %d %s%s", code, out, errOut)
	}
	b.env["GATE_TEST_SLEEP"] = "0"
	ssot2AnnexAFourAnswers(t, b, "after a killed runner")
}

// LR17A-3 (AN02), the Windows broker cutover: the broker is killed with work queued and started again. The Go engine has
// no cutover or paused-admission state to reinstate (AN02: do not reinstate it; grep of qualification-gate/src/*.go for
// pause, drain, cutover finds none), so what must hold through whatever replaced it is: while the broker is down the
// status says so (never healthy-while-paused); after it is started again the queued work runs once, admission is open,
// and a request that names a commit this checkout does not have is refused by name without closing admission.
func TestAnnexLR17A3ABrokerRestartedWithWorkQueuedReadsDownThenUpAndALaterRequestForAnAbsentCommitDoesNotCloseAdmission(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "2.5"
	b.startServices()
	_, reply := b.runJSON("b")
	if len(jobIDs(reply)) != 2 {
		t.Fatalf("the request: %v", reply)
	}
	laneState(t, b, "running", "")
	broker := b.procs[1]
	_ = broker.Process.Kill()
	_, _ = broker.Process.Wait()
	b.procs = b.procs[:1]
	_ = os.Remove(filepath.Join(b.home, "state", "broker.alive"))
	// down is read as down: status never says the broker is healthy while it is not there
	if st := ssotLifecycleStatus(t, b); st["broker"] != false || st["gate"] != true {
		t.Fatalf("a killed broker: gate=%v broker=%v", st["gate"], st["broker"])
	}
	b.startService("broker") // the cutover: a new broker takes over the queue
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || results[1]["status"] != "pass" {
		t.Fatalf("the queued jobs after the restart: %d %v", code, results)
	}
	var labels []string
	for _, ev := range b.ledgerEvents("step") {
		labels = append(labels, fmt.Sprint(ev["label"]))
	}
	if got := fmt.Sprint(sortedCopy(labels)); got != "[ws1-b ws2-b]" {
		t.Fatalf("a step ran twice or not at all across the restart: %s", got)
	}
	// a request for a commit the checkout does not have (the Dell's "commit absent from the checkout")
	absent := strings.Repeat("1", 40)
	code, out, errOut := b.gate("run", "--to", "b", "--json", "--commit", absent)
	if code != 2 || !strings.Contains(out, `"status": "error"`) || !strings.Contains(out, "no such commit or not a git repository") || !strings.Contains(out, absent) {
		t.Fatalf("a request for an absent commit was not refused by name: %d %s%s", code, out, errOut)
	}
	t.Logf("absent commit refusal: code=%d %s%s", code, strings.TrimSpace(out), strings.TrimSpace(errOut))
	b.env["GATE_TEST_SLEEP"] = "0"
	b.write("ws1/src.txt", "ws1 changed after the restart\n")
	b.commit("something new for ws1 to build")
	ssot2AnnexAFourAnswers(t, b, "after the broker restart and the absent-commit refusal")
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// LR10-3 / AN01: Windows reported a wrong tree after a file-mode change. On Windows the checked-out file never carries
// the executable bit, so a working file always "differs" from a committed 100755 entry; the gate must take the commit's
// tree (git's id and mode) as the identity, never that working mode. Here a file committed 100755 is read by a workspace
// and a step rewrites the same bytes (moving the file's time, as a hosted cache restore does): that is not an edit of the
// commit's files, on any host, and the second ask is answered from what is stored. On Windows the working file's mode
// differs from the committed one; on Linux and macOS it equals it (the control).
func TestAnnexLR103AWorkingFileWhoseModeDiffersFromTheCommittedModeIsNotAnEditOfTheCommit(t *testing.T) {
	b := newBox(t)
	b.write("ws/tool.sh", "echo tool")
	b.write("ws/other.txt", "other\n")
	// The first step only lets the clock pass a whole second: Git compares a file's time to the second, so a rewrite in the
	// same second as the copy was made would never be looked at, and the arm would hold nothing.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b": []string{stepCmd("sleep", "1.3"), stepCmd("edit", "tool.sh", "echo tool")}}},
	})
	b.git("add", "-A")
	b.git("update-index", "--chmod=+x", "ws/tool.sh")
	b.git("commit", "-q", "-m", "tool.sh is committed executable")
	if got := b.git("ls-tree", "HEAD", "ws/tool.sh"); !strings.HasPrefix(got, "100755 ") {
		t.Fatalf("the fixture does not commit the mode: %q", got)
	}
	b.startServices()
	_, reply := b.runJSON("b")
	wcode, results := b.waitJobs(reply)
	if wcode != 0 || len(results) != 1 || results[0]["status"] != "pass" {
		t.Fatalf("a step that rewrites a file with the bytes the commit has, mode as checked out: %d %v", wcode, results)
	}
	if edited := fmt.Sprint(results[0]["edited"]); strings.Contains(edited, "tool.sh") {
		t.Fatalf("the unchanged file was named as edited: %v", results[0])
	}
	// asked again: the pass stands
	if steps, reply := asked(t, b); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("asked again: %v %v", reply["status"], steps)
	}
	// defect arm, every host: a real change of the bytes is still an edit of the commit
	cfg := map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b": []string{stepCmd("edit", "tool.sh", "echo changed")}}},
	}
	b.writeConfig(cfg)
	b.commit("the step now changes tool.sh")
	step := editsTheCommit(t, b)
	if !strings.Contains(fmt.Sprint(step["edited"]), "ws/tool.sh") {
		t.Fatalf("the step does not name the executable file it changed: %v", step["edited"])
	}
}

// LR17A-6 (18 November, Astra rounds 1 to 4): hand-written readers met more TOML spellings, and callers still read the
// manifests in different ways after a parser was used. The production consumers of a Cargo manifest in the Go engine are
// the standard's readers (qualification-gate/src/standard/inputs.go: path dependencies and workspace members, to hold a
// workspace's `reads` to what the crate compiles; main.go profiles: the one release profile). Each is asked, through the
// real standard program, the same question in every spelling TOML gives, and every spelling must get the same answer.
func ssot2AnnexASpellingCases(t *testing.T, bin string, why string, cases []struct{ name, manifest string }, build func(manifest string) map[string][]byte, want ...string) (failures []string) {
	t.Helper()
	for _, c := range cases {
		files := build(c.manifest)
		got, _, out := ssotReplayBRules(t, bin, files)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			failures = append(failures, fmt.Sprintf("%s: %s: the standard names %v, want %v\n%s", why, c.name, got, want, out))
		}
	}
	return failures
}

func ssot2AnnexAPathSpellings() []struct{ name, manifest string } {
	const dir = "../../../shared/util"
	return []struct{ name, manifest string }{
		{"inline table, double quotes", "[dependencies]\nutil = { path = \"" + dir + "\" }\n"},
		{"inline table, no spaces", "[dependencies]\nutil = {path=\"" + dir + "\"}\n"},
		{"table of its own", "[dependencies.util]\npath = \"" + dir + "\"\n"},
		{"dotted key", "[dependencies]\nutil.path = \"" + dir + "\"\n"},
		{"dev-dependencies", "[dev-dependencies]\nutil = { path = \"" + dir + "\" }\n"},
		{"build-dependencies", "[build-dependencies]\nutil = { path = \"" + dir + "\" }\n"},
		{"target-specific table", "[target.'cfg(unix)'.dependencies]\nutil = { path = \"" + dir + "\" }\n"},
		{"renamed package", "[dependencies]\nrenamed = { package = \"util\", path = \"" + dir + "\" }\n"},
	}
}

func TestAnnexLR17A6EverySpellingOfAPathDependencyOutsideTheReadsIsNamedByTheStandard(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	ssotReplayBExpect(t, bin, base, "the app as the standard says")
	build := func(manifest string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{
			"shared/util/Cargo.toml":     "[package]\nname = \"util\"\nversion = \"0.1.0\"\n",
			"app/crates/core/Cargo.toml": "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n" + manifest})
	}
	// good control: the same dependency with the reads naming it is met, in the spelling that is hardest to read
	met := ssotReplayBWith(build("[dependencies.util]\npath = \"../../../shared/util\"\n"),
		map[string]string{"gate.json": strings.Replace(string(base["gate.json"]), `"reads":["app"]`, `"reads":["app","shared"]`, 1)})
	ssotReplayBExpect(t, bin, met, "a path dependency in a table of its own, the reads naming it")
	if failures := ssot2AnnexASpellingCases(t, bin, "a path dependency outside the reads", ssot2AnnexAPathSpellings(), build, "S1"); len(failures) > 0 {
		t.Fatalf("%d spelling(s) of a path dependency the standard does not hold to the reads:\n%s", len(failures), strings.Join(failures, "\n"))
	}
}

func TestAnnexLR17A6EverySpellingOfAWorkspaceMemberListAndOfAForbiddenProfileIsReadTheSameWay(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	narrow := func(files map[string][]byte) map[string][]byte { // reads that name the root manifest and the first crate only
		return ssotReplayBWith(files, map[string]string{"gate.json": strings.Replace(string(base["gate.json"]), `"reads":["app"]`, `"reads":["app/Cargo.toml","app/Cargo.lock","app/crates/core"]`, 1)})
	}
	members := func(list string) map[string][]byte {
		return narrow(ssotReplayBWith(base, map[string]string{
			"app/Cargo.toml":              "[workspace]\nresolver = \"2\"\nmembers = " + list + "\n\n[profile.release]\nstrip = \"symbols\"\n",
			"app/crates/other/Cargo.toml": "[package]\nname = \"other\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"app/crates/other/src/lib.rs": "pub fn two() -> u32 {\n    2\n}\n"}))
	}
	ssotReplayBExpect(t, bin, members(`["crates/core"]`), "a member list the reads cover")
	var failures []string
	for _, c := range []struct{ name, list string }{
		{"double quotes", `["crates/core", "crates/other"]`},
		{"one per line with a comment", "[\n  \"crates/core\", # the first\n  \"crates/other\",\n]"},
		{"a glob", `["crates/*"]`},
	} {
		got, _, out := ssotReplayBRules(t, bin, members(c.list))
		if strings.Join(got, " ") != "S1" {
			failures = append(failures, fmt.Sprintf("member list, %s: the standard names %v, want [S1]\n%s", c.name, got, out))
		}
	}
	profile := func(extra string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{"app/Cargo.toml": string(base["app/Cargo.toml"]) + extra})
	}
	ssotReplayBExpect(t, bin, profile(""), "the release profile alone")
	for _, c := range []struct{ name, text string }{
		{"table", "\n[profile.dev]\nopt-level = 1\n"},
		{"quoted name", "\n[profile.\"dev\"]\nopt-level = 1\n"},
		{"single-quoted name", "\n[profile.'dev']\nopt-level = 1\n"},
	} {
		got, _, out := ssotReplayBRules(t, bin, profile(c.text))
		if strings.Join(got, " ") != "P5" {
			failures = append(failures, fmt.Sprintf("another profile, %s: the standard names %v, want [P5]\n%s", c.name, got, out))
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d spelling(s) read differently:\n%s", len(failures), strings.Join(failures, "\n"))
	}
}
