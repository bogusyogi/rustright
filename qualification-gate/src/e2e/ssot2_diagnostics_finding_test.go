//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// These tests state what four recorded failures require of the gate and the gate does not do today. Each is faithful
// to the row's required observation and fails against this candidate: they are FINDINGS, kept apart from the tests
// that pass.

// ssot2DiagnosticsKeys is every key name in a decoded JSON value, with its path.
func ssot2DiagnosticsKeys(path string, v any, into map[string]any) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			into[path+"."+k] = child
			ssot2DiagnosticsKeys(path+"."+k, child, into)
		}
	case []any:
		for i, child := range x {
			ssot2DiagnosticsKeys(fmt.Sprintf("%s[%d]", path, i), child, into)
		}
	}
}

func ssot2DiagnosticsOneJob(t *testing.T, b *envBox) map[string]any {
	t.Helper()
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("sleep", "1")}}},
	})
	b.commit("one workspace whose step takes a second")
	code, reply := b.ciJSON("b", "--workspace", "ws1")
	results, _ := reply["results"].([]any)
	if code != 0 || len(results) != 1 {
		t.Fatalf("the good control, a job that ran: %d %v", code, reply)
	}
	return results[0].(map[string]any)
}

// L28 (22 to 25 November): three runs were four times slower on the same steps, and the cause, load on the machine,
// was not recorded: Git calls were blamed. A job's record has to say what load the machine was under (CPU, as it
// says its memory), so that contention can be told from the gate's own work before anyone attributes a slowdown.
// FINDING: the job's record holds memory samples (budget.samples, peak_mem_used_mb, min_mem_free_mb) and no CPU load.
func TestL28TheGateRecordsTheMachinesCPULoadWithEveryJob(t *testing.T) {
	b := newBox(t)
	result := ssot2DiagnosticsOneJob(t, b)
	budget, _ := result["budget"].(map[string]any)
	if budget["samples"] == nil || budget["peak_mem_used_mb"] == nil {
		t.Fatalf("the good control: the job's record does not hold the memory samples it is known to hold: %v", budget)
	}
	all := map[string]any{}
	ssot2DiagnosticsKeys("job", result, all)
	var named []string
	for path, value := range all {
		if _, isNumber := value.(float64); isNumber && regexp.MustCompile(`(?i)cpu|load_?avg|loadavg|\.load`).MatchString(path) {
			named = append(named, path)
		}
	}
	if len(named) == 0 {
		var keys []string
		for path := range all {
			keys = append(keys, path)
		}
		sort.Strings(keys)
		t.Fatalf("the job's record holds no CPU load of the machine; its fields are: %s", strings.Join(keys, " "))
	}
}

// L87 and L197 (29 November, 14 December): a 7-minute run took 45 minutes and the time could not be attributed;
// overlapping timers could not say where a slowdown was. A job's own record has to divide its elapsed time between
// the time it waited (queued) and the time its steps worked, and state the rest as unattributed time explicitly.
// FINDING: the job's record holds started, ended and each step's seconds, and nothing that says how the difference
// between them divides, or that any of it is unknown.
func TestL87L197AJobSaysWhereItsElapsedTimeWentAndStatesWhatItCannotAttribute(t *testing.T) {
	b := newBox(t)
	result := ssot2DiagnosticsOneJob(t, b)
	started, ended := result["started"].(float64), result["ended"].(float64)
	steps := result["steps"].([]any)
	var worked float64
	for _, s := range steps {
		worked += s.(map[string]any)["seconds"].(float64)
	}
	if ended-started < 1 || worked < 1 {
		t.Fatalf("the good control: a step that sleeps a second: elapsed %v, steps %v", ended-started, worked)
	}
	all := map[string]any{}
	ssot2DiagnosticsKeys("job", result, all)
	find := func(pattern string) (string, float64) {
		for path, value := range all {
			if n, ok := value.(float64); ok && regexp.MustCompile(pattern).MatchString(path) {
				return path, n
			}
		}
		return "", -1
	}
	waitPath, _ := find(`(?i)wait|queued_s|queue_s`)
	unknownPath, unknown := find(`(?i)unattributed|unaccounted|unknown_s|other_s`)
	if waitPath == "" || unknownPath == "" {
		t.Fatalf("the job's record does not divide its elapsed time %.3f s (steps %.3f s) into waiting, work and an explicit unattributed part (wait field %q, unattributed field %q)", ended-started, worked, waitPath, unknownPath)
	}
	if d := (ended - started) - worked - unknown; d > 0.05 || d < -0.05 {
		t.Fatalf("the unattributed time %.3f s is not what the steps leave of the elapsed time %.3f s (steps %.3f s)", unknown, ended-started, worked)
	}
}

// L111, the words of the human `gate status`: a record of a running job that cannot be read, while its runner holds
// the job, is named as unreadable by its job and its phase, in what a person reads as in --json.
// FINDING: --json says `_unreadable`; the text a person reads prints the line of a running job with its workspace and
// commit empty and says nothing of the record being unreadable.
func TestL111TheGateStatusATextPersonReadsSaysARunningRecordIsUnreadable(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "release"))
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("hold", hold)}}},
	})
	b.commit("a step that is held")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	live := jobIDs(reply)[0]
	laneState(t, b, "running", live)
	liveFile := filepath.Join(b.home, "state", "running", live+".json")
	if err := os.WriteFile(liveFile, []byte("{not json, live"), 0o644); err != nil {
		t.Fatal(err)
	}
	ssotDiagnosticsAge(t, liveFile)
	// Good control: the same record, as a program reads it, is named unreadable and its job is known.
	var seen map[string]any
	for _, row := range ssotDiagnosticsStatus(t, b)["running"].([]any) {
		if row.(map[string]any)["id"] == live {
			seen = row.(map[string]any)
		}
	}
	if seen == nil || seen["_unreadable"] != true {
		t.Fatalf("the good control: gate status --json does not say the record is unreadable: %v", seen)
	}
	_, text, _ := b.gate("status")
	if !strings.Contains(text, "running: job "+live) || !strings.Contains(strings.ToLower(text), "unreadable") {
		t.Fatalf("what a person reads names job %s but does not say its record is unreadable:\n%s", live, text)
	}
}

// L202 and L213, what an interrupted job keeps: the terminal step and its bounded last output. A job whose runner
// died while its step was running keeps its reason, workspace and commit (the other tests), but not the step: the
// result says `steps: []`, so a person reading `gate status <job>` cannot tell which step was running or what it had printed.
// FINDING: the interrupted job's retained result has no step.
func TestL202L213AnInterruptedJobNamesTheStepThatWasRunningAndKeepsItsLastOutput(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "release"))
	long := ssot2DiagnosticsLongOutput(b)
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1/src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("print", long) + " && " + stepCmd("hold", hold)}}},
	})
	b.commit("a step that prints and is then held")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	job := jobIDs(reply)[0]
	marker := laneState(t, b, "running", job)
	waitFor(t, "the step's output", func() bool {
		raw, _ := os.ReadFile(filepath.Join(b.home, "jobs", job, "01-b-1.log"))
		return strings.Contains(string(raw), "output line 099")
	})
	kill(t, marker["runner_pid"])
	res := resultOf(t, b, job)
	step := stepNamed(res, "b:1")
	if res["status"] != "interrupted" || step == nil || !strings.Contains(fmt.Sprint(step["tail"]), "output line 099") {
		t.Fatalf("the interrupted job's result does not name the step that was running and its last output: %v", res)
	}
}
