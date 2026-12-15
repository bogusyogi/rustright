package e2e_test

import (
	"bytes"
	"context"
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

// SSOT lifecycle rows (L20 L69 L74 L96 L98 L100 L112 L114 L116 L123 L124 L140 L172 L203 L214, and the portable
// part of L38 and L117): one test for each way the gate's services, jobs, queue, cancellation and recovery were
// recorded to fail. Each drives the built gate binary and its two services as processes.

// ssotLifecycleWorkspaces writes a repository of one workspace for each name, each with a b step. A name that has
// a hold file in holds is held (the step waits while the file exists); the others take a moment and write the
// ledger. Every workspace reads only its own folder.
func ssotLifecycleWorkspaces(b *envBox, names []string, holds map[string]string) {
	b.t.Helper()
	var workspaces []map[string]any
	for _, name := range names {
		b.write(name+"/src.txt", name+"\n")
		step := stepCmd("step", b.ledger, name+"-b", "src.txt", "0.3")
		if hold := holds[name]; hold != "" {
			step = stepCmd("hold", hold)
		}
		workspaces = append(workspaces, map[string]any{"id": name, "dir": name, "reads": []string{name}, "b": []string{step}})
	}
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": workspaces,
	})
	b.commit("workspaces " + strings.Join(names, " "))
}

// ssotLifecycleStatus is `gate status --json`.
func ssotLifecycleStatus(t *testing.T, b *envBox) map[string]any {
	t.Helper()
	code, out, errOut := b.gate("status", "--json")
	var st map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil {
		t.Fatalf("gate status --json: %d %s%s", code, out, errOut)
	}
	return st
}

// ssotLifecycleJob is `gate status <job> --json`: where the gate says a job is.
func ssotLifecycleJob(t *testing.T, b *envBox, job string) map[string]any {
	t.Helper()
	code, out, errOut := b.gate("status", job, "--json")
	var st map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil {
		t.Fatalf("gate status %s --json: %d %s%s", job, code, out, errOut)
	}
	return st
}

// ssotLifecycleAge rewrites a service's heartbeat file so that it says the service last wrote it an hour ago.
func ssotLifecycleAge(t *testing.T, b *envBox, name string) {
	t.Helper()
	path := filepath.Join(b.home, "state", name+".alive")
	var beat map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &beat) != nil {
		t.Fatalf("the %s heartbeat: %v %s", name, err, raw)
	}
	beat["at"] = float64(time.Now().Add(-time.Hour).UnixNano()) / 1e9
	raw, _ = json.Marshal(beat)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// ssotLifecycleHeld is a repository of two workspaces whose first is held by a b step the test releases, with the
// services up, and the job of the held one running.
func ssotLifecycleHeld(t *testing.T) (b *envBox, job string, release func()) {
	t.Helper()
	b = newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	ssotLifecycleWorkspaces(b, []string{"busy", "other"}, map[string]string{"busy": hold})
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "busy")
	job = jobIDs(reply)[0]
	laneState(t, b, "running", job)
	return b, job, func() { _ = os.Remove(hold) }
}

