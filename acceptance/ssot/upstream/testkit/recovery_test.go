package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These journeys exercise the real gate, its durable records and owned helper
// processes. The helpers perform ordinary steps; they are not Rust compilers.
func TestRecoveryFailureRepairAndStatusContract(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	r.Write("policy.txt", "BAD: deliberate admission failure\n")
	r.Write("app/build.txt", "one build input\n")
	r.Write("app/tests.txt", "BAD: deliberate test failure\n")
	r.Config(M{
		"checks": append(r.FloorChecks(), r.Check("admission", "policy.txt")),
		"workspaces": []any{M{
			"id": "app", "dir": "app", "reads": []string{"app"},
			"b": []any{M{"cmd": r.Step("contract-build", "build.txt", "app.out"),
				"reads": []string{"app/build.txt"}, "outputs": []string{"app.out"}}},
			"tests": []any{M{"cmd": r.Probe("check", r.Ledger, "contract-tests", "tests.txt"),
				"reads": []string{"app/tests.txt"}}},
		}},
	})
	r.Commit("failure and repair contract")

	lifecyclePhase(t, r, "usage_errors_do_no_work", func(t *testing.T) {
		for _, args := range [][]string{
			{"ci", r.Repo, "--to", "not-a-stage"},
			{"ci", r.Repo, "--timeout", "0"},
			{"wait"},
			{"wait", "unknown", "--timeout", "not-a-number"},
		} {
			code, out, errOut := r.Exec(args...)
			Assert(t, code == 2, "%v: expected usage exit 2, got %d\n%s%s", args, code, out, errOut)
		}
		unknown := recoveryStatus(t, r, "unknown-job")
		Assert(t, Text(unknown, "status") == "unknown", "unknown job status: %v", unknown)
		Assert(t, len(r.Events("")) == 0, "usage or status request started work: %v", r.Events(""))
	})

	lifecyclePhase(t, r, "failed_admission_never_queues_a_build", func(t *testing.T) {
		code, reply := r.CI("b")
		Assert(t, code == 1 && Text(reply, "status") == "class-a-failed" && Text(reply, "final") == "fail",
			"failed Class A: exit=%d reply=%v", code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("contract-build") == 0 && r.Count("contract-tests") == 0,
			"failed admission allowed downstream work: %v events=%v", reply, r.Events(""))
	})

	lifecyclePhase(t, r, "test_failure_is_one_terminal_answer_and_is_not_cached", func(t *testing.T) {
		r.Write("policy.txt", "admitted\n")
		r.Commit("repair only admission")
		code, reply := r.CI("b")
		results := Rows(reply["results"])
		Assert(t, code == 1 && Text(reply, "final") == "fail" && len(results) == 1,
			"test failure final answer: exit=%d reply=%v", code, reply)
		result := results[0]
		Assert(t, Text(result, "status") == "fail" && Text(result, "outcome") == "code-failure",
			"test failure was misclassified: %v", result)
		steps := Rows(result["steps"])
		Assert(t, len(steps) > 0, "failed job omitted its steps: %v", result)
		failed := steps[len(steps)-1]
		Assert(t, Text(failed, "name") == "test:1" && Text(failed, "status") == "fail" && Text(failed, "log") != "",
			"failure does not identify the test and its log: %v", failed)
		Assert(t, strings.TrimSpace(r.Read(Text(failed, "log"))) != "", "failed test's log is empty: %v", failed)
		job := recoveryJob(t, reply)
		Assert(t, Text(result, "job") == job, "answer/result job identity differs: %v", reply)
		observed := recoveryStatus(t, r, job)
		Assert(t, Text(observed, "status") == "fail" && Text(observed, "job") == job,
			"status disagrees with the terminal answer: %v", observed)
		code, out, errOut := r.Exec("wait", job, "--timeout", "5")
		Assert(t, code == 1 && strings.Contains(out, job), "wait lost failure: %d\n%s%s", code, out, errOut)

		// The second request uses the human interface. A failed test must run
		// again, while its successful, unchanged build is reused.
		code, out, errOut = r.Exec("ci", r.Repo, "--to", "b")
		Assert(t, code == 1 && strings.Contains(out, "test:1") && strings.Contains(out, "log:"),
			"human failure lacks the failing step/log: %d\n%s%s", code, out, errOut)
		Assert(t, r.Count("contract-build") == 1 && r.Count("contract-tests") == 2,
			"failed test was cached or successful build repeated: builds=%d tests=%d", r.Count("contract-build"), r.Count("contract-tests"))
	})

	lifecyclePhase(t, r, "repair_only_the_test_then_reuse_everything", func(t *testing.T) {
		r.Write("app/tests.txt", "test repaired\n")
		r.Commit("repair only test input")
		code, reply := r.CI("b")
		AssertPass(t, code, reply)
		Assert(t, r.Count("contract-build") == 1 && r.Count("contract-tests") == 3,
			"repair repeated unrelated work: builds=%d tests=%d", r.Count("contract-build"), r.Count("contract-tests"))
		code, reply = r.CI("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("contract-build") == 1 && r.Count("contract-tests") == 3,
			"identical repaired request did work: %v events=%v", reply, r.Events(""))
	})
	entryContractPhases(t, r)
}

