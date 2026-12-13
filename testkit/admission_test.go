package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One real-process journey owns its state: refusal, selective correction,
// warm reuse, committed-source isolation, and the real alternate executable.
func TestCommittedSourceAndClassA(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	r.Write("a/value.txt", "BAD a\n")
	r.Write("b/value.txt", "BAD b\n")
	r.Write("notes/readme.txt", "documentation\n")
	checks := append(r.FloorChecks(), r.Check("check-a", "a/value.txt"), r.Check("check-b", "b/value.txt"))
	r.Config(M{"checks": checks, "workspaces": []any{
		M{"id": "a", "dir": "a", "reads": []string{"a"}, "b": []any{M{"cmd": r.Step("build-a", "value.txt", "a.out"), "outputs": []string{"a.out"}}}},
		M{"id": "b", "dir": "b", "reads": []string{"b"}, "b": []any{M{"cmd": r.Step("build-b", "value.txt", "b.out"), "outputs": []string{"b.out"}}}},
	}})
	r.Commit("two invalid inputs")
	r.StartServices()
	if !r.Case("reject-before-work", func(t *testing.T) {
		code, reply := r.Run("b")
		Assert(t, code != 0 && Text(reply, "status") == "class-a-failed", "wrong admission refusal: %d %v", code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("build-a") == 0 && r.Count("build-b") == 0, "failed checks started work: %v", reply)
		Assert(t, r.Count("check-a") == 1 && r.Count("check-b") == 1, "all required checks must execute on first admission")
	}) {
		return
	}
	r.Write("a/value.txt", "good a\n")
	r.Commit("repair only a")
	if !r.Case("partial-correction", func(t *testing.T) {
		code, reply := r.Run("b")
		Assert(t, code != 0 && Text(reply, "status") == "class-a-failed", "one remaining failure incorrectly admitted: %d %v", code, reply)
		Assert(t, r.Count("build-a") == 0 && r.Count("build-b") == 0, "partial correction started build")
	}) {
		return
	}
	r.Write("b/value.txt", "good b\n")
	r.Commit("repair b")
	if !r.Case("execute-and-verify-artifacts", func(t *testing.T) {
		code, reply := r.Run("b")
		Assert(t, code == 0 && len(Rows(reply["jobs"])) == 2, "expected two admitted jobs: %d %v", code, reply)
		results := r.Wait(reply)
		Assert(t, len(results) == 2, "wrong result count: %v", results)
		for _, result := range results {
			Assert(t, Text(result, "status") == "pass", "failed admitted job: %v", result)
			ws := Text(result, "workspace")
			raw, err := os.ReadFile(filepath.Join(Text(result, "target"), ws+".out"))
			Assert(t, err == nil && string(raw) == "good "+ws+"\n", "wrong committed artifact for %s: %q %v", ws, raw, err)
		}
		Assert(t, r.Count("build-a") == 1 && r.Count("build-b") == 1, "duplicate work on first admitted request")
	}) {
		return
	}
	if !r.Case("warm-and-unrelated-commit", func(t *testing.T) {
		beforeA, beforeB := r.Count("check-a"), r.Count("check-b")
		code, reply := r.Run("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0, "warm request queued work: %v", reply)
		r.Write("notes/readme.txt", "new unrelated text\n")
		r.Commit("docs only")
		code, reply = r.Run("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("build-a") == 1 && r.Count("build-b") == 1, "unrelated commit reran workload")
		Assert(t, r.Count("check-a") == beforeA && r.Count("check-b") == beforeB, "unchanged required checks reran")
	}) {
		return
	}
	if !r.Case("dirty-working-copy-is-not-input", func(t *testing.T) {
		r.Write("a/value.txt", "BAD uncommitted\n")
		code, reply := r.Run("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("build-a") == 1, "uncommitted source altered the build")
		Assert(t, strings.Contains(r.Read("a/value.txt"), "BAD uncommitted"), "gate overwrote developer file")
		r.Git("checkout", "--", "a/value.txt")
	}) {
		return
	}
	Assert(t, GateAltPath() != "", "alternate gate binary is required for version-independent reuse proof")
	r.Case("restart-with-new-gate-version", func(t *testing.T) {
		r.StopServices()
		r.Bin = GateAltPath()
		r.StartServices()
		code, reply := r.Run("b")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0 && r.Count("build-a") == 1 && r.Count("build-b") == 1, "gate version changed input identity")
	})
}