// L38/L117/L148. Recover an interrupted real job with a stale process number.
// All processes, including the unrelated bystander, are private to this test.
// The live bystander must keep running while the next workspace makes progress.
func TestRecoveredJobIgnoresUnrelatedLiveProcessNamedInOldRecord(t *testing.T) {
	b, job, release := ssotLifecycleHeld(t)
	state := laneState(t, b, "running", job)
	broker := b.procs[len(b.procs)-1]
	if err := broker.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = broker.Wait()
	b.procs = b.procs[:len(b.procs)-1]
	kill(t, state["runner_pid"])
	gone(t, state["runner_pid"], "interrupted runner")
	release()
	gone(t, state["step_pid"], "original step")

	hold := b.held(filepath.Join(b.tmp, "independent"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, testStepBin, "hold", hold)
	apart(child)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(hold)
		if err := child.Wait(); err != nil {
			t.Errorf("independent process did not exit normally: %v", err)
		}
	}()
	pid := child.Process.Pid
	state["runner_pid"], state["step_pid"] = pid, pid
	state["boot"], state["leader_start"] = "another boot", "another start time"
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(b.home, "state", "running", job+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	b.startService("broker")
	result := resultOf(t, b, job)
	if result["status"] != "interrupted" || result["outcome"] != "infrastructure" ||
		result["reason"] != "the runner stopped while this job was running" || !pidAlive(pid) {
		t.Fatalf("recovery followed an unrelated process in the stale record: %v", result)
	}
	_, next := b.runJSON("b", "--workspace", "other")
	if code, results := b.waitJobs(next); code != 0 || len(results) != 1 || results[0]["status"] != "pass" || !pidAlive(pid) {
		t.Fatalf("an unrelated live process prevented independent progress: %d %v", code, results)
	}
}

func TestL20L100ABusyServiceIsUpWhateverItsHeartbeatSays(t *testing.T) {
	// 1 December: a broker busy with a job was read as silent (its status probe waited on it), and a run was refused
	// for it. A service is up while it holds its lock, however old the heartbeat it wrote at its start; one that
	// does not hold it is down, however fresh the heartbeat.
	b, job, release := ssotLifecycleHeld(t)
	for _, name := range []string{"gate", "broker"} {
		ssotLifecycleAge(t, b, name)
	}
	st := ssotLifecycleStatus(t, b)
	if st["gate"] != true || st["broker"] != true {
		t.Fatalf("a busy broker whose heartbeat is an hour old was read as down: gate=%v broker=%v", st["gate"], st["broker"])
	}
	if running, _ := st["running"].([]any); len(running) != 1 || running[0].(map[string]any)["id"] != job {
		t.Fatalf("the busy broker's job is not the one status names as running: %v", st["running"])
	}
	// a new request is taken and queued behind the busy one, not refused as made to a service that is down
	code, reply := b.runJSON("b", "--workspace", "other")
	if code != 0 || reply["status"] != "queued" || len(jobIDs(reply)) != 1 {
		t.Fatalf("a request made to a busy broker whose heartbeat is an hour old: %d %v", code, reply)
	}
	code, reply = b.runJSON("check")
	if code != 0 || reply["status"] != "pass" {
		t.Fatalf("a check made to a gate service whose heartbeat is an hour old: %d %v", code, reply)
	}
	// the defect arm: the broker is killed. Its lock goes with it, and a heartbeat file made fresh does not bring it back.
	broker := b.procs[1]
	pid := broker.Process.Pid
	_ = broker.Process.Kill()
	_, _ = broker.Process.Wait()
	b.procs = b.procs[:1]
	gone(t, float64(pid), "the killed broker")
	beat, _ := json.Marshal(map[string]any{"pid": pid, "at": float64(time.Now().UnixNano()) / 1e9})
	if err := os.WriteFile(filepath.Join(b.home, "state", "broker.alive"), beat, 0o644); err != nil {
		t.Fatal(err)
	}
	if st := ssotLifecycleStatus(t, b); st["broker"] != false || st["gate"] != true {
		t.Fatalf("a killed broker with a fresh heartbeat file: gate=%v broker=%v", st["gate"], st["broker"])
	}
	release()
}

func TestL123AnInvalidOrExcessiveCoreShareNeverExceedsTheHostLimit(t *testing.T) {
	// 9 December: a core share above 80% was accepted on the Dell and the Mac. Here a self-hosted runner is that
	// kind of machine (GITHUB_ACTIONS without a GitHub-hosted runner is not a machine of every core: audit of 11
	// December, R5). Whatever GATE_CORE_SHARE says, a step is given no more cores than 80% of the machine's, and a
	// share that is not a finite number is the default; the GitHub-hosted runner's own policy (every core) stands.
	cores := runtime.NumCPU()
	most, every := max(1, int(float64(cores)*0.8)), cores
	if most == every {
		t.Fatalf("this machine's %d cores make 80%% and 100%% the same budget: the limit cannot be told from the cloud's", cores)
	}
	given := func(runner, share string) string {
		b := newBox(t)
		b.env["GITHUB_ACTIONS"], b.env["RUNNER_ENVIRONMENT"] = "true", runner
		if share == "unset" {
			delete(b.env, "GATE_CORE_SHARE")
		} else {
			b.env["GATE_CORE_SHARE"] = share
		}
		witness := filepath.Join(b.tmp, "jobs.txt")
		b.write("ws/src.txt", "x\n")
		b.writeConfig(map[string]any{
			"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("env", witness, "GATE_JOBS", "CARGO_BUILD_JOBS")}}},
		})
		b.commit("a step that says its budget")
		if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
			t.Fatalf("GATE_CORE_SHARE=%q on %s: gate ci: %d %v", share, runner, code, reply)
		}
		raw, err := os.ReadFile(witness)
		if err != nil {
			t.Fatalf("GATE_CORE_SHARE=%q on %s: the step wrote nothing: %v", share, runner, err)
		}
		return string(raw)
	}
	for _, share := range []string{"1.0", "1", "2", "1000", "NaN", "Inf", "+Inf", "-Inf", "not-a-number", "unset"} {
		if got, want := given("self-hosted", share), fmt.Sprintf("%d:%d", most, most); got != want {
			t.Fatalf("GATE_CORE_SHARE=%s on a machine held to 80%%: a step was given %q cores, want %q (80%% of %d)", share, got, want, cores)
		}
	}
	if got, want := given("self-hosted", "0.5"), fmt.Sprintf("%d:%d", max(1, int(float64(cores)*0.5)), max(1, int(float64(cores)*0.5))); got != want {
		t.Fatalf("a valid share of 0.5 on a machine held to 80%%: %q, want %q", got, want)
	}
	// the hosted runner's policy is its own: every core, whatever the local limit
	for _, share := range []string{"1.0", "1000", "NaN", "unset"} {
		if got, want := given("github-hosted", share), fmt.Sprintf("%d:%d", every, every); got != want {
			t.Fatalf("GATE_CORE_SHARE=%s on a GitHub-hosted runner: %q cores, want %q (every core)", share, got, want)
		}
	}
}

