package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackageWaitingForCompileLaneCannotPassWithoutRunning(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(either(changed, "checkout-moved", "unchanged"), func(t *testing.T) {
			j := newJourney(t)
			standardStub(j.write)
			j.write("qualification-gate/src/main.go", "package main\n") // R5 permits Gate's own package steps.
			j.write("src.txt", "stable build input\n")
			j.write("revision.txt", "one\n")
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "node", "reads": []string{"src.txt"},
				"build":   []string{j.note("warm-build")},
				"package": []string{stepCmd("pass", "cargo") + " && " + j.note("package-ran")},
			})))
			j.commit("warm only the build, not the package")
			j.ask(0, "build", "--workspace", "app")
			warm := strings.Count(j.noted(), "warm-build")
			if warm != 1 {
				t.Fatalf("fixture did not warm the build exactly once: %s", j.noted())
			}

			blocker := j.project("lane-blocker")
			standardStub(blocker.write)
			blocker.write("src.txt", "the other project's input\n")
			hold := filepath.Join(j.tmp, "hold-package-lane")
			blocker.plan(planOf(nil, space("blocker", map[string]any{
				"kind": "node", "reads": []string{"src.txt"},
				"build": []string{stepCmd("pass", "cargo") + " && " + j.note("blocker-compiling") + " && " + stepCmd("hold", hold)},
			})))
			blocker.commit("independent live lane holder")
			_ = blocker.held(hold)
			defer letGo(t, hold) // release the fixture child before parent-process cleanup on failure
			first := blocker.start(blocker.repo, "build", "--workspace", "blocker")
			first.reaches("the holder enters its compile", func() bool {
				return strings.Contains(j.noted(), "blocker-compiling")
			})

			pkg := j.start(j.repo, "build", "--workspace", "app", "--to", "package")
			queue := j.sharedDir("compile-lane.lock.queue")
			pkg.reaches("only the cold package waits in the live lane", func() bool {
				entries, _ := os.ReadDir(queue)
				return len(entries) != 0
			})
			if strings.Count(j.noted(), "warm-build") != warm || strings.Contains(j.noted(), "package-ran") {
				t.Fatalf("fixture did not reach the package-only wait: %s", j.noted())
			}
			if changed {
				j.write("revision.txt", "two\n")
				j.commit("the checkout changes while its package waits")
			}
			letGo(t, hold)
			first.passes("holder released the lane")
			code := pkg.ends()
			packaged := strings.Contains(j.noted(), "package-ran")
			if !changed && (code != 0 || !packaged) || changed && (code != 2 || packaged) {
				t.Fatalf("package returned %d (packaged=%v) after waiting: %s%s", code, packaged, pkg.out(), pkg.err())
			}
		})
	}
}
