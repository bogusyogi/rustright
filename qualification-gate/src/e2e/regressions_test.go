package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The reviewer's regression cases, from acceptance/test_review_regressions.py (ported 11 December 2026: the owner,
// "I asked python tests to be replaced by go").

// builtToy is the toy repository built once through the services, and the target folder of ws1.
func builtToy(t *testing.T) (*envBox, string) {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	code, reply := b.runJSON("build")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("first build: %d %v", code, reply)
	}
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("first build did not pass: %v", results)
	}
	for _, r := range results {
		if r["workspace"] == "ws1" {
			return b, r["target"].(string)
		}
	}
	t.Fatalf("no job for ws1: %v", results)
	return nil, ""
}

// rebuilt asks again and holds that exactly ws1 is built again, passes, and leaves its product as the commit has it.
func rebuilt(t *testing.T, b *envBox, target, why string) {
	t.Helper()
	code, reply := b.runJSON("build")
	jobs, _ := reply["jobs"].([]any)
	if code != 0 || reply["status"] != "queued" || len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "ws1" {
		t.Fatalf("%s: answered from what was stored instead of building ws1 again: %d %v", why, code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 {
		t.Fatalf("%s: the rebuild did not pass: %v", why, results)
	}
	if got, err := os.ReadFile(filepath.Join(target, "ws1-build.out")); err != nil || string(got) != "ws1 ok\n" {
		t.Fatalf("%s: the product after the rebuild: %q, %v", why, got, err)
	}
	if code, reply = b.runJSON("build"); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("%s: the same request again was not answered from what is stored: %d %v", why, code, reply)
	}
}

func TestRegressionADeletedTargetIsNotAnIdenticalPass(t *testing.T) {
	b, target := builtToy(t)
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	// Even an empty folder another tool made again is not the target that passed.
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	rebuilt(t, b, target, "the target folder was deleted and made again empty")
}

func TestRegressionGateCIStartsNoServices(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, reply := b.ciJSON("build", "--workspace", "ws1")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("gate ci: %d %v", code, reply)
	}
	for _, name := range []string{"gate.alive", "broker.alive"} {
		if _, err := os.Stat(filepath.Join(b.home, "state", name)); err == nil {
			t.Fatalf("gate ci left %s: it started a service", name)
		}
	}
	if len(b.ledgerEvents("step")) == 0 {
		t.Fatal("gate ci ran no step")
	}
}

func TestRegressionATamperedVerdictRefusesTheJob(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	sha := b.git("rev-parse", "HEAD")
	b.startService("serve") // the request is taken and queued; nothing builds yet
	code, reply := b.runJSON("build", "--workspace", "ws1")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %d %v", code, reply)
	}
	vcode, vout, _ := b.gate("verdict-path", b.repo)
	if vcode != 0 {
		t.Fatalf("verdict-path: %d", vcode)
	}
	path := strings.ReplaceAll(strings.TrimSpace(vout), "{commit}", sha)
	var verdict map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &verdict) != nil || verdict["schema"] != "rightkit.class-a-verdict/1" {
		t.Fatalf("the verdict at %s: %v %v", path, err, verdict["schema"])
	}
	scans := verdict["scans"].([]any)
	verdict["scans"] = scans[:len(scans)-1]
	edited, _ := json.Marshal(verdict)
	if err := os.WriteFile(path, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	b.startService("broker")
	wcode, results := b.waitJobs(reply)
	if wcode == 0 || results[0]["status"] != "refused" {
		t.Fatalf("a job whose Class A verdict was edited after it was queued: %d %v", wcode, results)
	}
	if steps := b.ledgerEvents("step"); len(steps) != 0 {
		t.Fatalf("steps ran under an edited verdict: %v", steps)
	}
}

