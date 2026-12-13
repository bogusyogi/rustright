package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnforcementFloorAdmissionAndTamper(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "empty")
	r.Write("policy.txt", "repository policy passes\n")
	r.Write("app/input.txt", "application input\n")
	r.Config(M{
		"checks": append(r.FloorChecks(), r.Check("app-admission", "policy.txt")),
		"workspaces": []any{M{"id": "app", "dir": "app", "reads": []string{"app"},
			"b": []any{M{"cmd": r.Step("admitted-step", "input.txt", "app.out"), "outputs": []string{"app.out"}}}}},
	})
	r.Commit("an exact configuration that requires the machine floor")
	floorFile := filepath.Join(r.Home, "floor.json")
	program := filepath.Join(r.Root, "machine-floor"+filepath.Ext(ProbePath()))
	policy := filepath.Join(r.Root, "machine-policy.txt")
	programBytes, err := os.ReadFile(ProbePath())
	Assert(t, err == nil, "read the floor helper: %v", err)
	policyBytes := []byte("machine policy passes\n")
	var pinBytes []byte
	write := func(t *testing.T, path string, data []byte, mode os.FileMode) {
		t.Helper()
		Assert(t, os.WriteFile(path, data, mode) == nil, "cannot write fixture file %s", path)
	}
	noAdditionalWork := func(t *testing.T) {
		t.Helper()
		Assert(t, r.Count("machine-floor") == 1 && r.Count("app-admission") == 1 && r.Count("admitted-step") == 1,
			"admission failure or warm repeat executed work: %v", r.Events(""))
	}

	lifecyclePhase(t, r, "empty_machine_refuses_before_checks_or_steps", func(t *testing.T) {
		code, reply := r.CI("b")
		Assert(t, code == 2 && Text(reply, "status") == "bad-config" && Text(reply, "final") == "refused",
			"missing machine floor: %d %v", code, reply)
		raw, _ := json.Marshal(reply)
		Assert(t, strings.Contains(string(raw), "pins no standard check") && len(Rows(reply["jobs"])) == 0 && len(r.Events("")) == 0,
			"missing floor was not rejected before execution: %v events=%v", reply, r.Events(""))
	})

	lifecyclePhase(t, r, "pinned_program_and_policy_admit_once_then_reuse", func(t *testing.T) {
		write(t, program, programBytes, 0o755)
		write(t, policy, policyBytes, 0o644)
		pinBytes, err = json.Marshal(M{
			"cmd":    []string{program, "check", r.Ledger, "machine-floor", policy},
			"sha256": []string{enforcementDigest(programBytes)},
			"files":  M{policy: enforcementDigest(policyBytes)},
		})
		Assert(t, err == nil, "encode floor pin: %v", err)
		write(t, floorFile, pinBytes, 0o644)
		code, reply := r.CI("b")
		AssertPass(t, code, reply)
		noAdditionalWork(t)
		code, reply = r.CI("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0, "warm request queued work: %v", reply)
		noAdditionalWork(t)
	})

	// Every refusal starts with the same already-proven warm state and restores
	// it explicitly. A cached application pass cannot override machine admission.
	for _, harm := range []struct {
		name    string
		alter   func(*testing.T)
		restore func(*testing.T)
		status  string
		message string
	}{
		{"removed_floor", func(t *testing.T) { Assert(t, os.Remove(floorFile) == nil, "remove floor") },
			func(t *testing.T) { write(t, floorFile, pinBytes, 0o644) }, "bad-config", "pins no standard check"},
		{"changed_pinned_program", func(t *testing.T) {
			write(t, program, append(append([]byte{}, programBytes...), []byte("tampered")...), 0o755)
		},
			func(t *testing.T) { write(t, program, programBytes, 0o755) }, "refused", "is not the program the floor pins"},
		{"changed_pinned_policy", func(t *testing.T) { write(t, policy, []byte("changed without repinning\n"), 0o644) },
			func(t *testing.T) { write(t, policy, policyBytes, 0o644) }, "refused", "not-admitted"},
	} {
		harm := harm
		lifecyclePhase(t, r, harm.name+"_refuses_even_with_warm_results", func(t *testing.T) {
			harm.alter(t)
			defer harm.restore(t)
			code, reply := r.CI("b")
			raw, _ := json.Marshal(reply)
			Assert(t, code == 2 && Text(reply, "status") == harm.status && Text(reply, "final") == "refused" && strings.Contains(string(raw), harm.message),
				"%s: %d %v", harm.name, code, reply)
			Assert(t, len(Rows(reply["jobs"])) == 0, "refusal queued a job: %v", reply)
			noAdditionalWork(t)
		})
		lifecyclePhase(t, r, harm.name+"_restored_without_rebuilding", func(t *testing.T) {
			code, reply := r.CI("b")
			AssertPass(t, code, reply)
			Assert(t, len(Rows(reply["jobs"])) == 0, "restored admission repeated work: %v", reply)
			noAdditionalWork(t)
		})
	}
	tamperDurableRecords(t, r, floorFile, pinBytes)
}

