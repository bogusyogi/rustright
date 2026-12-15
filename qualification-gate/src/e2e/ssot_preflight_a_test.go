package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// SSOT rows L6, L7, L33, L41, L82, L90, L91, L97, L101, L102, L103 and L105 (batch preflight-a): the failures
// recorded in the register as things a preflight must refuse, or must not wait for, before a compiler or a
// dispatch. Each test recreates the state the incident started from on the real `gate` binary, with a good arm that
// proves the real work happened and a defect arm that says its refusal.

// ssotPreflightANothingRan fails the test if the gate did any work: a step or a check in the ledger, a job in the
// queue, a job folder, or a verdict written for a commit.
func ssotPreflightANothingRan(t *testing.T, b *envBox, why string) {
	t.Helper()
	if events := b.ledgerEvents(""); len(events) != 0 {
		t.Fatalf("%s: a step or a check ran: %v", why, events)
	}
	for _, folder := range []string{"queue", "jobs", "state/running", "state/testing"} {
		if left, _ := os.ReadDir(filepath.Join(b.home, filepath.FromSlash(folder))); len(left) != 0 {
			t.Fatalf("%s: %s is not empty: %d entries", why, folder, len(left))
		}
	}
	if found, _ := filepath.Glob(filepath.Join(b.home, "verdicts", "*", "*.json")); len(found) != 0 {
		t.Fatalf("%s: a Class A verdict was written: %v", why, found)
	}
}

// ssotPreflightAJobsOf is the jobs a reply lists; a reply that lists none (an error) gives none, and never a panic,
// which would end the test binary with the other tests' services still running.
func ssotPreflightAJobsOf(reply map[string]any) []any {
	jobs, _ := reply["jobs"].([]any)
	return jobs
}

