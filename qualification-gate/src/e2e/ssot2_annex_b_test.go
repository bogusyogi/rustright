package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Round 2, batch annex-b. Records LR19N-1, LR19N-2, LR19N-4 and LR19N-6 are the 19 November Dell probe and cache
// records. The JS gate's broker label, forecast and command-line monitor are gone; these tests drive the Go engine
// through the same triggers (a version query, a caller label, one absent result, an equal-count identity swap, a
// leaf edit, a competing gate, a late process-tree end) and assert what the owner required.

// ssot2AnnexBCacheIDs is the identity every stored pass names, by the file it lives in.
func ssot2AnnexBCacheIDs(t *testing.T, b *envBox) map[string]string {
	t.Helper()
	out := map[string]string{}
	found, _ := filepath.Glob(filepath.Join(b.home, "cache", "??", "*.json"))
	for _, path := range found {
		var rec map[string]any
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &rec) != nil {
			t.Fatalf("a stored pass cannot be read: %s: %v", path, err)
		}
		out[path] = fmt.Sprint(rec["kind"], " ", rec["id"])
	}
	return out
}

func ssot2AnnexBKeys(ids map[string]string) string {
	var keys []string
	for path := range ids {
		keys = append(keys, filepath.Base(path))
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// ssot2AnnexBFootprint is everything a request leaves behind: the job folders, the request files and the ledger.
func ssot2AnnexBFootprint(t *testing.T, b *envBox) string {
	t.Helper()
	var names []string
	for _, dir := range []string{"jobs", "requests"} {
		entries, _ := os.ReadDir(filepath.Join(b.home, dir))
		for _, e := range entries {
			names = append(names, dir+"/"+e.Name())
		}
	}
	sort.Strings(names)
	return fmt.Sprint(names, " ledger events: ", len(b.ledgerEvents("")))
}

// ssot2AnnexBRun runs a program of the gate's home with the box's environment.
func ssot2AnnexBRun(b *envBox, dir, program string, args ...string) (int, string, string) {
	c := exec.Command(program, args...)
	c.Dir, c.Env = dir, b.envList()
	var out, errOut strings.Builder
	c.Stdout, c.Stderr = &out, &errOut
	_ = c.Run()
	return c.ProcessState.ExitCode(), out.String(), errOut.String()
}

// LR19N-1 (AN04): the installed probe's version query was classed as a workload. A version query of the gate, of the
// compiler stand-in and of a second gate build (the PATH ambiguity: two gates on one machine) is answered at once
// while the compile lane is held: it queues no job, leaves no request, writes no ledger event and takes no lease.
// The control is a real compile asked of the same stand-in outside a lease, which is refused and logged.
func TestAnnexLR19N1AVersionQueryIsNeverAWorkloadAndTakesNoLane(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	seedToyRepo(b)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	b.env["GATE_TEST_SLEEP"] = "60"
	b.startServices()
	_, reply := b.runJSON("b")
	ids := jobIDs(reply)
	if len(ids) != 2 {
		t.Fatalf("the request that holds the lane: %v", reply)
	}
	laneState(t, b, "running", ids[0])
	before := ssot2AnnexBFootprint(t, b)
	for _, args := range [][]string{{"version"}, {"--version"}, {"-V"}} {
		code, out, errOut := b.gate(args...)
		if code != 0 || !strings.HasPrefix(out, "simple-gate ") || errOut != "" {
			t.Fatalf("gate %v while the lane is held: %d %q %q", args, code, out, errOut)
		}
	}
	b.bin = gateAltBin // a second gate on the machine answers for itself, not as the service
	if code, out, errOut := b.gate("version"); code != 0 || !strings.HasPrefix(out, "simple-gate 9.9.9 ") {
		t.Fatalf("the other gate build's version query: %d %q %q", code, out, errOut)
	}
	b.bin = gateBin
	wrapper := filepath.Join(b.home, "bin", "gate-rustc"+exeExt)
	for _, args := range [][]string{{"rustc", "-vV"}, {"rustc", "--version"}, {"rustc", "--print", "sysroot"}, {"rustc", "--crate-name", "___", "--print=sysroot"}} {
		if code, out, errOut := ssot2AnnexBRun(b, b.repo, wrapper, args...); code != 0 || !strings.Contains(out, "rustc") && len(strings.TrimSpace(out)) == 0 {
			t.Fatalf("the compiler stand-in asked %v outside a lease: %d %q %q", args, code, out, errOut)
		}
	}
	if after := ssot2AnnexBFootprint(t, b); after != before {
		t.Fatalf("version queries left something behind:\nbefore %s\nafter  %s", before, after)
	}
	if res := jobResult(b, ids[0]); res != nil {
		t.Fatalf("the job that holds the lane ended while the queries were answered: %v", res)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.home, "logs", "refused.log")); len(raw) != 0 {
		t.Fatalf("a version query was refused as a compile: %q", raw)
	}
	// the control: a compile of a crate, outside a lease, is refused and written down
	code, _, errOut := ssot2AnnexBRun(b, b.repo, wrapper, "rustc", "--crate-name", "foo", "x.rs")
	raw, _ := os.ReadFile(filepath.Join(b.home, "logs", "refused.log"))
	if code != 1 || !strings.Contains(errOut, "only allowed inside the gate") || !strings.Contains(string(raw), "crate=foo") {
		t.Fatalf("a compile outside a lease: %d %q refused.log %q", code, errOut, raw)
	}
	for _, id := range ids {
		b.gate("cancel", id)
	}
}

// LR19N-1 / LR19N-2 (AN04): a unique broker label entered the row cache keys and 31 rows missed. The engine takes no
// label from the caller (the request id is generated), so a label option is refused; and a label in the
// environment, a restarted service and broker, and an unrelated request id change nothing: the same commit again is
// answered from the store, every row a hit, no key written. A declared variable is the control: it is keyed.
func TestAnnexLR19N1TheCallersLabelAndTheRequestIdAreNoPartOfAnyKey(t *testing.T) {
	b := toyPassed(t, "b")
	stored := ssot2AnnexBCacheIDs(t, b)
	if len(stored) < 5 {
		t.Fatalf("the first build stored %d passes", len(stored))
	}
	footprint := ssot2AnnexBFootprint(t, b)
	for _, option := range []string{"--label", "--request-id", "--broker-label"} {
		if code, out, errOut := b.gate("run", "--to", "b", option, "dell-probe-1"); code != 2 || out != "" || !strings.HasPrefix(errOut, "usage: gate run") {
			t.Fatalf("gate run %s: %d %q %q", option, code, out, errOut)
		}
	}
	if after := ssot2AnnexBFootprint(t, b); after != footprint {
		t.Fatalf("a refused option left a request behind:\n%s\n%s", footprint, after)
	}
	for _, label := range []string{"dell-probe-2", "dell-probe-3"} {
		b.stopServices()
		b.env["GATE_BROKER_LABEL"] = label
		b.env["RUSTRIGHT_CALLING_GATE"] = label
		b.startServices()
		code, reply := b.runJSON("b")
		rows, counts := classA(reply)
		if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || counts["ran"].(float64) != 0 || counts["cached"].(float64) != float64(len(rows)) {
			t.Fatalf("label %s: the same commit was not answered entirely from the store: %d %v", label, code, reply)
		}
		if again := ssot2AnnexBCacheIDs(t, b); ssot2AnnexBKeys(again) != ssot2AnnexBKeys(stored) {
			t.Fatalf("label %s wrote or changed a stored pass:\nbefore %s\nafter  %s", label, ssot2AnnexBKeys(stored), ssot2AnnexBKeys(again))
		}
	}
	if n := len(b.ledgerEvents("step")); n != 2 {
		t.Fatalf("steps that ran across three requests: %d", n)
	}
	// control: a declared variable is part of the step's key and does run it again
	b.stopServices()
	b.env["GATE_TEST_SLEEP"] = "0.01"
	b.startServices()
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" || len(reply["jobs"].([]any)) != 2 {
		t.Fatalf("a changed declared variable did not run the steps again: %v", reply)
	}
	b.waitJobs(reply)
}

