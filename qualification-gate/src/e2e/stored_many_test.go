package e2e_test

import "testing"

func TestStoredManyAdmissions(t *testing.T) {
	j := newJourney(t)
	j.step("one lookup verifies each independent admission", func(t *testing.T) {
		j.clear()
		ws := func(id string) map[string]any {
			return space(id, map[string]any{
				"build": []any{makes(stepCmd("made", id+".txt", id), id+".txt")},
				"tests": []string{stepCmd("wants", id+".txt", id)},
			})
		}
		j.plan(planOf([]map[string]any{
			check("alpha-only", j.note("alpha-check"), "workspace", "alpha", "reads", []string{"src.txt"}),
			check("beta-only", j.note("beta-check"), "workspace", "beta", "reads", []string{"src.txt"}),
		}, ws("alpha"), ws("beta")))
		sha := j.commit("separate admissions")
		one := j.ask(0, "build", "--workspace", "alpha")
		args := []string{"stored", "--commit", sha, "--to", "build", "--workspace", "alpha", "--workspace", "beta"}
		if code, doc := gateJSON(t, j.envBox, args...); code == 0 || at(doc, "status") != "not-stored" {
			t.Fatalf("missing beta: %d %v", code, doc)
		}
		two := j.ask(0, "build", "--workspace", "beta")
		doc := j.ask(0, args...)
		for id, receipt := range map[string]any{"alpha": one["preflight_digest"], "beta": two["preflight_digest"]} {
			if receipt == "" || one["preflight_digest"] == two["preflight_digest"] || at(doc, "workspaces", id, "preflight_digest") != receipt || at(doc, "workspaces", id, "tests_status") != "pass" || at(doc, "workspaces", id, "build_status") != "pass" {
				t.Fatalf("wrong admission: %s %v", id, doc)
			}
		}
		for _, bad := range []string{"alpha", "unknown"} {
			if code, _, _ := j.gateOnce(j.repo, "stored", "--workspace", "alpha", "--workspace", bad); code != 2 {
				t.Errorf("accepted %q: %d", bad, code)
			}
		}
	})
}

func TestStoredManyNoTestsAndUnrelatedFailure(t *testing.T) {
	j := newJourney(t)
	j.step("only requested workspaces determine the combined result", func(t *testing.T) {
		j.clear()
		one := func(id, cmd string, tests ...string) map[string]any {
			return space(id, map[string]any{"build": []string{cmd}, "tests": append([]string{}, tests...)})
		}
		pass := stepCmd("pass")
		j.plan(planOf(nil, one("untested", pass), one("other", pass), one("tested", pass, pass), one("broken", stepCmd("fail", "1"))))
		sha := j.commit("two libraries without tests and an unrelated failure")
		j.ask(0, "build", "--workspace", "untested", "--workspace", "other", "--workspace", "tested")
		j.ask(1, "build", "--workspace", "broken")
		for _, pair := range [][2]string{{"tested", "pass"}, {"other", "not-required"}} {
			doc := j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", "untested", "--workspace", pair[0])
			if doc["build_status"] != "pass" || doc["tests_status"] != pair[1] || at(doc, "workspaces", "untested", "tests_status") != "not-required" {
				t.Errorf("wrong selected status: %v", doc)
			}
		}
	})
}
