package e2e_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// G16, Gate boss's ruling of 12 December (reviewer O24): work never timed on this machine runs only alone, in
// either order. Queued first, it counts at all its request's time, so a timed request after it is refused;
// arriving second, behind timed work, it is refused. Nothing of a refused request is queued.
func TestNeverTimedWorkRunsOnlyAloneInEitherOrder(t *testing.T) {
	for _, untimedFirst := range []bool{true, false} {
		b := newBox(t)
		for _, stage := range []string{"setup", "b", "build", "test", "package"} {
			b.timed(stage, -1) // a machine with no record of any stage
		}
		hold := b.held(filepath.Join(b.tmp, "hold"))
		b.write("w0/a.txt", "0\n")
		b.write("w1/a.txt", "1\n")
		ws := func(id string) map[string]any {
			return map[string]any{"id": id, "dir": id, "reads": []string{id}, "b": []string{stepCmd("hold", hold)}}
		}
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"w0"}}},
			"workspaces": []any{ws("w0"), ws("w1")}})
		b.commit("two workspaces")
		_, vout, _ := b.gate("verdict-path", b.repo)
		b.timed("b", 60, filepath.Base(filepath.Dir(strings.TrimSpace(vout)))+"/w1/b:1") // w1 has been timed; w0 never
		b.startServices()
		first, second := "w0", "w1"
		if !untimedFirst {
			first, second = "w1", "w0"
		}
		if _, reply := b.runJSON("b", "--workspace", first); reply["status"] != "queued" {
			t.Fatalf("untimed first %v: %s alone: %v", untimedFirst, first, reply)
		}
		jobs := func() int { // queued or started: the first may already run
			q, _ := filepath.Glob(filepath.Join(b.home, "queue", "*.json"))
			j, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "job.json"))
			return len(q) + len(j)
		}
		code, reply := b.runJSON("b", "--workspace", second)
		want := map[bool]string{true: "over-60m", false: "never-timed"}[untimedFirst]
		if code == 0 || reply["status"] != "refused" || !strings.HasPrefix(fmt.Sprint(reply["error"]), want) || jobs() != 1 {
			t.Fatalf("untimed first %v: %s after %s: %d %v; jobs %d", untimedFirst, second, first, code, reply, jobs())
		}
	}
}