// tamperDurableRecords proves the broker trusts no durable record it did not
// write or that changed after admission (legacy five_test.go, defects_test.go,
// regressions_test.go). Each phase changes one owned record and shows that no
// controlled step starts; the warm floor admitted above is reused throughout.
func tamperDurableRecords(t *testing.T, r *Rig, floorFile string, pinBytes []byte) {
	steps := func() int { return r.Count("admitted-step") }
	newCommit := func(t *testing.T, why string) string {
		t.Helper()
		r.Write("app/input.txt", why+"\n")
		return r.Commit(why)
	}
	forge := func(t *testing.T, id string, job M) M {
		t.Helper()
		raw, _ := json.Marshal(job)
		Assert(t, os.WriteFile(filepath.Join(r.Home, "queue", id+".json"), raw, 0o644) == nil, "cannot write the forged queue record")
		r.Exec("wait", id, "--timeout", "30")
		var result M
		raw, err := os.ReadFile(filepath.Join(r.Home, "jobs", id, "result.json"))
		Assert(t, err == nil && json.Unmarshal(raw, &result) == nil, "forged job %s has no terminal result: %v", id, err)
		return result
	}
	queuedPaused := func(t *testing.T) M { // serve takes and queues the request; nothing dispatches it yet
		t.Helper()
		r.StopServices()
		r.StartOnly("serve")
		code, reply := r.Run("b")
		Assert(t, code == 0 && Text(reply, "status") == "queued" && len(Rows(reply["jobs"])) == 1, "request was not queued: %d %v", code, reply)
		return reply
	}
	var digest string
	// legacy TestDefectAJobFileTheGateDidNotWriteIsRefused
	lifecyclePhase(t, r, "foreign_queue_record_is_refused_and_runs_nothing", func(t *testing.T) {
		sha := newCommit(t, "input for forged queue records")
		r.StartServices()
		code, reply := r.Run("check")
		AssertPass(t, code, reply)
		before := steps()
		result := forge(t, "0000-foreign", M{"repo": r.Repo, "commit": sha, "workspace": "app", "to": "b"})
		Assert(t, Text(result, "status") == "refused" && steps() == before, "a queue record the gate did not write: %v events=%v", result, r.Events("admitted-step"))
	})
	// legacy TestFive1bAForgedJobRunsOnlyWhatTheCommitDeclares
	lifecyclePhase(t, r, "forged_command_runs_only_the_committed_steps", func(t *testing.T) {
		matches, _ := filepath.Glob(filepath.Join(r.Home, "jobs", "*", "job.json"))
		for _, path := range matches { // a digest the gate wrote for this workspace's unchanged declaration
			var job M
			if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &job) == nil && Text(job, "workspace") == "app" && Text(job, "steps_digest") != "" {
				digest = Text(job, "steps_digest")
			}
		}
		Assert(t, digest != "", "no gate-written job record carries a steps digest: %v", matches)
		before := steps()
		injected := r.Step("injected", "input.txt", "injected.out")
		result := forge(t, "0000-forged", M{"repo": r.Repo, "commit": r.Git("rev-parse", "HEAD"), "workspace": "app", "to": "b",
			"cmd": injected, "steps": []string{injected}, "steps_digest": digest})
		ran := Rows(result["steps"])
		Assert(t, Text(result, "status") == "pass" && len(ran) == 1 && Text(ran[0], "name") == "b:1", "the forged job: %v", result)
		Assert(t, r.Count("injected") == 0 && steps() == before+1, "forged command ran or the committed step did not run once: %v", r.Events(""))
	})
	// legacy TestRegressionATamperedVerdictRefusesTheJob
	lifecyclePhase(t, r, "classa_verdict_edited_after_queue_refuses_the_job", func(t *testing.T) {
		sha := newCommit(t, "input queued before its verdict is edited")
		reply := queuedPaused(t)
		code, out, _ := r.Exec("verdict-path", r.Repo)
		Assert(t, code == 0, "verdict-path: %d", code)
		path := strings.ReplaceAll(strings.TrimSpace(out), "{commit}", sha)
		var verdict M
		raw, err := os.ReadFile(path)
		Assert(t, err == nil && json.Unmarshal(raw, &verdict) == nil && Text(verdict, "schema") == "rightkit.class-a-verdict/1", "the verdict at %s: %v", path, err)
		scans, _ := verdict["scans"].([]any)
		Assert(t, len(scans) > 0, "the verdict lists no scans: %v", verdict)
		verdict["scans"] = scans[:len(scans)-1]
		edited, _ := json.Marshal(verdict)
		Assert(t, os.WriteFile(path, edited, 0o644) == nil, "cannot edit the verdict")
		before := steps()
		r.StartOnly("broker")
		results := r.Wait(reply)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "refused" && steps() == before, "a job whose verdict was edited after it was queued: %v", results)
	})
	// legacy TestDefectAJobIsRefusedIfTheStepListChangedAfterItWasQueued
	lifecyclePhase(t, r, "floor_changed_after_queue_refuses_with_step_list_changed", func(t *testing.T) {
		newCommit(t, "input queued before the floor is repinned")
		reply := queuedPaused(t)
		var pin M
		Assert(t, json.Unmarshal(pinBytes, &pin) == nil, "decode floor pin")
		cmd, _ := pin["cmd"].([]any)
		pin["cmd"] = append(cmd, "repinned-while-queued") // the probe's check ignores the extra argument; the step list differs
		changed, _ := json.Marshal(pin)
		Assert(t, os.WriteFile(floorFile, changed, 0o644) == nil, "cannot repin the floor")
		defer func() { _ = os.WriteFile(floorFile, pinBytes, 0o644) }()
		before := steps()
		r.StartOnly("broker")
		results := r.Wait(reply)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "refused" && strings.Contains(Text(results[0], "reason"), "step-list-changed") && steps() == before,
			"a job whose step list changed while it waited: %v", results)
		r.StopServices()
	})
}