// ssotPreflightAJobFolders is the job folders the gate has made, sorted.
func ssotPreflightAJobFolders(b *envBox) []string {
	entries, _ := os.ReadDir(filepath.Join(b.home, "jobs"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// ssotPreflightAFailedChecks is the ids of the app's checks Class A says failed, sorted.
func ssotPreflightAFailedChecks(reply map[string]any) []string {
	checks, _ := classA(reply)
	var failed []string
	for _, c := range checks {
		if c["status"] == "fail" {
			failed = append(failed, c["id"].(string))
		}
	}
	sort.Strings(failed)
	return failed
}

// ssotPreflightAReplyOf runs a request and reads its one JSON answer, without failing the test when there is none.
func ssotPreflightAReplyOf(b *envBox, args ...string) (int, map[string]any, string) {
	code, out, errOut := b.gate(args...)
	var reply map[string]any
	if json.Unmarshal([]byte(out), &reply) != nil {
		return code, nil, out + errOut
	}
	return code, reply, out + errOut
}

func ssotPreflightALabels(b *envBox) []string {
	var labels []string
	for _, e := range b.ledgerEvents("step") {
		labels = append(labels, e["label"].(string))
	}
	sort.Strings(labels)
	return labels
}

// L7 (checks went through the broker) and L91 (the preflight route must exercise the fast checks without packing or
// taking the compile lane): a preflight is answered by the service alone, while the compile lane is held by a job
// that is compiling, and a failing one queues no build however it is asked.
func TestL7L91PreflightRunsOnceOutsideTheCompileLaneAndAFailureSubmitsNoBuild(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()

	// Good arm: the preflight runs the three checks once, and nothing else: no step, no job, no package.
	code, reply := b.runJSON("preflight")
	if code != 0 || reply["status"] != "pass" || len(ssotPreflightAJobsOf(reply)) != 0 || checksRun(b) != "[docs ws1-clean ws2-clean]" || stepLabels(b) != "[]" {
		t.Fatalf("the preflight of a good commit: %d %v; checks %s, steps %s", code, reply, checksRun(b), stepLabels(b))
	}
	if code, reply = b.runJSON("preflight"); code != 0 || reply["status"] != "pass" || checksRun(b) != "[docs ws1-clean ws2-clean]" {
		t.Fatalf("the same preflight asked again ran a check again: %d %v; checks %s", code, reply, checksRun(b))
	}
	if left, _ := os.ReadDir(filepath.Join(b.home, "queue")); len(left) != 0 || len(ssotPreflightAJobFolders(b)) != 0 {
		t.Fatalf("a preflight queued or made a job: %v %v", left, ssotPreflightAJobFolders(b))
	}

	// Another compile holds the machine's one compile lane, as a build in progress does.
	_, out, _ := b.gate("paths", "--json")
	var layout map[string]string
	if json.Unmarshal([]byte(out), &layout) != nil || !filepath.IsAbs(layout["compile_lane_lock"]) {
		t.Fatalf("gate paths does not name the compile lane: %s", out)
	}
	if err := os.MkdirAll(filepath.Dir(layout["compile_lane_lock"]), 0o755); err != nil {
		t.Fatal(err)
	}
	release := hold(t, layout["compile_lane_lock"])
	defer release()
	if _, doctor, _ := b.gate("doctor"); !strings.Contains(doctor, "compiling now") {
		t.Fatalf("the lane is held and the gate does not say so:\n%s", doctor)
	}

	// Defect arm: a commit that fails Class A, asked while the lane is busy. Its answer comes at once from the
	// service, class-a-failed, with no build submitted.
	b.write("ws1/src.txt", "BAD\n")
	bad := b.commit("ws1 fails Class A while another compile holds the lane")
	for _, to := range []string{"preflight", "build", "package"} {
		code, reply, said := ssotPreflightAReplyOf(b, "run", "--to", to, "--json", "--timeout", "20")
		if reply == nil {
			t.Fatalf("--to %s was not answered while the compile lane was busy (it waited behind the lane, as a build does): code %d %s", to, code, said)
		}
		if code != 1 || reply["status"] != "class-a-failed" || reply["commit"] != bad || len(ssotPreflightAJobsOf(reply)) != 0 || fmt.Sprint(ssotPreflightAFailedChecks(reply)) != "[ws1-clean]" {
			t.Fatalf("--to %s on a commit that fails Class A submitted a build or lost the failure: %d %v", to, code, reply)
		}
	}
	if left := ssotPreflightAJobFolders(b); len(left) != 0 || len(queued(t, b)) != 0 {
		t.Fatalf("a failing Class A submitted a build: %v %v", left, queued(t, b))
	}
	// The fix is checked while the lane is still busy too.
	b.write("ws1/src.txt", "fixed\n")
	b.commit("ws1 fixed")
	code, reply, said := ssotPreflightAReplyOf(b, "run", "--to", "preflight", "--json", "--timeout", "20")
	if reply == nil || code != 0 || reply["status"] != "pass" {
		t.Fatalf("the preflight of the fix while the lane is busy: %d %v %s", code, reply, said)
	}
	if got := ssotPreflightALabels(b); fmt.Sprint(got) != "[]" {
		t.Fatalf("a step ran: %v", got)
	}
}

// L6, L82 and L103: wrong arguments (retired unit flags, a flag that is not the gate's, a revision that does not
// exist, a scope that names no workspace) were found when the run was already under way. The gate says each at its
// door, with the service up and the broker ready, and nothing starts. A scope it can read (a workspace named twice)
// is not widened.
func TestL6L82L103AnInvalidRequestIsRefusedBeforeAnyWorkAndAValidOneIsNotWidened(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	good := b.git("rev-parse", "HEAD")
	b.startServices()
	const usage = "usage: gate run [path]"
	for _, c := range []struct {
		args []string
		said string
	}{
		{[]string{"--to", "preflight", "--unit", "ws1"}, usage},
		{[]string{"--to", "preflight", "--unit", "ws1", "--unit", "ws2"}, usage}, // the Dell, 29 November: two --unit flags
		{[]string{"--to", "preflight", "--unit=ws1"}, usage},
		{[]string{"--to", "build", "--changed"}, usage},
		{[]string{"--to", "build", "--platform", "windows"}, usage},
		{[]string{"--to", "build", "--bogus"}, usage},
		{[]string{"--to", "build", "--workspace"}, usage},
		{[]string{"--to", "build", "--commit"}, usage},
		{[]string{"--to", "build", b.repo, "stray"}, usage},
		{[]string{"--to", "package-it"}, "--to must be one of"},
		{[]string{"--to", "build", "--timeout", "soon"}, "--timeout must be a number of seconds"},
	} {
		code, out, errOut := b.gate(append([]string{"run"}, c.args...)...)
		if code != 2 || !strings.Contains(errOut, c.said) || strings.Contains(out, "gate run --to") {
			t.Fatalf("gate run %v: exit %d, stdout %q, stderr %q; wanted exit 2 and %q", c.args, code, out, errOut, c.said)
		}
	}
	ssotPreflightANothingRan(t, b, "an unsupported flag")

	// A revision that does not exist: made up, abbreviated, a branch that is not there, a parent the history lacks.
	fake := strings.Repeat("a1", 20)
	for _, rev := range []string{fake, "deadbeef", "no-such-branch", "HEAD~40"} {
		code, reply, said := ssotPreflightAReplyOf(b, "run", "--to", "build", "--json", "--commit", rev)
		if reply == nil || code != 2 || reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "no such commit or not a git repository") {
			t.Fatalf("--commit %s: %d %v %s", rev, code, reply, said)
		}
	}
	ssotPreflightANothingRan(t, b, "a revision that does not exist")

	// A scope that names no workspace, or a blank one, refuses the whole request; the valid name beside it does not run.
	for _, scope := range [][]string{{"--workspace", "nosuch"}, {"--workspace", "ws1", "--workspace", "nosuch"}, {"--workspace", ""}} {
		code, reply, said := ssotPreflightAReplyOf(b, append([]string{"run", "--to", "b", "--json"}, scope...)...)
		if reply == nil || code != 2 || reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "unknown workspace: ") {
			t.Fatalf("scope %v: %d %v %s", scope, code, reply, said)
		}
	}
	ssotPreflightANothingRan(t, b, "an invalid scope")

	// G-H04 requires a duplicate selector to fail before work on both public routes.
	code, reply := b.runJSON("b", "--commit", good, "--workspace", "ws1", "--workspace", "ws1")
	if code != 2 || reply["error"] != "duplicate workspace selector" {
		t.Fatalf("expected duplicate selector refusal: %d %v", code, reply)
	}
	ssotPreflightANothingRan(t, b, "a duplicate selector")
	code, reply = b.runJSON("b", "--commit", good, "--workspace", "ws1")
	jobs, _ := reply["jobs"].([]any)
	if code != 0 || reply["status"] != "queued" || reply["commit"] != good || len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "ws1" {
		t.Fatalf("a valid request by name: %d %v", code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || results[0]["status"] != "pass" || stepLabels(b) != "[ws1-b]" || checksRun(b) != "[docs ws1-clean ws2-clean]" {
		t.Fatalf("what the valid request ran: %d %v; steps %s, checks %s", wcode, results, stepLabels(b), checksRun(b))
	}
}

// L82: "a script with mangled paths ran nothing". A repository and a workspace folder whose names have spaces are
// the folders the gate reads, and the checks and steps see the file in them, unchanged. The check that finds BAD in
// that one file would pass if the path had been mangled into folders that are not there.
func TestL82AFolderWithSpacesInItsNameIsReadUnchangedByChecksAndSteps(t *testing.T) {
	b := newBox(t)
	b.repo = filepath.Join(b.tmp, "my repos", "app one")
	if err := os.MkdirAll(b.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	b.git("init", "-q")
	b.git("config", "user.email", "e2e@orthic.local")
	b.git("config", "user.name", "E2E")
	b.git("config", "core.autocrlf", "false")
	b.git("config", "commit.gpgsign", "false")
	b.write("ws one/src.txt", "ws one ok\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "spaced", "cmd": stepCmd("check", b.ledger, "spaced", "ws one/src.txt"), "reads": []string{"ws one"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws one", "reads": []string{"ws one"},
			"b": []string{stepCmd("step", b.ledger, "ws-b", "src.txt")}}},
	})
	good := b.commit("a workspace folder with a space in it")
	b.startServices()
	code, reply := b.runJSON("b")
	if code != 0 || reply["status"] != "queued" || reply["commit"] != good {
		t.Fatalf("a repository whose path has spaces: %d %v", code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || results[0]["status"] != "pass" || stepLabels(b) != "[ws-b]" || checksRun(b) != "[spaced]" {
		t.Fatalf("the step in 'ws one': %d %v; steps %s, checks %s", wcode, results, stepLabels(b), checksRun(b))
	}
	b.write("ws one/src.txt", "BAD\n")
	bad := b.commit("the file in the folder with a space is bad")
	code, reply = b.runJSON("b")
	checks, _ := classA(reply)
	log := ""
	if len(checks) == 1 {
		raw, _ := os.ReadFile(fmt.Sprint(checks[0]["log"]))
		log = string(raw)
	}
	if code != 1 || reply["status"] != "class-a-failed" || reply["commit"] != bad || len(checks) != 1 || checks[0]["status"] != "fail" || !strings.Contains(log, "BAD found in ws one/src.txt") {
		t.Fatalf("the bad file in a folder with a space: %d %v; log %q", code, reply, log)
	}
}

// L33: the host's copy of the dependency allowlist was read where the commit's own declared input should have been,
// and refused what the commit now allowed. Here every reader of one declared input (the Class A check and the
// compile step) reads the input of the commit that was selected: the commit before the edit, the edit, and the
// repair each get their own answer from both, whichever order they are asked in, and an answer is never kept from
// a commit whose input was different.
func TestL33EveryReaderOfADeclaredInputReadsTheSelectedCommitsInput(t *testing.T) {
	b := newBox(t)
	b.write("deps/allow.txt", "FAILB\n") // refuses the compile step's reader: Class A has nothing against it
	b.write("app/src.txt", "ok\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "deps", "cmd": stepCmd("check", b.ledger, "deps", "deps/allow.txt"), "reads": []string{"deps"}}},
		"workspaces": []map[string]any{{"id": "app", "dir": "app", "reads": []string{"app", "deps"},
			"b": []string{stepCmd("step", b.ledger, "app-b", "../deps/allow.txt")}}},
	})
	refusedByStep := b.commit("the allowlist the compile step refuses")
	b.write("deps/allow.txt", "BAD\n") // refuses the Class A reader
	refusedByCheck := b.commit("the allowlist Class A refuses")
	b.write("deps/allow.txt", "ok\n")
	allowed := b.commit("the allowlist now allows the dependency")
	b.startServices()

	asked := func(rev string) (int, map[string]any) { return b.runJSON("b", "--commit", rev) }
	finished := func(reply map[string]any) map[string]any {
		t.Helper()
		_, results := b.waitJobs(reply)
		return results[0]
	}
	// The commit the allowlist refuses in the compile step: Class A passes, and the one job fails in its b step.
	_, reply := asked(refusedByStep)
	if reply["status"] != "queued" {
		t.Fatalf("the first commit: %v", reply)
	}
	if res := finished(reply); res["status"] != "fail" || stepNamed(res, "b:1")["status"] != "fail" {
		t.Fatalf("the compile step did not read the first commit's allowlist: %v", res)
	}
	// The commit the allowlist refuses in Class A: no job, and the check was run again, not answered from the pass.
	checksBefore := len(b.ledgerEvents("check"))
	code, reply := asked(refusedByCheck)
	if code != 1 || reply["status"] != "class-a-failed" || fmt.Sprint(ssotPreflightAFailedChecks(reply)) != "[deps]" || len(ssotPreflightAJobsOf(reply)) != 0 || len(b.ledgerEvents("check")) != checksBefore+1 {
		t.Fatalf("the check did not read the edited allowlist: %d %v", code, reply)
	}
	// The repair: both readers now see the new content, and the compile step runs again, not answered from its failure.
	stepsBefore := len(b.ledgerEvents("step"))
	code, reply = asked(allowed)
	if code != 0 || reply["status"] != "queued" || len(b.ledgerEvents("check")) != checksBefore+2 {
		t.Fatalf("the repaired allowlist: %d %v", code, reply)
	}
	if res := finished(reply); res["status"] != "pass" || stepNamed(res, "b:1")["status"] != "pass" || len(b.ledgerEvents("step")) != stepsBefore+1 {
		t.Fatalf("the compile step did not read the repaired allowlist: %v", res)
	}
	// Selecting the earlier commits again, with the repair at the tip, answers each from its own input.
	_, reply = asked(refusedByStep)
	if reply["status"] != "queued" {
		t.Fatalf("the first commit again: %v", reply)
	}
	if res := finished(reply); res["status"] != "fail" || stepNamed(res, "b:1")["status"] != "fail" {
		t.Fatalf("the first commit again was answered from the allowlist at the tip: %v", res)
	}
	if code, reply = asked(refusedByCheck); code != 1 || reply["status"] != "class-a-failed" || fmt.Sprint(ssotPreflightAFailedChecks(reply)) != "[deps]" {
		t.Fatalf("the second commit again was answered from the allowlist at the tip: %d %v", code, reply)
	}
}

// L41: the command list a commit generates includes the hooks that sign. One that signs in the wrong way (not plain
// words naming the sealed program; or claimed by a stage that is not package) is refused with the whole list, at the
// door of any request, before the compile step that comes first in the list asks for anything.
func TestL41ASigningHookThatBreaksPolicyIsRefusedWithTheWholeListBeforeAnyCompile(t *testing.T) {
	a := asks(t, "", "")
	a.b.startServices()
	signer := a.packageStep()["cmd"].(string)
	for _, bad := range []struct {
		why  string
		set  func()
		said string
	}{
		{"a package hook that starts a second program through a shell",
			func() { a.packageStep()["cmd"] = signer + " && " + plainWords(testStepBin, "ask", "x", "sign", "y") },
			"run without a shell"},
		{"a build hook that claims to sign",
			func() {
				a.packageStep()["cmd"] = signer
				a.ws()["build"] = []any{map[string]any{"cmd": stepCmd("ask", a.b.bin, "sign", a.answers), "signs": a.packageStep()["signs"]}}
			},
			"'signs' is a package step's"},
	} {
		bad.set()
		a.commit(bad.why)
		for _, to := range []string{"b", "build", "package"} {
			code, reply := a.b.runJSON(to, "--workspace", "ws1")
			if code != 2 || reply["status"] != "bad-config" || !strings.Contains(strings.Join(problemsOf(reply), " "), bad.said) || len(ssotPreflightAJobsOf(reply)) != 0 {
				t.Fatalf("%s, asked --to %s: %d %v", bad.why, to, code, reply)
			}
		}
		if exists(a.answers) || len(queued(t, a.b)) != 0 || len(ssotPreflightAJobFolders(a.b)) != 0 {
			t.Fatalf("%s: the compile step asked the gate, or a job was made, before the list was refused", bad.why)
		}
	}
	// Good arm: the same list with the hooks written as policy says is accepted whole, and the compile step runs.
	delete(a.ws(), "build")
	a.ws()["build"] = []any{stepCmd("ask", a.b.bin, "sign", a.answers)}
	a.packageStep()["cmd"] = signer
	a.commit("the signing hook as policy writes it")
	_, reply := a.b.runJSON("b", "--workspace", "ws1")
	if code, results := a.b.waitJobs(reply); reply["status"] != "queued" || code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the list with the hook as policy writes it: %v %v", reply, results)
	}
	if got := a.answered(t); len(got) != 1 || got[0]["op"] != "compile" || got[0]["code"].(float64) != 0 {
		t.Fatalf("the compile step after the list was accepted: %v", got)
	}
}

// L90 and L97: unit tests were first run inside a pack, and a failing one failed the pack late. Here a failing
// fast check, or a failing unit step of the compile list (Class B), stops the request before the package command:
// it starts no package step and keeps no output, however far the request asked to go.
func TestL90L97AFailingFastCheckOrUnitStepStartsNoPackageCommand(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	good := b.git("rev-parse", "HEAD")
	b.startServices()

	// Good arm: the same request on the good commit packages once, and keeps what the package step made.
	code, reply := b.runJSON("package", "--workspace", "ws1", "--commit", good)
	if wcode, results := b.waitJobs(reply); code != 0 || wcode != 0 || results[0]["status"] != "pass" || stepLabels(b) != "[ws1-b ws1-build ws1-pack]" {
		t.Fatalf("the good package request: %d %v %v; steps %s", code, reply, results, stepLabels(b))
	}
	emptied(b)

	// A fast check that fails: no job, and no package step, asked all the way to package.
	b.write("docs/readme.txt", "BAD\n")
	b.commit("a fast check fails")
	code, reply = b.runJSON("package", "--workspace", "ws2")
	if code != 1 || reply["status"] != "class-a-failed" || len(ssotPreflightAJobsOf(reply)) != 0 || fmt.Sprint(ssotPreflightAFailedChecks(reply)) != "[docs]" || stepLabels(b) != "[]" {
		t.Fatalf("a failing fast check asked to package: %d %v; steps %s", code, reply, stepLabels(b))
	}
	// A unit step that fails: the steps after it do not run, the package step among them, and the job is a failure.
	b.write("docs/readme.txt", "docs ok\n")
	b.write("ws2/src.txt", "FAILB\n")
	b.commit("a unit step fails")
	emptied(b)
	code, reply = b.runJSON("package", "--workspace", "ws2")
	wcode, results := b.waitJobs(reply)
	steps, _ := results[0]["steps"].([]any)
	if reply["status"] != "queued" || code != 0 || wcode != 1 || results[0]["status"] != "fail" || len(steps) != 3 ||
		stepNamed(results[0], "b:1")["status"] != "fail" || stepNamed(results[0], "build:1")["status"] != "not-run" || stepNamed(results[0], "package:1")["status"] != "not-run" {
		t.Fatalf("a failing unit step asked to package: %v %d %v", reply, wcode, results)
	}
	if got := stepLabels(b); got != "[ws2-b]" {
		t.Fatalf("the steps that ran: %s", got)
	}
	if kept, _ := filepath.Glob(filepath.Join(b.buildDir(), "**", "ws2-pack.out")); len(kept) != 0 {
		t.Fatalf("the package step's output exists: %v", kept)
	}
	if out, ok := results[0]["outputs"]; ok && out != nil && fmt.Sprint(out) != "[]" && fmt.Sprint(out) != "map[]" {
		t.Fatalf("the failed job kept an output: %v", out)
	}
}

// L101: the registry's release admission (pin freshness, signing secrets) refused runs that had no release to make.
// A step list whose package stage needs what only a release host has (a packaging program this machine lacks, a
// signing program that is not the sealed one) must not stand in the way of the preflight, the compile step, or the
// build; it is refused only for the request that goes as far as package, and says which program.
func TestL101ReleaseOnlyToolsAreNotNeededByPreflightOrCompile(t *testing.T) {
	a := asks(t, strings.Repeat("0", 64), "") // a signing program that is not the sealed one
	a.ws()["package"] = append(a.ws()["package"].([]any), "gate-no-such-packager --release")
	a.commit("a package stage that needs what only a release host has")
	a.b.startServices()
	b := a.b

	if code, reply := b.runJSON("preflight"); code != 0 || reply["status"] != "pass" || len(ssotPreflightAJobsOf(reply)) != 0 {
		t.Fatalf("the preflight of a list with a release-only package stage: %d %v", code, reply)
	}
	for _, to := range []string{"b", "build"} {
		code, reply := b.runJSON(to, "--workspace", "ws1")
		if wcode, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 || wcode != 0 || results[0]["status"] != "pass" {
			t.Fatalf("--to %s of a list with a release-only package stage: %d %v %v", to, code, reply, results)
		}
	}
	if got := a.answered(t); len(got) != 2 || got[0]["op"] != "compile" || got[1]["op"] != "sign" { // the b step compiled, the build step asked to sign (and was refused)
		t.Fatalf("the steps that ran for preflight, b and build: %v", got)
	}
	jobs := ssotPreflightAJobFolders(b)
	code, reply := b.runJSON("package", "--workspace", "ws1")
	if code == 0 || !strings.Contains(fmt.Sprint(reply["error"]), "nothing ran: programs the steps need are not on this machine") || !strings.Contains(fmt.Sprint(reply["error"]), "gate-no-such-packager") {
		t.Fatalf("--to package of a list whose packager is not here: %d %v", code, reply)
	}
	if got := ssotPreflightAJobFolders(b); fmt.Sprint(got) != fmt.Sprint(jobs) {
		t.Fatalf("a request refused for a missing program made a job: %v, were %v", got, jobs)
	}
}

// L102: Apple and Linux clippy rows were planned and sent to the Windows broker. A check, a workspace or a step that
// names another system is not in the plan on this one: it is not run, its program is not asked for, and its
// workspace is not there to be named, however the request is made.
func TestL102WhatIsForAnotherSystemIsNotPlannedNorRunHere(t *testing.T) {
	here, other := strings.Replace(runtime.GOOS, "darwin", "macos", 1), "windows"
	if here == "windows" {
		other = "linux"
	}
	b := newBox(t)
	b.write("app/src.txt", "app ok\n")
	b.write("native/src.txt", "native ok\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "here", "cmd": stepCmd("check", b.ledger, "here", "app/src.txt"), "reads": []string{"app"}},
			{"id": "there", "cmd": "gate-no-such-linter " + other, "systems": []string{other}},
			{"id": "there-fails", "cmd": stepCmd("fail"), "systems": []string{other}, "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{
			{"id": "app", "dir": "app", "reads": []string{"app"}, "b": []any{
				stepCmd("step", b.ledger, "app-b", "src.txt"),
				map[string]any{"cmd": "gate-no-such-clippy --target " + other, "systems": []string{other}},
			}, "build": []any{
				stepCmd("step", b.ledger, "app-build", "src.txt"),
				map[string]any{"cmd": stepCmd("fail"), "systems": []string{other}},
			}},
			{"id": "native", "dir": "native", "systems": []string{other}, "reads": []string{"native"},
				"b": []string{stepCmd("step", b.ledger, "native-b", "src.txt")}},
		},
	})
	sha := b.commit("a plan with work for another system in it")
	b.startServices()

	code, reply := b.runJSON("build")
	jobs, _ := reply["jobs"].([]any)
	if code != 0 || reply["status"] != "queued" || reply["commit"] != sha || len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "app" {
		t.Fatalf("a plan with another system's work in it, asked for build: %d %v", code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || results[0]["status"] != "pass" || len(results[0]["steps"].([]any)) != 2 {
		t.Fatalf("the job: %d %v", wcode, results)
	}
	if got := stepLabels(b); got != "[app-b app-build]" || checksRun(b) != "[here]" {
		t.Fatalf("what ran: steps %s, checks %s", got, checksRun(b))
	}
	// The other system's workspace is not in this system's plan: naming it is an unknown workspace, nothing is queued.
	emptied(b)
	code, reply = b.runJSON("b", "--workspace", "native")
	if code != 2 || reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "unknown workspace: native") {
		t.Fatalf("a workspace for another system, named: %d %v", code, reply)
	}
	if len(b.ledgerEvents("")) != 0 || len(ssotPreflightAJobFolders(b)) != 1 {
		t.Fatalf("a request for another system's workspace did work: %v %v", b.ledgerEvents(""), ssotPreflightAJobFolders(b))
	}
}

// L105: static errors were first met while compiling, one fix after each failed run. Seeded with several of each
// kind a request can refuse for without compiling, the answer names every one of that kind at once: every problem of
// a broken step list, every program this machine lacks, every failing check; and nothing compiles for any of them.
func TestL105EveryStaticFailureOfAKindIsNamedInOneAnswerBeforeAnyCompile(t *testing.T) {
	b := newBox(t)
	b.write("ws1/src.txt", "ws1 ok\n")
	b.write("docs/readme.txt", "docs ok\n")
	b.startServices()

	// Three problems in the step list: each is said, in the one answer.
	b.write("gate.json", `{"checks": [{"id": "a", "cmd": "true", "reads": ["../outside"]}, {"id": "b", "cmd": "true", "reads": ["/abs"]}], "workspaces": [{"id": "w", "dir": "../up", "b": []}], "extra": 1}`)
	b.commit("a step list with several problems")
	code, reply := b.runJSON("build")
	problems, _ := reply["problems"].([]any)
	joined := fmt.Sprint(problems)
	if code != 2 || reply["status"] != "bad-config" || len(problems) < 4 || !strings.Contains(joined, "../outside") && !strings.Contains(joined, "reads") || !strings.Contains(joined, "extra") || !strings.Contains(joined, "dir") {
		t.Fatalf("a step list with several problems: %d %v", code, reply)
	}
	ssotPreflightANothingRan(t, b, "a broken step list")

	// Three programs the machine lacks, in a check, a compile step and the package stage: all three, one answer.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "lint", "cmd": "gate-missing-lint src", "reads": []string{"ws1"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			"b":       []string{"gate-missing-tsc --noEmit"},
			"package": []string{"gate-missing-packer --release"}}},
	})
	b.commit("three programs that are not here")
	code, reply = b.runJSON("package")
	said := fmt.Sprint(reply["error"])
	if code == 0 || !strings.Contains(said, "gate-missing-lint") || !strings.Contains(said, "gate-missing-tsc") || !strings.Contains(said, "gate-missing-packer") {
		t.Fatalf("three missing programs: %d %v", code, reply)
	}
	ssotPreflightANothingRan(t, b, "missing programs")

	// Three failing checks of different kinds, and one that passes: all three failures, the pass beside them, no job.
	b.write("docs/readme.txt", "BAD\n")
	b.write("ws1/bad.txt", "BAD\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "docs", "cmd": stepCmd("check", b.ledger, "docs", "docs/readme.txt"), "reads": []string{"docs"}},
			{"id": "exit-seven", "cmd": stepCmd("fail", "7"), "reads": []string{"ws1"}},
			{"id": "ws1-bad", "cmd": stepCmd("check", b.ledger, "ws1-bad", "ws1/bad.txt"), "reads": []string{"ws1"}},
			{"id": "fine", "cmd": stepCmd("check", b.ledger, "fine", "ws1/src.txt"), "reads": []string{"ws1"}},
		},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("step", b.ledger, "ws1-b", "src.txt")}}},
	})
	sha := b.commit("three checks that fail and one that does not")
	code, reply = b.runJSON("build")
	checks, counts := classA(reply)
	passed := 0
	for _, c := range checks {
		if c["status"] == "pass" {
			passed++
		}
	}
	if code != 1 || reply["status"] != "class-a-failed" || reply["commit"] != sha || fmt.Sprint(ssotPreflightAFailedChecks(reply)) != "[docs exit-seven ws1-bad]" || passed != 1 ||
		counts["failed"].(float64) != 3 || len(ssotPreflightAJobsOf(reply)) != 0 {
		t.Fatalf("three failing checks: %d %v", code, reply)
	}
	if len(b.ledgerEvents("step")) != 0 || len(queued(t, b)) != 0 || len(ssotPreflightAJobFolders(b)) != 0 {
		t.Fatalf("a compile step ran or a job was made for a commit with failing checks: %v", b.ledgerEvents("step"))
	}
}