func TestL116AResultThatCannotBeWrittenKeepsTheStateAndNoPassIsInvented(t *testing.T) {
	// A runner whose job's result could not be written kept the job's place and its lock (19 November). The
	// result's place is made one that cannot be written: the runner ends without a result, the broker keeps the
	// record of the job rather than lose it, nothing says the job passed, and once the place can be written the
	// broker closes the job as interrupted and the next job runs.
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	ssotLifecycleWorkspaces(b, []string{"stuck", "after"}, map[string]string{"stuck": hold})
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "stuck")
	job := jobIDs(reply)[0]
	state := laneState(t, b, "running", job)
	_, next := b.runJSON("b", "--workspace", "after")
	result := filepath.Join(b.home, "jobs", job, "result.json")
	if err := os.MkdirAll(result, 0o755); err != nil { // a folder where the result's file goes
		t.Fatal(err)
	}
	_ = os.Remove(hold) // the step ends, and the runner has a pass it cannot write
	gone(t, state["runner_pid"], "the runner that could not write its result")
	record := filepath.Join(b.home, "state", "running", job+".json")
	waitFor(t, "the broker to try to close the job and fail", func() bool {
		log, _ := os.ReadFile(filepath.Join(b.home, "logs", "broker.log"))
		return strings.Contains(string(log), "end "+job+" interrupted")
	})
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record of a job whose result could not be written was dropped: %v", err)
	}
	if st, err := os.Stat(result); err != nil || !st.IsDir() {
		t.Fatalf("something took the place of the result: %v", err)
	}
	if status := ssotLifecycleJob(t, b, job)["status"]; status == "pass" {
		t.Fatal("a job whose result was never written is reported as a pass")
	}
	if left := filepath.Join(b.home, "queue", "*.json"); len(ssotLifecycleGlob(left)) != 1 {
		t.Fatalf("the next job did not stay queued behind a job still on record: %v", ssotLifecycleGlob(left))
	}
	// the place can be written again: the job is closed as interrupted, its record goes, and the queue moves
	if err := os.Remove(result); err != nil {
		t.Fatal(err)
	}
	res := resultOf(t, b, job)
	if res["status"] != "interrupted" || res["outcome"] != "infrastructure" || !strings.Contains(fmt.Sprint(res["reason"]), "the runner stopped while this job was running") {
		t.Fatalf("the job whose result could not be written, closed: %v", res)
	}
	if code, results := b.waitJobs(next); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next job after recovery: %d %v", code, results)
	}
	waitFor(t, "the dead job's record to go", func() bool { _, err := os.Stat(record); return err != nil })
	nothingLeft(t, b, job)
}

func ssotLifecycleGlob(pattern string) []string {
	found, _ := filepath.Glob(pattern)
	return found
}

// ssotLifecycleRun runs the gate with a deadline of its own, so a test of a defect that makes the gate wait forever
// ends with the failure and not with the whole run's.
func ssotLifecycleRun(b *envBox, within time.Duration, args ...string) (int, string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	c := exec.CommandContext(ctx, b.bin, args...)
	c.Dir, c.Env = b.repo, b.envList()
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	if ctx.Err() != nil {
		return -1, out.String()
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), out.String()
	}
	return 0, out.String()
}