func TestEnforcementLeaseAuthority(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	ready, release := filepath.Join(r.Root, "authority.ready"), filepath.Join(r.Root, "authority.release")
	witness := filepath.Join(r.Root, "unauthorized-forwarding")
	r.Write("app/input.txt", "authority fixture\n")
	r.Config(M{"checks": r.FloorChecks(), "workspaces": []any{M{
		"id": "authority", "dir": "app", "reads": []string{"app"},
		"b": []string{
			r.Probe("authorize", r.Ledger, "allowed-compile", GatePath(), "compile"),
			r.Probe("hold", r.Ledger, "authority-held", ready, release),
		},
		"build": []string{r.Probe("authorize", r.Ledger, "denied-sign", GatePath(), "sign")},
	}}})
	sha := r.Commit("authority follows a live step and its operation")
	var reply M
	var job, copiedLease string
	standin := filepath.Join(r.Root, "gate-rustc"+filepath.Ext(GatePath()))
	raw, err := os.ReadFile(GatePath())
	Assert(t, err == nil && os.WriteFile(standin, raw, 0o755) == nil, "create private gate compiler guard: %v", err)
	refused := func(t *testing.T, operation, message string) {
		t.Helper()
		code, out, errOut := r.Exec("authorize", "--operation", operation)
		var answer M
		err := json.Unmarshal([]byte(out), &answer)
		Assert(t, code == 1 && err == nil && answer["allowed"] == false && strings.Contains(Text(answer, "reason"), message),
			"authorize %s: %d error=%v\n%s%s", operation, code, err, out, errOut)
	}
	guardRefused := func(t *testing.T) {
		t.Helper()
		// This is a guard-forwarding test with a harmless executable. It does
		// not claim to compile Rust or validate Cargo's compiler invocation.
		code, out, errOut := enforcementExec(t, r, standin, ProbePath(), "write", witness, "unauthorized")
		Assert(t, code == 1 && strings.Contains(errOut, "only allowed inside the gate"),
			"guard forwarded a compile-shaped request without authority: %d\n%s%s", code, out, errOut)
		_, err := os.Stat(witness)
		Assert(t, os.IsNotExist(err), "unauthorized callee actually ran: %v", err)
	}

	lifecyclePhase(t, r, "no_lease_cannot_authorize_or_forward", func(t *testing.T) {
		for _, operation := range []string{"compile", "sign"} {
			refused(t, operation, "no live lease")
		}
		guardRefused(t)
		Assert(t, len(r.Events("")) == 0, "outside request started a fixture step")
	})

	lifecyclePhase(t, r, "real_child_gets_its_own_compile_authority", func(t *testing.T) {
		r.StartServices()
		code, got := r.Run("build")
		Assert(t, code == 0 && Text(got, "status") == "queued", "authority request: %d %v", code, got)
		reply, job = got, recoveryJob(t, got)
		r.Await(ready, job)
		allowed := enforcementAuthorization(t, r, "allowed-compile")
		answer, _ := allowed["answer"].(map[string]any)
		Assert(t, allowed["code"] == float64(0) && answer["allowed"] == true && Text(answer, "operation") == "compile" &&
			Text(answer, "job") == job && Text(answer, "workspace") == "authority" && Text(answer, "commit") == sha && Text(answer, "stage") == "b",
			"authorized child has the wrong identity: %v", allowed)
		for _, event := range r.Events("authority-held") {
			if Text(event, "kind") == "start" {
				copiedLease = Text(event, "lease")
			}
		}
		Assert(t, copiedLease != "", "held step supplied no lease witness: %v", r.Events("authority-held"))
	})

	lifecyclePhase(t, r, "copied_live_lease_cannot_escape_its_process_tree", func(t *testing.T) {
		r.Env["GATE_LEASE"] = copiedLease
		defer delete(r.Env, "GATE_LEASE")
		for _, operation := range []string{"compile", "sign"} {
			refused(t, operation, "process tree")
		}
		guardRefused(t)
		Assert(t, Text(recoveryStatus(t, r, job), "status") == "running", "legitimate lease owner stopped during the refusal check")
	})

	lifecyclePhase(t, r, "build_cannot_sign_and_expired_lease_cannot_be_reused", func(t *testing.T) {
		Assert(t, os.WriteFile(release, []byte("release\n"), 0o644) == nil, "release authority fixture")
		results := r.Wait(reply)
		Assert(t, len(results) == 1 && Text(results[0], "status") == "fail" && Text(results[0], "outcome") == "code-failure",
			"unauthorized signing did not fail the job: %v", results)
		denied := enforcementAuthorization(t, r, "denied-sign")
		answer, _ := denied["answer"].(map[string]any)
		Assert(t, denied["code"] == float64(1) && answer["allowed"] == false && strings.Contains(Text(answer, "reason"), "not allowed to sign"),
			"build's signing authority: %v", denied)
		r.Env["GATE_LEASE"] = copiedLease
		defer delete(r.Env, "GATE_LEASE")
		refused(t, "compile", "no live lease")
		guardRefused(t)
		Assert(t, r.Count("authority-held") == 1, "authority test ran the held step more than once: %v", r.Events("authority-held"))
	})
}

func enforcementDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func enforcementAuthorization(t *testing.T, r *Rig, label string) M {
	t.Helper()
	var found []M
	for _, event := range r.Events(label) {
		if Text(event, "kind") == "authorize" {
			found = append(found, event)
		}
	}
	Assert(t, len(found) == 1, "expected one actual gate authorization for %s: %v", label, r.Events(label))
	return found[0]
}

func enforcementExec(t *testing.T, r *Rig, program string, args ...string) (int, string, string) {
	t.Helper()
	c := exec.Command(program, args...)
	c.Dir = r.Repo
	for key, value := range r.Env {
		c.Env = append(c.Env, key+"="+value)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	if exited, ok := err.(*exec.ExitError); ok {
		return exited.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("could not start %s: %v", program, err)
	return -1, stdout.String(), stderr.String()
}
