package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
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

func TestStepsAChangedProductRerunsOnlyTheStepThatMadeIt(t *testing.T) {
	b, target := builtToy(t)
	product := filepath.Join(target, "ws1-b.out")
	f, err := os.OpenFile(product, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("changed outside the gate\n")
	_ = f.Close()
	steps, reply := asked(t, b, "--workspace", "ws1")
	if fmt.Sprint(steps) != "[[b:1]]" {
		t.Fatalf("one step's product changed: the job's steps are %v (%v)", steps, reply["status"])
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 {
		t.Fatalf("the rerun: %v", results)
	}
	if got, _ := os.ReadFile(product); string(got) != "ws1 ok\n" {
		t.Fatalf("the product after its step ran again: %q", got)
	}
	if steps, reply = asked(t, b, "--workspace", "ws1"); reply["status"] != "pass" || len(steps) != 0 {
		t.Fatalf("asked again: %v %v", reply["status"], steps)
	}
}

func TestStepsWhatNoStepWroteAndWhatIsCargosOwnVoidsNothing(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "b": []string{stepCmd("litter")}}},
	})
	b.commit("a step that leaves a product and a file in deps")
	b.startServices()
	_, reply := b.runJSON("build")
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("the first build: %v", results)
	}
	target := results[0]["target"].(string)
	stray := filepath.Join(target, "release", "left-by-a-tool.txt")
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for round := 0; round < 2; round++ {
		// a file a tool leaves, then takes away; a file in deps changed and one added; Cargo's scratch rewritten
		if round == 0 {
			put(stray, "left here by something that is not a step")
		} else if err := os.Remove(stray); err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(target, "release", "deps", "libx-0123456789abcdef.rlib"), fmt.Sprintf("x changed %d", round))
		put(filepath.Join(target, "release", "deps", fmt.Sprintf("tmp%d.o", round)), "scratch")
		put(filepath.Join(target, "tmp", "scratch.txt"), fmt.Sprintf("rewritten by a test, round %d", round))
		if steps, reply := asked(t, b); reply["status"] != "pass" || len(steps) != 0 {
			t.Fatalf("round %d: what no step wrote, or Cargo's own, voided a step: %v %v", round, reply["status"], steps)
		}
		// a commit that changes what the step reads runs it again, with the stray file there
		b.write("src.txt", fmt.Sprintf("round %d\n", round))
		b.commit(fmt.Sprintf("round %d", round))
		passes(t, b, "a commit that changes what the step reads")
	}
	// the step's own product, changed, is still caught
	put(filepath.Join(target, "bundle.bin"), "not what the step wrote")
	if steps, reply := asked(t, b); fmt.Sprint(steps) != "[[b:1]]" {
		t.Fatalf("the step's own product was changed: %v %v", reply["status"], steps)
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
