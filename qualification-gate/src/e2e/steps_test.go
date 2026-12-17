package e2e_test

import (
	"fmt"
	"testing"
)

// A change voids only the steps it bears on (GPT-17; D11), from acceptance/test_fixes.py (EachStepItsOwn),
// ported 11 December 2026.

// asked sends a request and returns the names of the steps of each job it queued.
func asked(t *testing.T, b *envBox, extra ...string) ([][]string, map[string]any) {
	t.Helper()
	_, reply := b.runJSON("build", extra...)
	var out [][]string
	for _, j := range reply["jobs"].([]any) {
		var names []string
		for _, s := range j.(map[string]any)["steps"].([]any) {
			names = append(names, fmt.Sprint(s))
		}
		out = append(out, names)
	}
	return out, reply
}

func passes(t *testing.T, b *envBox, why string, extra ...string) {
	t.Helper()
	_, reply := b.runJSON("build", extra...)
	if wcode, results := b.waitJobs(reply); wcode != 0 || (reply["status"] != "queued" && reply["status"] != "pass") {
		t.Fatalf("%s: %v %v", why, reply["status"], results)
	}
}

// withTests is the toy's first workspace alone, its b step reading less than the workspace, with a test step.
func withTests(b *envBox, pack string) map[string]any {
	cfg := toyConfig(b)
	ws := cfg["workspaces"].([]any)[0].(map[string]any)
	ws["b"] = []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws1-b", "src.txt"), "reads": []string{"ws1", "docs"}}}
	ws["package"] = []map[string]any{{"cmd": stepCmd("step", b.ledger, pack, "src.txt"), "outputs": []string{pack + ".out"}}}
	ws["tests"] = []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws1-test", "src.txt"), "reads": []string{"docs"}}}
	cfg["workspaces"] = []any{ws}
	return cfg
}

func TestStepsAPackageCommandChangedDoesNotRerunTheTests(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.writeConfig(withTests(b, "ws1-pack"))
	b.commit("with tests")
	b.startServices()
	passes(t, b, "the first build")
	b.writeConfig(withTests(b, "ws1-pack2"))
	b.commit("another package command")
	if steps, reply := asked(t, b); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("a package command changed, asked to build: %v %v", reply["status"], steps)
	}
}

func TestStepsAFileOneStepDoesNotReadDoesNotRerunIt(t *testing.T) {
	// b reads only ws1 and docs; the shared file is read by the build, so the test, though it declares only docs,
	// runs on what was built again
	b := newBox(t)
	seedToyRepo(b)
	b.writeConfig(withTests(b, "ws1-pack"))
	b.commit("with tests")
	b.startServices()
	passes(t, b, "the first build")
	b.write("shared/lib.txt", "shared, changed\n")
	b.commit("a file b does not read")
	if steps, reply := asked(t, b); fmt.Sprint(steps) != "[[build:1 test:1]]" {
		t.Fatalf("a file b does not read changed: %v %v", reply["status"], steps)
	}
}