func TestL203CancelWhileWaitingForTrimReleasesTheWaiterAndTheNextRequestRuns(t *testing.T) {
	// A job waits while gate trim holds the build folders. Cancelled there it must end at once with its own
	// reason, touch nothing, leave what an earlier job built valid, and let the next request run once trim lets go.
	b := newBox(t)
	ssotLifecycleWorkspaces(b, []string{"keep", "waiter", "next"}, nil)
	b.startServices()
	_, first := b.runJSON("b", "--workspace", "keep")
	if code, results := b.waitJobs(first); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the earlier job: %d %v", code, results)
	}
	release := hold(t, filepath.Join(b.home, "state", "workspace-retention.lock")) // as gate trim holds it
	defer func() { release() }()
	_, reply := b.runJSON("b", "--workspace", "waiter")
	job := jobIDs(reply)[0]
	laneState := filepath.Join(b.home, "state", "running", job+".json")
	waitFor(t, "the job to be on record as running", func() bool { _, err := os.Stat(laneState); return err == nil })
	_, nextReply := b.runJSON("b", "--workspace", "next")
	if n := ran(b, "step", "waiter-b"); n != 0 {
		t.Fatalf("the job ran %d steps while trim held the folders", n)
	}
	code, out := ssotLifecycleRun(b, 15*time.Second, "cancel", job)
	if code != 0 || !strings.Contains(out, "cancelled running job") {
		t.Fatalf("the job waiting for trim was not released by cancel while trim still held the folders: %d %s", code, out)
	}
	res := resultOf(t, b, job)
	if res["status"] != "cancelled" || res["outcome"] != "cancelled" || !strings.Contains(fmt.Sprint(res["reason"]), "cancelled by name while it was running") {
		t.Fatalf("the cancelled waiter's result: %v", res)
	}
	if n := ran(b, "step", "waiter-b"); n != 0 {
		t.Fatalf("the cancelled job ran %d steps", n)
	}
	release()
	if code, results := b.waitJobs(nextReply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next request after trim let go: %d %v", code, results)
	}
	// what the earlier job made is still valid: asked again, it is served whole and nothing runs
	if _, again := b.runJSON("b", "--workspace", "keep"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 || ran(b, "step", "keep-b") != 1 {
		t.Fatalf("the earlier job's product was not preserved: %v", again)
	}
	// and the cancelled commit has no stored pass
	_, again := b.runJSON("b", "--workspace", "waiter")
	if again["status"] != "queued" {
		t.Fatalf("the cancelled job was taken for a pass: %v", again)
	}
	b.waitJobs(again)
	nothingLeft(t, b, job)
}

func TestL98L124ACancelledRunLeavesOneDurableResultAndFreesTheLaneForTheNextJob(t *testing.T) {
	// A run left with no end and no record of who stopped it (1 December); a cancelled tool was said to leak the
	// capacity it held (9 December). One job is cancelled while its step runs and another while it is queued: each
	// has one durable result that says it was cancelled and why, the step and what it started are gone, the
	// compile lane is free, and the next job runs once.
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	ssotLifecycleWorkspaces(b, []string{"busy", "queued", "next"}, map[string]string{"busy": hold})
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "busy")
	job := jobIDs(reply)[0]
	state := laneState(t, b, "running", job)
	_, queuedReply := b.runJSON("b", "--workspace", "queued")
	_, nextReply := b.runJSON("b", "--workspace", "next")
	queuedJob := jobIDs(queuedReply)[0]
	// the queued one is cancelled by name before it starts
	if code, out := ssotLifecycleRun(b, 20*time.Second, "cancel", queuedJob); code != 0 || !strings.Contains(out, "cancelled queued job") {
		t.Fatalf("cancel of a queued job: %d %s", code, out)
	}
	res := jobResult(b, queuedJob)
	if res == nil || res["status"] != "cancelled" || res["outcome"] != "cancelled" || res["reason"] != "cancelled before it started; nothing ran" || res["workspace"] != "queued" || res["ended"] == nil {
		t.Fatalf("the job cancelled in the queue: %v", res)
	}
	// the running one is cancelled mid-step
	if code, out := ssotLifecycleRun(b, 15*time.Second, "cancel", job); code != 0 || !strings.Contains(out, "cancelled running job") {
		t.Fatalf("cancel of a running job: %d %s", code, out)
	}
	res = resultOf(t, b, job)
	if res["status"] != "cancelled" || res["outcome"] != "cancelled" || !strings.Contains(fmt.Sprint(res["reason"]), "cancelled by name") ||
		res["workspace"] != "busy" || res["commit"] == nil || res["started"] == nil || res["ended"] == nil || res["job"] != job {
		t.Fatalf("the cancelled running job's result lacks status, reason or identity: %v", res)
	}
	first, _ := os.ReadFile(filepath.Join(b.home, "jobs", job, "result.json"))
	gone(t, state["step_pid"], "the cancelled job's step")
	if code, results := b.waitJobs(nextReply); code != 0 || results[0]["status"] != "pass" || ran(b, "step", "next-b") != 1 {
		t.Fatalf("the next job after the cancel: %d %v; next-b ran %d times", code, results, ran(b, "step", "next-b"))
	}
	if ran(b, "step", "queued-b") != 0 {
		t.Fatal("the job cancelled in the queue ran")
	}
	// the lane the cancelled step held is free (taken here as the gate takes it), not leaked
	code, out, _ := b.gate("paths", "--json")
	var layout map[string]string
	if code != 0 || json.Unmarshal([]byte(out), &layout) != nil || layout["compile_lane_lock"] == "" {
		t.Fatalf("gate paths: %d %s", code, out)
	}
	if release, ok := holdLock(layout["compile_lane_lock"]); !ok {
		t.Fatal("the compile lane is still held after the cancelled job and the next one ended")
	} else {
		release()
	}
	// one durable result: it is the same after the services are stopped and started again, and says the same
	b.stopServices()
	b.startServices()
	again, _ := os.ReadFile(filepath.Join(b.home, "jobs", job, "result.json"))
	if !bytes.Equal(first, again) {
		t.Fatalf("the cancelled job's result changed across a restart:\n%s\n%s", first, again)
	}
	if st := ssotLifecycleJob(t, b, job); st["status"] != "cancelled" || st["reason"] != res["reason"] {
		t.Fatalf("status of the cancelled job after a restart: %v", st)
	}
	if code, _, _ := b.gate("wait", job, "--timeout", "5"); code != 1 { // never read as a pass
		t.Fatalf("gate wait on a cancelled job: %d", code)
	}
	nothingLeft(t, b, job)
}