func TestRecoveryCancellationQueueProgressAndRestart(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	ready, release := filepath.Join(r.Root, "held.ready"), filepath.Join(r.Root, "held.release")
	testReady, testRelease := filepath.Join(r.Root, "tests.ready"), filepath.Join(r.Root, "tests.release")
	heldEnv, nextEnv, testEnv := filepath.Join(r.Root, "held-env.json"), filepath.Join(r.Root, "next-env.json"), filepath.Join(r.Root, "test-env.json")
	budgetWitness := func(path string) string {
		return r.Probe("env", path, "GATE_JOBS", "CARGO_BUILD_JOBS", "GATE_TOKENS", "GATE_LANE", "GATE_LEASE",
			"GATE_BUILD_DIR", "CARGO_BUILD_BUILD_DIR", "GATE_TARGET_DIR", "CARGO_TARGET_DIR", "RUST_TEST_THREADS")
	}
	r.Write("held/input.txt", "held workspace\n")
	r.Write("next/input.txt", "next workspace\n")
	r.Write("testing/input.txt", "a workspace whose test holds\n")
	r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{
		M{"id": "held", "dir": "held", "reads": []string{"held"},
			"b": []string{budgetWitness(heldEnv), r.Probe("child", r.Ledger, "held-step", ready, release)}},
		M{"id": "next", "dir": "next", "reads": []string{"next"},
			"b": []any{M{"cmd": budgetWitness(nextEnv)}, M{"cmd": r.Step("next-step", "input.txt", "next.out"), "outputs": []string{"next.out"}}}},
		M{"id": "testing", "dir": "testing", "reads": []string{"testing"},
			"b":     []any{M{"cmd": r.Step("tests-build", "input.txt", "tests.out"), "outputs": []string{"tests.out"}}},
			"tests": []string{budgetWitness(testEnv), r.Probe("hold", r.Ledger, "outside-tests", testReady, testRelease)}},
	}})
	r.Commit("two requests share one compile lane")
	var first, second M
	var firstJob, secondJob string
	var childPID int
	clock := time.Now()
	var queuedAt int64
	var observed []observedSpan

	lifecyclePhase(t, r, "held_step_owns_lane_and_wait_timeout_does_not_cancel", func(t *testing.T) {
		r.StartServices()
		code, reply := r.Run("b", "--workspace", "held")
		Assert(t, code == 0 && Text(reply, "status") == "queued", "held request: %d %v", code, reply)
		first, firstJob = reply, recoveryJob(t, reply)
		r.Await(ready, firstJob)
		r.Await(ready+".pid", firstJob)
		var err error
		childPID, err = strconv.Atoi(strings.TrimSpace(r.Read(ready + ".pid")))
		Assert(t, err == nil && childPID > 0 && ProcessAlive(childPID), "held descendant did not start: pid=%d err=%v", childPID, err)
		Assert(t, Text(recoveryStatus(t, r, firstJob), "status") == "running", "held job is not running")
		recoveryBudget(t, r, heldEnv, false)

		code, reply = r.Run("b", "--workspace", "next")
		Assert(t, code == 0 && Text(reply, "status") == "queued", "second request: %d %v", code, reply)
		second, secondJob = reply, recoveryJob(t, reply)
		Assert(t, secondJob != firstJob && Text(recoveryStatus(t, r, secondJob), "status") == "queued" && r.Count("next-step") == 0,
			"second request crossed the held compile lane: %v", reply)
		queuedAt = time.Since(clock).Nanoseconds()
		code, out, errOut := r.Exec("wait", firstJob, "--timeout", "1")
		Assert(t, code == 4 && strings.Contains(errOut, firstJob), "bounded wait: %d\n%s%s", code, out, errOut)
		Assert(t, ProcessAlive(childPID) && r.Count("next-step") == 0,
			"wait timeout cancelled a job or released its lane")
	})

	lifecyclePhase(t, r, "cancel_ends_descendants_and_the_next_request_progresses", func(t *testing.T) {
		observed = append(observed, observedSpan{"observed-queued-wait", secondJob, queuedAt, time.Since(clock).Nanoseconds()})
		code, out, errOut := r.Exec("cancel", firstJob)
		Assert(t, code == 0 && strings.Contains(out, firstJob), "cancel: %d\n%s%s", code, out, errOut)
		results := r.Wait(first)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "cancelled" && Text(results[0], "outcome") == "cancelled",
			"cancelled job's terminal result: %v", results)
		AwaitProcessExit(t, childPID)
		results = r.Wait(second)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("next-step") == 1,
			"next request did not run exactly once: %v events=%v", results, r.Events("next-step"))
		one, two := recoveryBudget(t, r, heldEnv, false), recoveryBudget(t, r, nextEnv, false)
		Assert(t, one["GATE_TARGET_DIR"] != two["GATE_TARGET_DIR"], "different workspaces received one writable output target: %v %v", one, two)
		Assert(t, Text(recoveryStatus(t, r, secondJob), "status") == "pass", "status lost the completed second job")
		code, out, errOut = r.Exec("cancel", firstJob)
		Assert(t, code == 1 && strings.Contains(out, "nothing to cancel"), "repeat cancel: %d\n%s%s", code, out, errOut)
	})

	lifecyclePhase(t, r, "cancelled_work_is_not_a_cached_pass", func(t *testing.T) {
		Assert(t, os.WriteFile(release, []byte("released\n"), 0o644) == nil, "cannot release the next held-step attempt")
		code, reply := r.Run("b", "--workspace", "held")
		Assert(t, code == 0 && Text(reply, "status") == "queued" && recoveryJob(t, reply) != firstJob,
			"cancelled work was reused: %d %v", code, reply)
		results := r.Wait(reply)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("held-step") == 2,
			"cancelled step did not run again exactly once: %v events=%v", results, r.Events("held-step"))
	})

	lifecyclePhase(t, r, "killed_runner_is_interrupted_its_child_ends_and_queue_moves", func(t *testing.T) {
		// Reuse the admitted fixture, but make the next two jobs genuinely new.
		// Read the PID only from this just-started job's owned state, never from
		// a retained result or a global process-name search.
		for _, path := range []string{ready, ready + ".pid", release} {
			Assert(t, os.Remove(path) == nil, "reset readiness/release fixture: %s", path)
		}
		r.Write("held/input.txt", "held workspace after cancellation\n")
		r.Write("next/input.txt", "next workspace after runner loss\n")
		sha := r.Commit("new work after a successful retry")
		code, killed := r.Run("b", "--workspace", "held")
		Assert(t, code == 0 && Text(killed, "status") == "queued", "runner-loss request: %d %v", code, killed)
		id := recoveryJob(t, killed)
		r.Await(ready, id)
		r.Await(ready+".pid", id)
		pid, err := strconv.Atoi(strings.TrimSpace(r.Read(ready + ".pid")))
		Assert(t, err == nil && pid > 0 && ProcessAlive(pid), "runner-loss descendant did not start: %d %v", pid, err)
		var marker M
		err = json.Unmarshal([]byte(r.Read(filepath.Join(r.Home, "state", "running", id+".json"))), &marker)
		runner, _ := marker["runner_pid"].(float64)
		Assert(t, err == nil && Text(marker, "id") == id && Text(marker, "commit") == sha && Text(marker, "workspace") == "held" &&
			runner > 0 && int(runner) != os.Getpid() && ProcessAlive(int(runner)), "not a live runner owned by this fixture/job: %v %v", marker, err)
		code, after := r.Run("b", "--workspace", "next")
		Assert(t, code == 0 && Text(after, "status") == "queued" && r.Count("next-step") == 1,
			"next job did not wait for the runner being killed: %d %v", code, after)
		process, err := os.FindProcess(int(runner))
		Assert(t, err == nil, "find freshly observed runner: %v", err)
		t.Logf("interrupting owned runner: job=%s commit=%s runner_pid=%d descendant_pid=%d", id, sha, int(runner), pid)
		Assert(t, process.Kill() == nil, "kill owned runner %d", int(runner))
		AwaitProcessExit(t, int(runner))
		results := r.Wait(killed)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "interrupted" && Text(results[0], "outcome") == "infrastructure",
			"runner loss was not recorded as infrastructure interruption: %v", results)
		AwaitProcessExit(t, pid)
		results = r.Wait(after)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("next-step") == 2,
			"queue did not progress exactly once after runner loss: %v events=%v", results, r.Events("next-step"))
		Assert(t, r.Read(filepath.Join(Text(results[0], "target"), "next.out")) == "next workspace after runner loss\n",
			"next job returned stale output after runner recovery")
		Assert(t, r.Count("held-step") == 3, "runner loss duplicated its held workload: %v", r.Events("held-step"))
		Assert(t, os.WriteFile(release, []byte("released\n"), 0o644) == nil, "release the interrupted workload's retry")
		code, retry := r.Run("b", "--workspace", "held")
		Assert(t, code == 0 && Text(retry, "status") == "queued" && recoveryJob(t, retry) != id,
			"interrupted work was mistaken for a cached pass: %d %v", code, retry)
		results = r.Wait(retry)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("held-step") == 4,
			"interrupted work did not retry once: %v events=%v", results, r.Events("held-step"))
	})

	lifecyclePhase(t, r, "tests_release_compile_lane_and_receive_budgeted_threads", func(t *testing.T) {
		r.Write("next/input.txt", "a compile completed beside the held test\n")
		r.Commit("a changed compile and an independently held test")
		code, testing := r.Run("b", "--workspace", "testing")
		Assert(t, code == 0 && Text(testing, "status") == "queued", "testing request: %d %v", code, testing)
		r.Await(testReady, recoveryJob(t, testing))
		pid, err := strconv.Atoi(strings.TrimSpace(r.Read(testReady)))
		Assert(t, err == nil && ProcessAlive(pid), "test did not reach its live holding point: %d %v", pid, err)
		heldAt := time.Since(clock).Nanoseconds()
		Assert(t, Text(recoveryStatus(t, r, recoveryJob(t, testing)), "status") == "testing", "test did not move outside the running compile lane")
		recoveryBudget(t, r, testEnv, true)
		// The second home has no local jobs. It still must not remove shared
		// compiler files while this home's test reads them outside the lane.
		other := *r
		other.Home, other.Env = filepath.Join(r.Root, "other-gate"), maps.Clone(r.Env)
		other.Env["GATE_HOME"] = other.Home
		paths, otherPaths := r.Paths(), other.Paths()
		for _, key := range []string{"build_dir", "local_identities_file", "unit_use_dir", "compile_lane_lock"} {
			Assert(t, paths[key] == otherPaths[key], "gate homes chose different %s: %v %v", key, paths, otherPaths)
		}
		Assert(t, paths["builds_dir"] != otherPaths["builds_dir"], "gate homes share private writable outputs")
		unit := filepath.Join(paths["build_dir"], "release", "build", "held_test_witness", "0123")
		Assert(t, os.MkdirAll(unit, 0o755) == nil, "seed a declared old shared unit for the retention witness")
		key, _ := json.Marshal([]string{"held_test_witness"})
		hash := sha256.Sum256(key)
		use := filepath.Join(paths["unit_use_dir"], hex.EncodeToString(hash[:])+".json")
		Assert(t, os.MkdirAll(filepath.Dir(use), 0o755) == nil, "create shared use witness")
		old, _ := json.Marshal(M{"name": "held_test_witness", "at": time.Now().AddDate(0, 0, -30).Unix()})
		Assert(t, os.WriteFile(use, old, 0o644) == nil, "write shared use witness")
		code, out, errOut := other.Exec("trim", "--days", "14")
		Assert(t, code == 1 && strings.Contains(errOut, "another gate home"), "other home trimmed during a held test: %d %s%s", code, out, errOut)
		_, err = os.Stat(unit)
		Assert(t, err == nil, "trim removed a shared unit while tests still used the directory: %v", err)
		compileAt := time.Since(clock).Nanoseconds()
		code, compiling := r.Run("b", "--workspace", "next")
		Assert(t, code == 0 && Text(compiling, "status") == "queued", "compile beside tests: %d %v", code, compiling)
		results := r.Wait(compiling)
		compileEnd := time.Since(clock).Nanoseconds()
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("next-step") == 3,
			"held test blocked or duplicated the other compile: %v", results)
		_, err = os.Stat(testRelease)
		Assert(t, os.IsNotExist(err) && ProcessAlive(pid), "the test ended before the compile completed")
		Assert(t, r.Read(filepath.Join(Text(results[0], "target"), "next.out")) == "a compile completed beside the held test\n",
			"compile beside tests returned stale output")
		observed = append(observed, observedSpan{"observed-held-test", recoveryJob(t, testing), heldAt, time.Since(clock).Nanoseconds()},
			observedSpan{"concurrent-request", recoveryJob(t, compiling), compileAt, compileEnd})
		Assert(t, os.WriteFile(testRelease, []byte("released\n"), 0o644) == nil, "release held test")
		results = r.Wait(testing)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("tests-build") == 1 && r.Count("outside-tests") == 1,
			"test completion repeated its build/test: %v events=%v", results, r.Events("outside-tests"))
		AwaitProcessExit(t, pid)
		code, out, errOut = other.Exec("trim", "--days", "14")
		_, err = os.Stat(unit)
		Assert(t, code == 0 && os.IsNotExist(err), "unused shared units stayed locked after the test ended: %d %s%s (%v)", code, out, errOut, err)
	})

	lifecyclePhase(t, r, "service_restart_keeps_successful_results_without_reexecution", func(t *testing.T) {
		r.StopServices()
		r.StartServices()
		code, reply := r.Run("b")
		Assert(t, code == 0 && Text(reply, "status") == "pass" && len(Rows(reply["jobs"])) == 0,
			"restart lost persisted reuse: %d %v", code, reply)
		Assert(t, r.Count("held-step") == 4 && r.Count("next-step") == 3 && r.Count("tests-build") == 1 && r.Count("outside-tests") == 1,
			"restart repeated completed steps: %v", r.Events(""))
		Assert(t, Text(recoveryStatus(t, r, firstJob), "status") == "cancelled" && Text(recoveryStatus(t, r, secondJob), "status") == "pass",
			"restart rewrote earlier terminal results")
	})
	lifecyclePhase(t, r, "observed_interval_union_preserves_unattributed_time", func(t *testing.T) {
		assertObservedIntervals(t, r, observed, time.Since(clock).Nanoseconds())
	})
	waitsAndNeverTimed(t, r)
}

