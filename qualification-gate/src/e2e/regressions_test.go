package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestRegressionADeletedOutputIsBuiltAgain(t *testing.T) {
	b, target := builtToy(t)
	if err := os.Remove(filepath.Join(target, "ws1-build.out")); err != nil {
		t.Fatal(err)
	}
	rebuilt(t, b, target, "a product was deleted")
}

func TestRegressionAProductReplacedAtTheSameSizeIsNotReused(t *testing.T) {
	for _, keepTime := range []bool{false, true} { // G3: a product is known by its content, not its size, time and mode
		b, target := builtToy(t)
		product := filepath.Join(target, "ws1-build.out")
		before, err := os.Stat(product)
		if err != nil {
			t.Fatal(err)
		}
		original, _ := os.ReadFile(product)
		if err := os.WriteFile(product, append([]byte("bad"), original[3:]...), before.Mode()); err != nil {
			t.Fatal(err)
		}
		when := before.ModTime()
		if !keepTime {
			when = when.Add(2 * time.Second)
		}
		_ = os.Chtimes(product, when, when)
		if after, _ := os.Stat(product); after.Size() != before.Size() || (keepTime && !after.ModTime().Equal(before.ModTime())) {
			t.Fatalf("the fixture did not keep the size (and time): %v then %v", before, after)
		}
		rebuilt(t, b, target, map[bool]string{false: "a product was replaced at the same size", true: "a product was replaced with its size, time and mode kept"}[keepTime])
	}
}

func TestRegressionASwallowedCompilerRefusalFailsClassA(t *testing.T) {
	b := newBox(t)
	b.write("code.txt", "ok\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "swallow", "cmd": stepCmd("swallow")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	b.commit("a check that compiles and hides the refusal")
	if code, _, errOut := b.gate("standin", "install"); code != 0 {
		t.Skipf("the stand-in cannot be built here (no rustc): %s", errOut)
	}
	b.startServices()
	for round := 0; round < 2; round++ { // and again: the failure is not stored as a pass
		code, reply := b.runJSON("build")
		jobs, _ := reply["jobs"].([]any)
		if code != 1 || reply["status"] != "class-a-failed" || len(jobs) != 0 {
			t.Fatalf("a check that swallowed a refused compile: %d %v", code, reply)
		}
		checks := reply["class_a"].(map[string]any)["checks"].([]any)
		if tail, _ := checks[0].(map[string]any)["tail"].(string); !strings.Contains(tail, "compiler admission refused") {
			t.Fatalf("the check's failure does not say a compile was refused: %q", tail)
		}
	}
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

func TestRegressionADeletedProgramIsBuiltAgain(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	makeCargoWorkspace(b)
	run := func(why string) string {
		t.Helper()
		code, reply := b.ciJSON("build")
		if code != 0 || reply["final"] != "pass" {
			t.Fatalf("%s: %d %v", why, code, reply)
		}
		results, _ := reply["results"].([]any)
		if len(results) == 0 {
			return ""
		}
		return results[0].(map[string]any)["target"].(string)
	}
	program := filepath.Join(run("the first build"), "release", "app"+exeExt)
	says := func() string {
		out, err := exec.Command(program).Output()
		if err != nil {
			t.Fatalf("the program Cargo built: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if says() != "3" {
		t.Fatalf("the program says %q", says())
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if run("after its program was deleted") == "" {
		t.Fatal("a deleted program was answered from what was stored: nothing was built")
	}
	if says() != "3" {
		t.Fatalf("the program built again says %q", says())
	}
}

// Gate boss's Savant finding, 12 December (broker.go): a later step that removes or rewrites a file an earlier step
// with no declared outputs made took that step's evidence away but left it marked as built, so the next request
// reused it with its product gone. The earlier step must run again.
func TestRegressionAProductALaterStepRemovesOrRewritesIsBuiltAgain(t *testing.T) {
	for _, later := range [][]string{{"unmade", "x.out"}, {"made", "x.out", "two"}} {
		b := newBox(t)
		b.write("app/a.txt", "1\n")
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
			"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")},
				"build": []string{stepCmd("made", "x.out", "one"), stepCmd(later...)}}},
		})
		b.commit("two steps, one file")
		b.startServices()
		code, reply := b.runJSON("build")
		if code != 0 || reply["status"] != "queued" {
			t.Fatalf("%s: first build: %d %v", later[0], code, reply)
		}
		if wcode, results := b.waitJobs(reply); wcode != 0 {
			t.Fatalf("%s: first build did not pass: %v", later[0], results)
		}
		code, reply = b.runJSON("build")
		jobs, _ := reply["jobs"].([]any)
		steps, _ := json.Marshal(jobs)
		if code != 0 || len(jobs) != 1 || !strings.Contains(string(steps), `"build:1"`) {
			t.Fatalf("%s: build:1's product is gone, yet it was reused: %d %v", later[0], code, reply)
		}
		_, _ = b.waitJobs(reply)
	}
}