func TestL74ChecksAndPreflightAnswerWhileACompileHoldsTheLane(t *testing.T) {
	// 29 November: an acceptance script waited for "no other gate run" before it would check anything. Preflight
	// (the checks, Class A) and another request's admission belong to no compile: while one job's compile step is
	// held in the lane, a request for new checks on a new commit is answered at once, and the held job goes on.
	b, job, release := ssotLifecycleHeld(t)
	b.write("other/src.txt", "a new commit that the checks read\n")
	cfg := map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")},
			{"id": "reads-other", "cmd": stepCmd("check", b.ledger, "reads-other", "other/src.txt"), "reads": []string{"other"}}},
		"workspaces": []map[string]any{
			{"id": "busy", "dir": "busy", "reads": []string{"busy"}, "b": []string{stepCmd("hold", filepath.Join(b.tmp, "hold"))}},
			{"id": "other", "dir": "other", "reads": []string{"other"}, "b": []string{stepCmd("step", b.ledger, "other-b", "src.txt", "0.3")}}},
	}
	b.writeConfig(cfg)
	b.commit("new checks while the compile is held")
	for _, to := range []string{"check", "preflight"} {
		code, out := ssotLifecycleRun(b, 15*time.Second, "run", "--to", to, "--json")
		var reply map[string]any
		if code != 0 || json.Unmarshal([]byte(out), &reply) != nil || reply["status"] != "pass" {
			t.Fatalf("gate run --to %s while a compile holds the lane did not answer a pass (%d): %s", to, code, out)
		}
	}
	if n := ran(b, "check", "reads-other"); n != 1 {
		t.Fatalf("the new check ran %d times beside the held compile, want once", n)
	}
	if st := ssotLifecycleJob(t, b, job); st["status"] != "running" {
		t.Fatalf("the held compile did not stay running while the checks were answered: %v", st)
	}
	release()
	if res := resultOf(t, b, job); res["status"] != "pass" {
		t.Fatalf("the held job: %v", res)
	}
}

func ssotLifecycleManyWorkspaces(n int) []string {
	var names []string
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("w%d", i))
	}
	return names
}