// waitsAndNeverTimed continues the recovery rig with the request deadline and
// timing contract (legacy identity_test.go, never_timed_test.go): a job waits,
// without running, while gate trim holds the build folders; work never timed
// runs only alone, whichever request arrives first. Held probes replace sleeps.
func waitsAndNeverTimed(t *testing.T, r *Rig) {
	// legacy TestIdentityAJobWaitsWhileGateTrimHoldsTheBuildFolders
	lifecyclePhase(t, r, "job_waits_while_trim_holds_the_build_folders_then_runs_once", func(t *testing.T) {
		r.Write("next/input.txt", "next workspace while trim holds the folders\n")
		r.Commit("work queued while trim holds the folders")
		before := r.Count("next-step")
		release := HoldLock(t, filepath.Join(r.Home, "state", "workspace-retention.lock"))
		code, reply := r.Run("b", "--workspace", "next")
		Assert(t, code == 0 && Text(reply, "status") == "queued", "request while trim holds: %d %v", code, reply)
		id := recoveryJob(t, reply)
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if r.Count("next-step") != before || Text(recoveryStatus(t, r, id), "status") == "pass" {
				release()
				t.Fatalf("the job ran while gate trim held the build folders: %v", r.Events("next-step"))
			}
		}
		release()
		results := r.Wait(reply)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass" && r.Count("next-step") == before+1,
			"once trim let go the job must run once and pass: %v events=%v", results, r.Events("next-step"))
	})
	// legacy TestNeverTimedWorkRunsOnlyAloneInEitherOrder, both arrival orders
	for _, order := range []struct {
		name, first, second, want string
	}{
		{"never_timed_first_refuses_a_later_arrival", "w0", "w1", "never-timed: 1 job(s) of work never timed"},
		{"timed_first_refuses_never_timed_later_arrival", "w1", "w0", "never-timed: w0 setup:1 has never been timed"},
	} {
		order := order
		lifecyclePhase(t, r, order.name, func(t *testing.T) {
			ready, release := filepath.Join(r.Root, order.name+".ready"), filepath.Join(r.Root, order.name+".release")
			ws := func(id string) M {
				return M{"id": id, "dir": id, "reads": []string{id}, "b": []string{r.Probe("hold", r.Ledger, order.name+"-"+id, ready, release)}}
			}
			w0 := ws("w0")
			w0["setup"] = []string{r.Probe("pass")}
			r.Write("w0/a.txt", order.name+" 0\n")
			r.Write("w1/a.txt", order.name+" 1\n")
			r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{w0, ws("w1")}})
			r.Commit("two workspaces, one never timed: " + order.name)
			// No stage has a time on record; w1's step alone has one, so w0 borrows w1's b time and only w0's
			// setup has never been timed.
			times := filepath.Join(r.Home, "cache", "times")
			Assert(t, os.RemoveAll(times) == nil && os.MkdirAll(times, 0o755) == nil, "clear timing records")
			code, out, _ := r.Exec("verdict-path", r.Repo)
			Assert(t, code == 0, "verdict-path: %d", code)
			key, _ := json.Marshal([]string{"b/" + filepath.Base(filepath.Dir(strings.TrimSpace(out))) + "/w1/b:1"})
			sum := sha256.Sum256(key)
			Assert(t, os.WriteFile(filepath.Join(times, hex.EncodeToString(sum[:])+".json"), []byte("{\"seconds\":60}\n"), 0o644) == nil, "seed w1's time")
			code, first := r.Run("b", "--workspace", order.first)
			Assert(t, code == 0 && Text(first, "status") == "queued", "%s alone: %d %v", order.first, code, first)
			r.Await(ready, recoveryJob(t, first)) // the first job is running and holds
			code, second := r.Run("b", "--workspace", order.second)
			Assert(t, code != 0 && Text(second, "status") == "refused" && strings.HasPrefix(Text(second, "error"), order.want) && len(Rows(second["jobs"])) == 0,
				"%s after %s: %d %v", order.second, order.first, code, second)
			Assert(t, r.Count(order.name+"-"+order.second) == 0, "the later arrival ran beside never-timed work")
			Assert(t, os.WriteFile(release, []byte("released\n"), 0o644) == nil, "release the held job")
			results := r.Wait(first)
			Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "the job that ran alone: %v", results)
		})
	}
}