// LR19N-2 / LR19N-6 (AN04): "one absent result stopped before dispatch and named the affected row". The engine's
// form of that answer: exactly one stored result is removed after a label change; the request is answered from the
// store except for that row, which runs once and says which row and why; no other row runs.
func TestAnnexLR19N2OneAbsentResultNamesItsRowAndOnlyThatRowRuns(t *testing.T) {
	b := toyPassed(t, "b")
	stored := ssot2AnnexBCacheIDs(t, b)
	var victim string
	for path, id := range stored {
		if strings.HasPrefix(id, "b ") && strings.HasSuffix(id, "/ws1/b:1") {
			victim = path
		}
	}
	if victim == "" {
		t.Fatalf("no stored pass names ws1's b step: %v", stored)
	}
	b.stopServices()
	b.env["GATE_BROKER_LABEL"] = "dell-probe-4"
	b.startServices()
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	emptied(b)
	code, reply := b.runJSON("b")
	rows, counts := classA(reply)
	if code != 0 || reply["status"] != "queued" || counts["ran"].(float64) != 0 || counts["cached"].(float64) != float64(len(rows)) {
		t.Fatalf("the checks after one absent step result: %d %v", code, reply)
	}
	if jobs := reply["jobs"].([]any); len(jobs) != 1 {
		t.Fatalf("one absent result must dispatch exactly one job: %v", jobs)
	}
	_, steps := ssotCompileWhys(t, b, reply)
	if fmt.Sprint(steps) != "[ws1/b:1: no pass stored for these inputs]" {
		t.Fatalf("the row that ran does not name itself and why: %v", steps)
	}
	if got := stepLabels(b); got != "[ws1-b]" {
		t.Fatalf("the steps that ran: %s (only ws1's b step may run)", got)
	}
}

