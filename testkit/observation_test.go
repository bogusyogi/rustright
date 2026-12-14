package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Observe the actual executable at the process boundary. The copied probe
// delegates every invocation to the absolute real program in its sidecar.
func observeTool(t *testing.T, r *Rig, name, ledger string) {
	t.Helper()
	real, err := exec.LookPath(name)
	Assert(t, err == nil, "find actual %s: %v", name, err)
	real, err = filepath.Abs(real)
	Assert(t, err == nil, "resolve actual %s: %v", name, err)
	bin := filepath.Join(r.Root, "observed-"+name)
	Assert(t, os.MkdirAll(bin, 0o755) == nil, "create observation folder")
	program := filepath.Join(bin, name+filepath.Ext(ProbePath()))
	raw, err := os.ReadFile(ProbePath())
	Assert(t, err == nil && os.WriteFile(program, raw, 0o755) == nil, "install %s observer: %v", name, err)
	config, _ := json.Marshal(M{"program": real, "ledger": ledger})
	Assert(t, os.WriteFile(program+".json", config, 0o644) == nil, "bind %s observer to actual tool", name)
	r.Env["PATH"] = bin + string(os.PathListSeparator) + r.Env["PATH"]
}

func gitPurpose(args []string) string {
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c" || args[0] == "--git-dir" || args[0] == "--work-tree") {
		args = args[2:]
	}
	if len(args) == 0 {
		return "missing-command"
	}
	switch args[0] {
	case "ls-tree":
		return "read-committed-tree"
	case "show":
		return "read-declared-configuration"
	case "rev-parse":
		if len(args) > 1 && strings.HasPrefix(args[1], "--") {
			return "repository-identity:" + args[1]
		}
		return "commit-or-tree-identity"
	case "cat-file":
		return "verify-object-type"
	case "read-tree", "update-index", "checkout-index", "diff-index":
		return "snapshot:" + args[0]
	default:
		return args[0] // retain unexpected purposes explicitly in the evidence
	}
}

func saveObservation(t *testing.T, r *Rig, name string, value any) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("RR_RUN_DIR"), "observations", filepath.Base(r.Root))
	Assert(t, os.MkdirAll(dir, 0o755) == nil, "create retained observation directory")
	raw, err := json.MarshalIndent(value, "", "  ")
	Assert(t, err == nil && os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o644) == nil, "save observation %s: %v", name, err)
	t.Logf("RR_OBSERVATION %s", filepath.Join(dir, name))
	return dir
}