// This is an independent witness of the budget and directories delivered to a
// real process. It complements serialized-job observations; it does not claim
// that a Rust/native compiler actually honored a thread limit.
func recoveryBudget(t *testing.T, r *Rig, path string, testing bool) map[string]string {
	t.Helper()
	var env map[string]string
	err := json.Unmarshal([]byte(r.Read(path)), &env)
	Assert(t, err == nil, "invalid budget witness: %s: %v", path, err)
	Assert(t, env["GATE_JOBS"] == "1" && env["CARGO_BUILD_JOBS"] == "1" && env["GATE_TOKENS"] == "",
		"step did not receive the fixture's one-core compile cap: %v", env)
	build := r.Paths()["build_dir"]
	Assert(t, env["GATE_BUILD_DIR"] == build && env["CARGO_BUILD_BUILD_DIR"] == build &&
		env["GATE_TARGET_DIR"] != "" && env["GATE_TARGET_DIR"] == env["CARGO_TARGET_DIR"],
		"step received inconsistent build/output directories: %v", env)
	if testing {
		Assert(t, env["GATE_LANE"] == "test" && env["GATE_LEASE"] == "" && env["RUST_TEST_THREADS"] == "1",
			"test received compile authority or unbounded default threads: %v", env)
	} else {
		Assert(t, env["GATE_LEASE"] != "", "build step has no compile lease: %v", env)
	}
	return env
}

// Dependent phases stop the journey at the first failed precondition. Independent
// journeys retain separate rigs and can execute in parallel. The phase name is
// retained in go test -json and the qualification evidence.
func lifecyclePhase(t *testing.T, r *Rig, name string, f func(*testing.T)) {
	t.Helper()
	if !r.Case(name, f) {
		t.FailNow()
	}
}

func recoveryJob(t *testing.T, reply M) string {
	t.Helper()
	jobs := Rows(reply["jobs"])
	Assert(t, len(jobs) == 1 && Text(jobs[0], "job") != "", "expected one job: %v", reply)
	return Text(jobs[0], "job")
}

func recoveryStatus(t *testing.T, r *Rig, job string) M {
	t.Helper()
	code, out, errOut := r.Exec("status", job, "--json")
	var state M
	err := json.Unmarshal([]byte(out), &state)
	Assert(t, code == 0 && err == nil, "status %s: %d error=%v\n%s%s", job, code, err, out, errOut)
	return state
}