func TestL69TheQueueTakesEveryRequestWhileTheDeadlineHoldsAndRefusesOnlyWhenItCannot(t *testing.T) {
	// 29 November: a window of four requests lost 13 test rows to the deadline. Requests are queued (none is
	// dropped by a count), each keeps the job identity it was given, and the contention is accounted inside the
	// one 60-minute deadline: a request that cannot fit behind the queued work is refused whole, naming why, with
	// nothing queued; one that fits is queued however many are ahead.
	b := newBox(t)
	ssotLifecycleWorkspaces(b, ssotLifecycleManyWorkspaces(8), nil)
	b.timed("b", 100) // the machine's record: each workspace's b step takes 100 s
	b.startService("serve")
	seen := map[string]bool{}
	for _, name := range ssotLifecycleManyWorkspaces(8) {
		code, reply := b.runJSON("b", "--workspace", name)
		ids := jobIDs2(reply)
		if code != 0 || reply["status"] != "queued" || len(ids) != 1 || seen[ids[0]] {
			t.Fatalf("request %s of eight, 100 s each behind %d queued: it was not queued with a job of its own: %d %v", name, len(seen), code, reply)
		}
		seen[ids[0]] = true
	}
	queue := ssotLifecycleGlob(filepath.Join(b.home, "queue", "*.json"))
	if len(queue) != 8 {
		t.Fatalf("eight requests accepted, %d jobs queued: %v", len(queue), queue)
	}
	for _, path := range queue {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		if !seen[id] {
			t.Fatalf("queued job %s is not one a request was given", id)
		}
	}
	// the defect arm: 1500 s each. The second fits behind the first; the third would end at 4,500 s.
	c := newBox(t)
	ssotLifecycleWorkspaces(c, ssotLifecycleManyWorkspaces(4), nil)
	c.timed("b", 1500)
	c.startService("serve")
	for i, name := range ssotLifecycleManyWorkspaces(2) {
		if code, reply := c.runJSON("b", "--workspace", name); code != 0 || reply["status"] != "queued" {
			t.Fatalf("request %d of 1500 s that fits in the hour: %d %v", i+1, code, reply)
		}
	}
	code, reply := c.runJSON("b", "--workspace", "w2")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "over-60m: this request is estimated at 1500 s, behind 3000 s of queued work") ||
		!strings.Contains(fmt.Sprint(reply["error"]), "nothing was queued") {
		t.Fatalf("a request that cannot fit in the hour behind the queue: %d %v", code, reply)
	}
	if left := ssotLifecycleGlob(filepath.Join(c.home, "queue", "*.json")); len(left) != 2 {
		t.Fatalf("the refused request left jobs in the queue: %v", left)
	}
}

func jobIDs2(reply map[string]any) []string {
	if _, ok := reply["jobs"].([]any); !ok {
		return nil
	}
	return jobIDs(reply)
}

func TestL96AJobQueuedBehindAHeldJobIsNotStoppedByTheWaitButEndsAtItsOwnDeadline(t *testing.T) {
	// 2 December: runs were stopped by a limit on the gap between broker jobs (2.0 s and up). Waiting in the queue
	// is not a failure: a job queued behind a held one for longer than any such gap is still queued, and runs and
	// passes when the lane is free. The whole request's deadline is what ends a queued job, with its reason and
	// without running, and the other jobs go on.
	b, job, release := ssotLifecycleHeld(t)
	b.write("late/src.txt", "late\n")
	_, after := b.runJSON("b", "--workspace", "other")
	afterJob := jobIDs(after)[0]
	ssotLifecycleWorkspacesAdd(t, b)
	_, late := b.runJSON("b", "--workspace", "late")
	lateJob := jobIDs(late)[0]
	// the late job's request has used its time: its record in the queue says so
	path := filepath.Join(b.home, "queue", lateJob+".json")
	var queued map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &queued) != nil {
		t.Fatalf("the queued job's record: %v %s", err, raw)
	}
	queued["deadline"] = float64(time.Now().Add(-time.Second).UnixNano()) / 1e9
	raw, _ = json.Marshal(queued)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the job past its deadline to end", func() bool { return jobResult(b, lateJob) != nil })
	res := jobResult(b, lateJob)
	if res["status"] != "cancelled" || !strings.HasPrefix(fmt.Sprint(res["reason"]), "over-deadline: the request's time (G16) ran out while this job was queued; nothing ran") || ran(b, "step", "late-b") != 0 {
		t.Fatalf("the queued job past its deadline: %v", res)
	}
	// necessary queueing: the other queued job waits well past 2 s behind the held one and is still queued
	for begun := time.Now(); time.Since(begun) < 3*time.Second; time.Sleep(100 * time.Millisecond) {
		if st := ssotLifecycleJob(t, b, afterJob); st["status"] != "queued" {
			t.Fatalf("a job queued behind a held one was stopped after %s of waiting: %v", time.Since(begun).Round(time.Millisecond), st)
		}
	}
	release()
	if res := resultOf(t, b, job); res["status"] != "pass" {
		t.Fatalf("the held job: %v", res)
	}
	if code, results := b.waitJobs(after); code != 0 || results[0]["status"] != "pass" || ran(b, "step", "other-b") != 1 {
		t.Fatalf("the job that waited: %d %v", code, results)
	}
}

// ssotLifecycleWorkspacesAdd adds a workspace "late" to the repository's step list and commits it.
func ssotLifecycleWorkspacesAdd(t *testing.T, b *envBox) {
	t.Helper()
	var cfg map[string]any
	raw, err := os.ReadFile(filepath.Join(b.repo, "gate.json"))
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		t.Fatalf("gate.json: %v", err)
	}
	cfg["workspaces"] = append(cfg["workspaces"].([]any), map[string]any{"id": "late", "dir": "late", "reads": []string{"late"},
		"b": []string{stepCmd("step", b.ledger, "late-b", "src.txt", "0.3")}})
	b.writeConfig(map[string]any{"_no_standard": true, "checks": cfg["checks"], "workspaces": cfg["workspaces"]})
	b.commit("a late workspace")
}