// Two finite sizes exercise cold, warm and one-file edits through the real
// request path. The bound is process work, never elapsed speed or CPU load.
func committedInvocationWork(t *testing.T, r *Rig) {
	t.Helper()
	r.StopServices()
	r.Bin = GatePath()
	gitLedger, toolLedger := filepath.Join(r.Root, "git-calls.jsonl"), filepath.Join(r.Root, "fingerprint-calls.jsonl")
	observeTool(t, r, "git", gitLedger)
	measurements := []M{}
	small := map[string]map[string]int{}
	for _, size := range []struct {
		name string
		n    int
	}{{"small", 4}, {"large", 40}} {
		folder := "observed-" + size.name
		checks := r.FloorChecks()
		labels := []string{}
		for i := 0; i < size.n; i++ {
			path, label := fmt.Sprintf("%s/file-%03d.txt", folder, i), fmt.Sprintf("%s-check-%03d", size.name, i)
			r.Write(path, "committed input\n")
			check := r.Check(label, path)
			check["kind"] = "node"
			checks, labels = append(checks, check), append(labels, label)
		}
		r.Config(M{"fingerprints": []string{r.Probe("fingerprint", toolLedger, "declared-tool")}, "checks": checks,
			"workspaces": []any{M{"id": "observed", "dir": ".", "kind": "node", "reads": []string{folder}, "b": []string{r.Probe("pass")}}}})
		r.Commit("measure " + size.name + " committed declaration set")
		for _, state := range []string{"cold", "warm", "edit"} {
			if state == "edit" {
				r.Write(folder+"/file-000.txt", "one committed input changed\n")
				r.Commit("one input changed in " + size.name)
			}
			lifecyclePhase(t, r, "observed-helper-work-"+size.name+"-"+state, func(t *testing.T) {
				beforeGit, beforeTools := len(readWitnessRows(t, gitLedger)), len(readWitnessRows(t, toolLedger))
				beforeChecks := 0
				for _, label := range labels {
					beforeChecks += r.Count(label)
				}
				code, reply := r.CI("preflight")
				AssertPass(t, code, reply)
				Assert(t, len(Rows(reply["jobs"])) == 0, "preflight queued compilation during observation: %v", reply)
				calls := readWitnessRows(t, gitLedger)[beforeGit:]
				counts := map[string]int{}
				for _, call := range calls {
					Assert(t, Text(call, "label") == "git" && Text(call, "program") != "", "not an actual Git delegation: %v", call)
					args := words(call["args"])
					counts[gitPurpose(args)]++
					for _, arg := range args {
						Assert(t, !strings.Contains(arg, ":"+folder+"/file-"), "a separate Git process read an individual declared input: %v", args)
					}
				}
				Assert(t, len(calls) > 0 && len(calls) <= 64 && counts["read-committed-tree"] <= 4,
					"request repeated helper work instead of batching the declared tree: %d %v", len(calls), counts)
				tools := readWitnessRows(t, toolLedger)[beforeTools:]
				Assert(t, len(tools) == 1 && Text(tools[0], "label") == "declared-tool", "declared fingerprint was not asked once per request: %v", tools)
				afterChecks := 0
				for _, label := range labels {
					afterChecks += r.Count(label)
				}
				want := map[string]int{"cold": size.n, "warm": 0, "edit": 1}[state]
				Assert(t, afterChecks-beforeChecks == want, "observed %s %s reran %d checks, want %d", size.name, state, afterChecks-beforeChecks, want)
				if size.name == "small" {
					small[state] = counts
				} else {
					for purpose, n := range counts {
						Assert(t, n <= small[state][purpose]+2, "%s calls grew with input count (%s): small=%v large=%v", purpose, state, small[state], counts)
					}
				}
				measurements = append(measurements, M{"size": size.n, "state": state, "git_calls": len(calls), "by_purpose": counts,
					"fingerprint_calls": len(tools), "check_executions": afterChecks - beforeChecks})
			})
		}
	}
	dir := saveObservation(t, r, "helper-work-evidence.json", M{"scope": "actual Git and declared fingerprint process invocations across two finite input sizes", "measurements": measurements})
	for _, ledger := range []string{gitLedger, toolLedger} {
		raw, err := os.ReadFile(ledger)
		Assert(t, err == nil && os.WriteFile(filepath.Join(dir, filepath.Base(ledger)), raw, 0o644) == nil, "retain actual tool calls: %v", err)
	}
}

type observedSpan struct {
	Label string `json:"label"`
	Job   string `json:"job"`
	Start int64  `json:"start_ns"`
	End   int64  `json:"end_ns"`
}

func intervalUnion(spans []observedSpan) int64 {
	ordered := append([]observedSpan(nil), spans...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Start < ordered[j].Start })
	var total, end int64
	for _, span := range ordered {
		start := span.Start
		if start < end {
			start = end
		}
		if span.End > start {
			total += span.End - start
			end = span.End
		}
	}
	return total
}

func assertObservedIntervals(t *testing.T, r *Rig, spans []observedSpan, elapsed int64) {
	t.Helper()
	Assert(t, len(spans) == 3, "missing observed queue/test/compile intervals: %v", spans)
	for _, span := range spans {
		Assert(t, span.Job != "" && span.Start >= 0 && span.End > span.Start && span.End <= elapsed, "invalid measured interval: %v envelope=%d", span, elapsed)
	}
	wait, held, compile := spans[0], spans[1], spans[2]
	Assert(t, wait.End < held.Start && held.Start <= compile.Start && compile.End <= held.End, "the measured work intervals do not have the witnessed topology: %v", spans)
	union := intervalUnion(spans)
	unattributed := elapsed - union
	Assert(t, union > 0 && unattributed >= 0, "observed intervals exceeded the monotonic request envelope")
	// Sensitivity uses the same measurements: removing a nested span cannot
	// erase time covered by its parent; removing a disjoint span must expose it.
	Assert(t, intervalUnion([]observedSpan{wait, held}) == union, "overlapping held work was double counted")
	withoutWait := elapsed - intervalUnion([]observedSpan{held, compile})
	Assert(t, withoutWait-unattributed == wait.End-wait.Start, "withholding disjoint wait did not expose exactly its uncovered interval")
	withoutHeld := elapsed - intervalUnion([]observedSpan{wait, compile})
	Assert(t, withoutHeld-unattributed == (held.End-held.Start)-(compile.End-compile.Start), "withholding held work removed time still covered by the nested compile")
	saveObservation(t, r, "interval-union-evidence.json", M{"scope": "monotonic externally observed queue, held test and concurrent request spans; unobserved engine work stays unattributed",
		"envelope_ns": elapsed, "spans": spans, "union_ns": union, "unattributed_ns": unattributed,
		"withheld_wait_unattributed_ns": withoutWait, "withheld_held_test_unattributed_ns": withoutHeld})
}
