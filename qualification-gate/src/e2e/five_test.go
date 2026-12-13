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

// From acceptance/test_gate.py (TheFiveTests), ported 11 December 2026: one test per requirement.

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	var m map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatalf("%s: %v\n%s", path, err, raw)
	}
	return m
}

// forged puts a job straight into the broker's queue, as nothing but the gate should, and returns its result.
func forged(t *testing.T, b *envBox, job map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(job)
	if err := os.WriteFile(filepath.Join(b.home, "queue", "0000-forged.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	b.gate("wait", "0000-forged", "--timeout", "60")
	return readJSONFile(t, filepath.Join(b.home, "jobs", "0000-forged", "result.json"))
}

func stepLabels(b *envBox) string {
	var labels []string
	for _, e := range b.ledgerEvents("step") {
		labels = append(labels, e["label"].(string))
	}
	return fmt.Sprint(labels)
}

func checksRun(b *envBox) string {
	var names []string
	for _, e := range b.ledgerEvents("check") {
		names = append(names, e["name"].(string))
	}
	sort.Strings(names)
	return fmt.Sprint(names)
}

func toyPassed(t *testing.T, to string) *envBox {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	_, reply := b.runJSON(to)
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first request: %v %v", reply, results)
	}
	return b
}

func emptied(b *envBox) { _ = os.WriteFile(b.ledger, nil, 0o644) }

func TestFive5WorkspacesCompileOneAtATimeInOneBuildFolder(t *testing.T) {
	// CHANGED again by Revision 3 (12 December 2026, RR-02/RR-03), which replaces the "token based" ruling of
	// 5 December: one compile at a time on the machine, with the whole budget, in one shared build folder; each
	// workspace keeps its own outputs folder; a job asked last does not wait behind another workspace's job.
	most := 0.8 // D41, Dell and Mac; a cloud machine may use every core (DECISIONS.md, 10 December)
	if everyCore() {
		most = 1.0
	}
	if int(float64(runtime.NumCPU())*most) < 2 {
		t.Skip("this machine's share of its cores is not a budget of two")
	}
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "1.0"
	b.env["GATE_CORE_SHARE"] = fmt.Sprint(2.01 / float64(runtime.NumCPU())) // a budget of two
	b.startServices()
	_, one := b.runJSON("build", "--workspace", "ws1")
	_, later := b.runJSON("package", "--workspace", "ws1") // the same workspace again
	_, two := b.runJSON("build", "--workspace", "ws2")     // asked last, must not wait for it
	for _, reply := range []map[string]any{one, later, two} {
		if reply["status"] != "queued" {
			t.Fatalf("a request was not queued: %v", reply)
		}
	}
	code1, first := b.waitJobs(one)
	code2, second := b.waitJobs(two)
	code3, after := b.waitJobs(later)
	if code1 != 0 || code2 != 0 || code3 != 0 {
		t.Fatalf("the three jobs: %v %v %v", first, second, after)
	}
	steps := b.ledgerEvents("step")
	span := func(match func(label string) bool, most int) (float64, float64, int, map[string]any) {
		lo, hi, n := 0.0, 0.0, 0
		var any map[string]any
		for _, s := range steps {
			if !match(s["label"].(string)) || n == most {
				continue
			}
			if start := s["start"].(float64); n == 0 || start < lo {
				lo = start
			}
			if end := s["end"].(float64); end > hi {
				hi = end
			}
			n, any = n+1, s
		}
		return lo, hi, n, any
	}
	aStart, aEnd, aN, a := span(func(l string) bool { return l == "ws1-b" || l == "ws1-build" }, 2)
	bStart, bEnd, bN, bb := span(func(l string) bool { return strings.HasPrefix(l, "ws2") }, 99)
	if aN != 2 || bN != 2 || (aStart < bEnd && bStart < aEnd) {
		t.Fatalf("the two workspaces compiled at the same time: ws1 %v-%v (%d steps), ws2 %v-%v (%d steps)", aStart, aEnd, aN, bStart, bEnd, bN)
	}
	// the same workspace's second job waited for its first, and reused what the first had passed
	count := func(label string) (n int) {
		for _, s := range steps {
			if s["label"] == label {
				n++
			}
		}
		return n
	}
	if after[0]["started"].(float64) < first[0]["ended"].(float64) || count("ws1-b") != 1 || count("ws1-pack") != 1 {
		t.Fatalf("the same workspace's second job: started %v, the first ended %v; ws1-b ran %d times, ws1-pack %d", after[0]["started"], first[0]["ended"], count("ws1-b"), count("ws1-pack"))
	}
	// every step has the whole budget, no token pool, the machine's one build folder, and its workspace's own outputs
	for _, s := range steps {
		if s["tokens"] != "" || s["jobs"] != "2" || s["build_dir"] != filepath.Join(b.home, "cargo-build") {
			t.Fatalf("a step's jobs, pool and build folder: %v", s)
		}
	}
	if a["target"] == bb["target"] {
		t.Fatalf("two workspaces share an outputs folder: %v", a["target"])
	}
}

// Gate boss, 12 December: a client and a running service that are not the same gate schedule nothing, in either
// direction, so a new client never feeds an old broker its layout. gate status --json names the service's identity.
func TestFive4eAClientAndAServiceOfDifferentGatesScheduleNothing(t *testing.T) {
	b := toyPassed(t, "b")
	b.write("ws1/src.txt", "changed\n")
	b.commit("something to build")
	before := len(b.ledgerEvents(""))
	b.bin = gateAltBin // the client is another build; the running service is not
	code, reply := b.runJSON("b")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "gate-mismatch") || len(b.ledgerEvents("")) != before {
		t.Fatalf("a client of another build against the running service: %d %v", code, reply)
	}
	_, out, _ := b.gate("status", "--json")
	var status map[string]any
	if json.Unmarshal([]byte(out), &status) != nil {
		t.Fatalf("gate status --json: %s", out)
	}
	service, _ := status["service"].(map[string]any)
	if service["gate_commit"] == nil || service["program_sha256"] == "" || service["protocol"] == nil {
		t.Fatalf("gate status --json names no service identity: %v", status)
	}
	// The broker's own, as it started (IF-1, RightKit's door): the same program as the service here.
	broker, _ := status["broker_identity"].(map[string]any)
	if broker["program_sha256"] != service["program_sha256"] || broker["gate_commit"] != service["gate_commit"] || broker["pid"] == service["pid"] {
		t.Fatalf("gate status --json names no broker identity of its own: %v", status)
	}
}