func TestL112ManyCallsOnOneBuildFolderCompileOneAtATimeAndTheWaitIsAccounted(t *testing.T) {
	// 3 December: eleven calls sharing one build folder were sent together and ten waited unstarted behind one
	// cold compile, their queue read as 0. Calls queue; only one compile owns the shared build folder at any
	// moment (no two steps overlap); and each request's reply accounts for the work queued ahead of it.
	b := newBox(t)
	names := ssotLifecycleManyWorkspaces(6)
	ssotLifecycleWorkspaces(b, names, nil)
	b.timed("b", 30) // each b step is estimated at 30 s
	b.startService("serve")
	var replies []map[string]any
	for k, name := range names {
		_, reply := b.runJSON("b", "--workspace", name)
		est, _ := reply["estimate"].(map[string]any)
		if reply["status"] != "queued" || est == nil || est["queued_ahead"] != float64(30*k) {
			t.Fatalf("call %d of six: it is not queued with %d s accounted ahead of it: %v", k+1, 30*k, reply)
		}
		replies = append(replies, reply)
	}
	b.startService("broker")
	for _, reply := range replies {
		if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("a call: %d %v", code, results)
		}
	}
	steps := b.ledgerEvents("step")
	if len(steps) != 6 {
		t.Fatalf("six calls ran %d steps: %v", len(steps), steps)
	}
	for i := range steps { // in order of start, each begins after the one before it ended
		for j := i + 1; j < len(steps); j++ {
			a, c := steps[i], steps[j]
			if a["start"].(float64) < c["end"].(float64) && c["start"].(float64) < a["end"].(float64) {
				t.Fatalf("two compiles owned the shared build folder at once: %v and %v", a["label"], c["label"])
			}
		}
		if steps[i]["build_dir"] != b.buildDir() {
			t.Fatalf("a step did not use the machine's one shared build folder: %v", steps[i])
		}
	}
}

func TestL114L214AJobIsNeverUnknownWhileItsRecordIsReplacedUnderAnOpenReader(t *testing.T) {
	// Windows, five of twelve acceptance runs: a read during the replacement of a job's record returned "unknown"
	// for a live job, and a writer was refused while a reader had the file open. A reader holds the record open
	// while the runner replaces it at its next step: the writer succeeds, a new read sees the replacement, and
	// status never calls the live job unknown, even at the instant its record is absent.
	b := newBox(t)
	one, two := b.held(filepath.Join(b.tmp, "one")), b.held(filepath.Join(b.tmp, "two"))
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("hold", one), stepCmd("hold", two)}}},
	})
	b.commit("two held steps")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	first := laneState(t, b, "running", job)
	record := filepath.Join(b.home, "state", "running", job+".json")
	var closeReader func()
	waitFor(t, "the record to be opened by a reader", func() bool { c, ok := openAsAReader(record); closeReader = c; return ok })
	defer closeReader()
	notUnknown := func(when string) {
		if st := ssotLifecycleJob(t, b, job); st["status"] != "running" {
			t.Fatalf("a live job %s is %v", when, st["status"])
		}
	}
	notUnknown("while a reader holds its record")
	_ = os.Remove(one) // the next step starts: the runner replaces the record under the open reader
	waitFor(t, "the runner to replace the record under the reader", func() bool {
		notUnknown("while its record is being replaced")
		var now map[string]any
		raw, err := os.ReadFile(record)
		return err == nil && json.Unmarshal(raw, &now) == nil && now["step_pid"] != nil && now["step_pid"] != first["step_pid"]
	})
	// the instant a record is absent: the job is not one the gate has never heard of, and its runner is not dead
	closeReader()
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	notUnknown("at the instant its record is absent")
	time.Sleep(500 * time.Millisecond) // the broker looks at it several times; its runner holds the job's lock
	notUnknown("after the broker looked at its absent record")
	if res := jobResult(b, job); res != nil {
		t.Fatalf("a live job was given a result because its record was absent: %v", res)
	}
	_ = os.Remove(two)
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the job: %d %v", code, results)
	}
}