// ssot2AnnexBCompiled is the crates a step's Cargo log says it compiled, in the order it said so.
func ssot2AnnexBCompiled(t *testing.T, result map[string]any, step string) []string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprint(stepNamed(result, step)["log"]))
	if err != nil {
		t.Fatalf("the log of step %s: %v", step, err)
	}
	var crates []string
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "Compiling" {
			crates = append(crates, fields[1])
		}
	}
	sort.Strings(crates)
	return crates
}

// ssot2AnnexBWorkspace is base <- mid <- top and an independent lone, all built by one step with the real Cargo under
// the compiler stand-in. With ghost, lone's build script watches a file that is never there, so Cargo builds lone
// again on every call whatever was edited: a crate nothing accounts for.
func ssot2AnnexBWorkspace(t *testing.T, ghost bool) *standinBox {
	t.Helper()
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	b.write("Cargo.toml", "[workspace]\nmembers = [\"base\", \"mid\", \"top\", \"lone\"]\nresolver = \"2\"\n")
	crate := func(name, body, deps, extra string) {
		b.write(name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"+extra+"\n[dependencies]\n"+deps)
		b.write(name+"/src/lib.rs", body)
	}
	crate("base", "pub fn one() -> u32 {\n    1\n}\n", "", "")
	crate("mid", "pub fn two() -> u32 {\n    base::one() + 1\n}\n", "base = { path = \"../base\" }\n", "")
	crate("top", "pub fn three() -> u32 {\n    mid::two() + 1\n}\n", "mid = { path = \"../mid\" }\n", "")
	crate("lone", "pub fn zero() -> u32 {\n    0\n}\n", "", ssot2AnnexBEither(ghost, "build = \"build.rs\"\n", ""))
	if ghost {
		b.write("lone/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=ghost.txt\");\n}\n")
	}
	b.write("base/notes.txt", "notes\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	cfg := map[string]any{
		"checks": []map[string]any{{"id": "manifest", "reads": []string{"Cargo.toml"}, "cmd": stepCmd("needs", "Cargo.toml")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".",
			"reads": []string{"base", "mid", "top", "lone", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo build --workspace --locked --release"}}}}
	b.writeConfig(cfg)
	b.commit("workspace")
	return &standinBox{envBox: b, cfg: cfg}
}

func ssot2AnnexBEither(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

// ssot2AnnexBStep asserts which crates a build step compiled, by name, how many it reused and which it called
// unexpected: the identity of the recompiled group, not its size.
func ssot2AnnexBStep(t *testing.T, what string, result map[string]any, compiled []string, reused int, unexpected ...string) {
	t.Helper()
	cache := cacheOf(t, result, "b:1")
	var named []string
	if list, _ := cache["unexpected"].([]any); list != nil {
		for _, item := range list {
			named = append(named, strings.Fields(fmt.Sprint(item.(map[string]any)["crate"]))[0])
		}
	}
	sort.Strings(named)
	if got := ssot2AnnexBCompiled(t, result, "b:1"); fmt.Sprint(got) != fmt.Sprint(compiled) || cache["compiled"] != float64(len(compiled)) || cache["reused"] != float64(reused) || fmt.Sprint(named) != fmt.Sprint(unexpected) {
		t.Fatalf("%s: compiled %v (%v) reused %v unexpected %v; wanted compiled %v reused %d unexpected %v", what, got, cache["compiled"], cache["reused"], named, compiled, reused, unexpected)
	}
}

func ssot2AnnexBBuild(t *testing.T, s *standinBox) map[string]any {
	t.Helper()
	code, result := s.attempt(t, "b")
	if code != 0 || result["status"] != "pass" {
		t.Fatalf("the build: %d %v", code, result)
	}
	return result
}

// LR19N-6 (AN04): with one leaf file edited the candidate predicted 43 hits and 34 reruns, yet NN20 named unrelated
// crates in the recompiled group. Real Cargo builds base <- mid <- top and an independent lone through the gate; each
// edit must recompile exactly the crates that depend on what was edited, by name, none of the unrelated ones, with
// nothing called unexpected and nothing noted for follow-up. Three edits of one crate each or more give different
// groups of different or equal sizes, so a count alone cannot pass them.
func TestAnnexLR19N6ALeafEditRecompilesTheLeafAndNoUnrelatedCrate(t *testing.T) {
	s := ssot2AnnexBWorkspace(t, false)
	s.startServices()
	ssot2AnnexBStep(t, "cold build", ssot2AnnexBBuild(t, s), []string{"base", "lone", "mid", "top"}, 0)
	s.write("top/src/lib.rs", "pub fn three() -> u32 {\n    mid::two() + 2\n}\n")
	s.commit("the leaf edited")
	ssot2AnnexBStep(t, "the leaf edited", ssot2AnnexBBuild(t, s), []string{"top"}, 3)
	s.write("lone/src/lib.rs", "pub fn zero() -> u32 {\n    1 - 1\n}\n")
	s.commit("the independent crate edited: one crate again, another one")
	ssot2AnnexBStep(t, "the independent crate edited", ssot2AnnexBBuild(t, s), []string{"lone"}, 3)
	s.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n")
	s.commit("the root edited")
	ssot2AnnexBStep(t, "the root edited", ssot2AnnexBBuild(t, s), []string{"base", "mid", "top"}, 1)
	s.nothingNoted(t)
}

// LR19N-2 (AN04): "a second negative control kept the total at four but swapped two row identities; both mismatches
// stopped the gate". The engine's check is by name, not by count: a file Cargo does not read is rewritten in base
// while Cargo builds lone (its build script watches a file that is missing). One crate is accounted for and one
// compiled, the two counts agree, the names do not: lone is named unexpected with its reason, written down for
// follow-up, and the build is not stopped. A real edit of base beside it is not named.
func TestAnnexLR19N2AnEqualCountOfRecompiledCratesWithTheWrongIdentityIsNamed(t *testing.T) {
	s := ssot2AnnexBWorkspace(t, true)
	s.startServices()
	ssot2AnnexBStep(t, "cold build", ssot2AnnexBBuild(t, s), []string{"base", "lone", "mid", "top"}, 0)
	s.write("base/notes.txt", "notes, rewritten\n")
	s.commit("a file in base that Cargo does not read")
	result := ssot2AnnexBBuild(t, s)
	ssot2AnnexBStep(t, "equal count, wrong identity", result, []string{"lone"}, 3, "lone")
	if reason := fmt.Sprint(cacheOf(t, result, "b:1")["unexpected"].([]any)[0].(map[string]any)["reason"]); !strings.Contains(reason, "ghost.txt") {
		t.Fatalf("the unexpected crate does not say why: %q", reason)
	}
	if lines := s.logLines("cache-anomalies.jsonl"); len(lines) != 1 || !strings.Contains(lines[0], `"crate":"lone v0.1.0"`) || !strings.Contains(lines[0], `"step":"b:1"`) || strings.Contains(lines[0], "base v0.1.0") {
		t.Fatalf("what was written down for follow-up: %v", lines)
	}
	if alerts := s.logLines("cache-alerts.log"); len(alerts) != 1 || !strings.Contains(alerts[0], "crate=lone v0.1.0") {
		t.Fatalf("the alert log: %v", alerts)
	}
	// the held-out edit: a real edit of base rebuilds base, mid and top, which are accounted for; only lone is named
	s.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n")
	s.commit("the root edited")
	ssot2AnnexBStep(t, "the root edited beside the same crate", ssot2AnnexBBuild(t, s), []string{"base", "lone", "mid", "top"}, 0, "lone")
}

// ssot2AnnexBServe starts a second `gate serve` or `gate broker` in the box and returns how it ended.
func ssot2AnnexBServe(t *testing.T, b *envBox, service string) (int, string) {
	t.Helper()
	c := exec.Command(b.bin, service)
	c.Env = b.envList()
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		_ = c.Process.Kill()
		<-ended
		t.Fatalf("a competing gate %s was not refused: it was still running after 30 s", service)
	}
	return c.ProcessState.ExitCode(), out.String()
}

// LR19N-4 (AN04): "a competing gate refused the live owner". A second gate service and a second broker started on a
// machine whose gate is running a job are refused with their own sentence and exit 3, and the live owner is the same
// process afterwards, still serving: its running job passes and nothing ran twice.
func TestAnnexLR19N4ACompetingGateIsRefusedAndTheLiveOwnerKeepsItsJob(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "2"
	b.startServices()
	identity := func() string {
		_, out, _ := b.gate("status", "--json")
		var st map[string]any
		if json.Unmarshal([]byte(out), &st) != nil {
			t.Fatalf("gate status --json: %s", out)
		}
		service, _ := st["service"].(map[string]any)
		broker, _ := st["broker_identity"].(map[string]any)
		return fmt.Sprint(service["pid"], "/", broker["pid"])
	}
	owner := identity()
	_, reply := b.runJSON("b")
	ids := jobIDs(reply)
	laneState(t, b, "running", ids[0])
	for service, sentence := range map[string]string{"serve": "The gate service is already running on this machine.", "broker": "The broker is already running on this machine."} {
		if code, out := ssot2AnnexBServe(t, b, service); code != 3 || !strings.Contains(out, sentence) {
			t.Fatalf("a second gate %s: %d %q", service, code, out)
		}
	}
	if now := identity(); now != owner || strings.Contains(now, "<nil>") {
		t.Fatalf("the live owner changed: %s then %s", owner, now)
	}
	if code, results := b.waitJobs(reply); code != 0 || len(results) != 2 || results[0]["status"] != "pass" || results[1]["status"] != "pass" {
		t.Fatalf("the live owner's jobs after the competing starts: %d %v", code, results)
	}
	if got := stepLabels(b); got != "[ws1-b ws2-b]" && got != "[ws2-b ws1-b]" {
		t.Fatalf("the steps that ran (each once): %s", got)
	}
}

// LR19N-4 (AN04): the probe "compared the broker's repository to the client's snapshot subdirectory". A request made
// from a folder inside the repository means the repository: the answer names the repository's root and the same
// commit as the request made from the root, and is the stored pass (nothing queued); a folder that is in no
// repository is refused and queues nothing.
func TestAnnexLR19N4ARequestFromAFolderInsideTheRepositoryMeansTheRepository(t *testing.T) {
	b := toyPassed(t, "b")
	_, atRoot := b.runJSON("b")
	if atRoot["status"] != "pass" || len(atRoot["jobs"].([]any)) != 0 || atRoot["repo"] == nil || atRoot["commit"] == nil {
		t.Fatalf("the request from the root: %v", atRoot)
	}
	footprint := ssot2AnnexBFootprint(t, b)
	code, out, errOut := b.gateIn(filepath.Join(b.repo, "ws1"), "run", "--to", "b", "--json")
	var inside map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &inside) != nil {
		t.Fatalf("the request from a folder inside the repository: %d %s%s", code, out, errOut)
	}
	if inside["status"] != "pass" || inside["repo"] != atRoot["repo"] || inside["commit"] != atRoot["commit"] || len(inside["jobs"].([]any)) != 0 {
		t.Fatalf("a folder inside the repository was taken for another repository:\nroot   %v\ninside %v", atRoot, inside)
	}
	if after := ssot2AnnexBFootprint(t, b); after != footprint {
		t.Fatalf("the request from inside queued or wrote something: %s -> %s", footprint, after)
	}
	outside := t.TempDir()
	code, out, errOut = b.gateIn(outside, "run", "--to", "b", "--json")
	if code == 0 || strings.Contains(out, `"status":"pass"`) || strings.Contains(out, `"status": "pass"`) {
		t.Fatalf("a folder in no repository: %d %s%s", code, out, errOut)
	}
	if after := ssot2AnnexBFootprint(t, b); after != footprint {
		t.Fatalf("a refused folder queued or wrote something: %s -> %s", footprint, after)
	}
}

// LR19N-4 (AN04): "cleanup exposed a real failed process-tree receipt; the broker confirmed termination 25 seconds
// later. Neither the late event nor a subsequent retry changes the original failure." A step that leaves a
// descendant running and then fails: the job is recorded as failed, what the step started is ended, and the record of
// that failure is the same bytes when the descendant's end is seen, after a retry of the same request (a new job that
// fails the same way, never the old one rewritten), and when asked for by name. The control is that the step
// really started its descendant (its pid is on file) and really exited 1.
func TestAnnexLR19N4AFailedJobWithADescendantKeepsItsFailureAfterTheDescendantEndsAndARetry(t *testing.T) {
	b := newBox(t)
	pidFile := filepath.Join(b.tmp, "descendant.pid")
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("spawn", pidFile, "30") + " && " + stepCmd("fail")},
		}},
	})
	b.commit("a step that leaves a descendant and then fails")
	b.startServices()
	_, reply := b.runJSON("b")
	first := jobIDs(reply)[0]
	if code, results := b.waitJobs(reply); code == 0 || results[0]["status"] != "fail" || stepNamed(results[0], "b:1")["exit"] != float64(1) {
		t.Fatalf("the failing job: %d %v", code, results)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the step never started its descendant: %v", err)
	}
	var pid int
	if _, err := fmt.Sscan(strings.TrimSpace(string(raw)), &pid); err != nil || pid <= 0 {
		t.Fatalf("the descendant's pid: %q", raw)
	}
	recorded := func() string {
		raw, err := os.ReadFile(filepath.Join(b.home, "jobs", first, "result.json"))
		if err != nil {
			t.Fatalf("the failed job has no record: %v", err)
		}
		return string(raw)
	}
	original := recorded()
	for deadline := time.Now().Add(20 * time.Second); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the descendant (pid %d) of the failed step was left running", pid)
		}
	}
	if recorded() != original {
		t.Fatal("the failure's record changed when the descendant ended")
	}
	_, retry := b.runJSON("b")
	second := jobIDs(retry)[0]
	if second == first {
		t.Fatalf("a retry reused the failed job: %s", second)
	}
	if code, results := b.waitJobs(retry); code == 0 || results[0]["status"] != "fail" || results[0]["job"] != second {
		t.Fatalf("the retry: %d %v", code, results)
	}
	if recorded() != original {
		t.Fatal("the original failure's record was rewritten by the retry")
	}
	if code, out, errOut := b.gate("status", first); code != 0 || !strings.Contains(out, "job "+first+": fail") {
		t.Fatalf("gate status of the original job: %d %s%s", code, out, errOut)
	}
}
