package e2e_test

import (
	"path/filepath"
	"testing"
)

// An exact-revision test pass cannot claim a file merely left in the live
// target by a successful earlier test. A newly written file may be sealed.
func TestPackageRejectsTestWhichLeavesEarlierOutputInTarget(t *testing.T) {
	for _, class := range []string{"b", "tests"} {
		for _, writes := range []bool{true, false} {
			t.Run(class+"/"+map[bool]string{true: "newly produced", false: "left from earlier revision"}[writes], func(t *testing.T) {
				j := newJourney(t)
				j.write("src.txt", "unchanged producer source\n")
				target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
				testPath := filepath.Join(target, "test-evidence")
				archive := filepath.Join(target, "archive")
				plan := func(test string) {
					j.plan(planOf(nil, space("app", map[string]any{
						"build":   []any{makes(stepCmd("made", "artifact", "built"), "artifact")},
						class:     []any{makes(j.note("tested")+" && "+test, "test-evidence")},
						"package": []any{makes(j.note("packed")+" && "+stepCmd("made-from", "archive", testPath), "archive")},
					})))
				}
				plan(stepCmd("made", "test-evidence", "old test output"))
				j.commit("original test writes a file")
				build := []string{"build", "--workspace", "app", "--to", "package"}
				stored := []string{"stored", "--workspace", "app", "--to", "package"}
				j.ask(0, build...)
				j.ask(0, build...) // same-revision warm run must not clear or rerun a cached producer
				prior := j.ask(0, stored...)
				var archived string
				for i := 0; i < 3; i++ {
					if at(prior, "workspaces", "app", "stored", i, "class") == "package" {
						folder, _ := at(prior, "workspaces", "app", "stored", i, "folder").(string)
						if folder != "" {
							archived = filepath.Join(folder, "archive")
						}
					}
				}
				if archived == "" || j.noted() != "tested,packed" {
					t.Fatalf("warm package did not reuse its verified products: %v; ran %q", prior, j.noted())
				}
				seal := fileSHA(t, archived)
				if readText(t, testPath) != "old test output" || readText(t, archive) != "old test output" {
					t.Fatal("first package must leave its actual old test output in the live target")
				}
				next := stepCmd("pass")
				if writes {
					next = stepCmd("made", "test-evidence", "new test output")
				}
				plan(next)
				j.commit("change the test command only")
				code, result := gateJSON(t, j.envBox, build...)
				check, receipt := gateJSON(t, j.envBox, stored...)
				if writes {
					if code != 0 || check != 0 || j.noted() != "tested,packed,tested,packed" || readText(t, archive) != "new test output" {
						t.Fatalf("a fresh test output could not qualify: %d %v / %d %v, ran %q", code, result, check, receipt, j.noted())
					}
				} else if code == 0 || check == 0 || j.noted() != "tested,packed,tested" || fileSHA(t, archived) != seal {
					t.Errorf("a previous test's output qualified or reached packaging: %d %v / %d %v, ran %q", code, result, check, receipt, j.noted())
				}
			})
		}
	}
}