func TestL140AJobBesideRunningTestsWaitsWhenItsMemoryIsNotThere(t *testing.T) {
	// An engine job ran out of memory beside concurrent compiles (cause unresolved). The gate does not assume a
	// cause: it records each step's lease interval and what each job added to the memory in use, separately, and
	// it admits a job beside running tests only when what its workspace needs (a workspace never measured is taken
	// to need GATE_UNKNOWN_MEMORY_SHARE of the machine) fits with a fifth of the memory left. Where it does fit
	// the job runs beside the tests; where it does not it stays queued until the tests end, and then runs.
	beside := func(share string) (b *envBox, tests, next string, release func()) {
		b = newBox(t)
		b.env["GATE_UNKNOWN_MEMORY_SHARE"] = share
		hold := b.held(filepath.Join(b.tmp, "tests-hold"))
		b.write("t/src.txt", "t\n")
		b.write("j/src.txt", "j\n")
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{
				{"id": "t", "dir": "t", "reads": []string{"t"}, "b": []string{stepCmd("step", b.ledger, "t-b", "src.txt", "0.05")}, "tests": []string{stepCmd("hold", hold)}},
				{"id": "j", "dir": "j", "reads": []string{"j"}, "b": []string{stepCmd("step", b.ledger, "j-b", "src.txt", "0.05")}},
			},
		})
		b.commit("tests and a job")
		b.startServices()
		_, first := b.runJSON("b", "--workspace", "t")
		tests = jobIDs(first)[0]
		laneState(t, b, "testing", tests)
		_, second := b.runJSON("b", "--workspace", "j")
		return b, tests, jobIDs(second)[0], func() { _ = os.Remove(hold) }
	}
	// fits: the job runs beside the held tests, and its memory and lease intervals are on record separately
	b, tests, next, release := beside("0.02")
	waitFor(t, "the job to run beside the tests", func() bool { return jobResult(b, next) != nil })
	if res := jobResult(b, next); res["status"] != "pass" || jobResult(b, tests) != nil {
		t.Fatalf("beside tests, with memory for it: job %v, tests' result %v", res, jobResult(b, tests))
	}
	if len(ssotLifecycleGlob(filepath.Join(b.home, "state", "memory", "*", "j.json"))) != 1 {
		t.Fatal("what the job added to the memory in use was not recorded")
	}
	if ev := labelled(b.ledgerEvents("step"), "j-b"); ev == nil || ev["lease"] == "" || ev["start"] == nil || ev["end"] == nil {
		t.Fatalf("the job's lease interval was not recorded: %v", ev)
	}
	release()
	b.waitJobs(map[string]any{"jobs": []any{map[string]any{"job": tests}}})
	// does not fit: a workspace never measured is taken to need the whole machine's memory
	b, tests, next, release = beside("1")
	for begun := time.Now(); time.Since(begun) < 1500*time.Millisecond; time.Sleep(100 * time.Millisecond) {
		if st := ssotLifecycleJob(t, b, next); st["status"] != "queued" || ran(b, "step", "j-b") != 0 {
			t.Fatalf("a job whose memory is not there was started beside running tests: %v", st)
		}
	}
	release()
	if code, results := b.waitJobs(map[string]any{"jobs": []any{map[string]any{"job": next}}}); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the job once the tests ended: %d %v", code, results)
	}
	if res := resultOf(t, b, tests); res["status"] != "pass" {
		t.Fatalf("the tests: %v", res)
	}
}

func TestL172AParentsExitWhileTheirChildrenRemainLeavesNoLockHeldAndANewOwnerTakesOver(t *testing.T) {
	// Programs started by another program inherited its lock (8 December), so the lock outlived its owner for as
	// long as they did. Both services are killed while the runner they started and its step stay alive: neither
	// service lock is held by those children, a new owner can take each, new services come up, and the job
	// goes on to pass once.
	b, job, release := ssotLifecycleHeld(t)
	state := laneState(t, b, "running", job)
	runner, step := state["runner_pid"], state["step_pid"]
	for _, p := range b.procs {
		_ = p.Process.Kill()
		_, _ = p.Process.Wait()
	}
	b.procs = nil
	for _, name := range []string{"gate", "broker"} {
		path := filepath.Join(b.home, "state", name+".lock")
		var free func()
		waitFor(t, "the "+name+" lock to be let go by its killed owner", func() bool { f, ok := holdLock(path); free = f; return ok })
		if !pidAlive(int(runner.(float64))) || !pidAlive(int(step.(float64))) {
			t.Fatalf("the runner or its step did not outlive the services, so the lock was not tested against them")
		}
		free()
	}
	b.startServices() // new owners take both locks while the runner and its step are still alive
	if st := ssotLifecycleJob(t, b, job); st["status"] != "running" {
		t.Fatalf("the job the old broker started, under the new one: %v", st)
	}
	release()
	if res := resultOf(t, b, job); res["status"] != "pass" {
		t.Fatalf("the job: %v", res)
	}
	if n := len(b.ledgerEvents("step")); n != 0 { // the held step writes no ledger event; nothing else ran
		t.Fatalf("something else ran: %d steps", n)
	}
}
