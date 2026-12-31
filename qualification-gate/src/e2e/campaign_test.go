package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Exercise the installed candidate as a foreground coordinator, using the
// normal child CLI, machine queue, output store and named receipt reader.
func TestJourneyCampaign(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	manifest := "[workspace]\nresolver = \"3\"\nmembers = [\"crates/*\"]\n" + release
	j.write("Cargo.toml", manifest)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	for _, id := range []string{"campaign-a", "campaign-b"} {
		j.write("crates/"+id+"/Cargo.toml", crate(id))
		j.write("crates/"+id+"/src/lib.rs", "pub fn value() -> u32 {\n    1\n}\n\n#[test]\nfn works() {\n    assert_eq!(value(), 1);\n}\n")
	}
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("two independent packages")
	args := []string{"campaign", "--commit", sha, "--workspace", "campaign-a", "--workspace", "campaign-b"}
	history := filepath.Join(j.home, "logs", "builds.jsonl")
	if err := os.MkdirAll(filepath.Dir(history), 0755); err != nil {
		t.Fatal(err)
	}
	seed, _ := json.Marshal(map[string]any{"repo": filepath.FromSlash(j.git("rev-parse", "--show-toplevel")), "crate_seconds": map[string]int{"campaign-a": 400, "campaign-b": 400}})
	if err := os.WriteFile(history, append(seed, '\n'), 0644); err != nil {
		t.Fatal(err)
	}

	j.step("cancelling only the coordinator withdraws its waiting child", func(t *testing.T) {
		queue := j.sharedDir("compile-lane.lock.queue")
		holder := j.project("competitor")
		hold := filepath.Join(j.tmp, "hold-compiler")
		_ = j.held(hold)
		defer letGo(t, hold)
		holder.write("src.txt", "busy\n")
		standardStub(holder.write)
		holder.plan(planOf(nil, space("ws", map[string]any{"kind": "cargo", "b": []string{stepCmd("pass", "cargo")}, "build": []string{holder.note("busy") + " && " + stepCmd("hold", hold)}})))
		holder.commit("hold the compiler")
		busy := holder.start(holder.repo, "build", "--workspace", "ws")
		busy.reaches("competitor owns the compiler", func() bool { return strings.Contains(j.noted(), "busy") })
		r := j.start(j.repo, args...)
		r.says("campaign request 1/2")
		var child string
		r.reaches("child in the compile queue", func() bool {
			runs, _ := j.ask(0, "status", "--folder", j.repo)["waiting"].([]any)
			if len(runs) != 1 {
				return false
			}
			number, _ := at(runs, 0, "pid").(float64)
			pid := strconv.Itoa(int(number))
			tickets, _ := os.ReadDir(queue)
			for _, f := range tickets {
				if pid != "" && strings.HasSuffix(f.Name(), "-"+pid) {
					child = filepath.Join(queue, f.Name())
					return true
				}
			}
			return false
		})
		if runtime.GOOS == "windows" {
			stop := filepath.Join(j.home, "stops", strconv.Itoa(r.cmd.Process.Pid))
			if err := os.MkdirAll(filepath.Dir(stop), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stop, nil, 0644); err != nil {
				t.Fatal(err)
			}
		} else if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if r.ends() == 0 || strings.Contains(r.err(), "campaign request 2/") {
			t.Fatalf("continued after cancellation: %s", r.err())
		}
		if _, err := os.Stat(child); !os.IsNotExist(err) || len(j.runningIn(j.repo)) != 0 || at(j.ask(0, "status", "--folder", j.repo), "waiting", 0) != nil {
			t.Fatalf("orphan child or ticket: %s %v", child, err)
		}
		letGo(t, hold)
		busy.passes("unrelated build")
	})
	j.step("two child receipts combine and a retry starts neither build", func(t *testing.T) {
		code, out, errOut := j.gateOnce(j.repo, args...)
		if code != 0 || !strings.Contains(errOut, "campaign request 2/2") || !strings.Contains(out, "campaign passed: 2") {
			t.Fatalf("two groups: %d %s %s", code, out, errOut)
		}
		doc := j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", "campaign-a", "--workspace", "campaign-b")
		for _, id := range []string{"campaign-a", "campaign-b"} {
			if at(doc, "workspaces", id, "tests_status") != "pass" || at(doc, "workspaces", id, "build_status") != "pass" {
				t.Fatalf("lost %s: %v", id, doc)
			}
		}
		before := readText(t, history)
		if code, out, errOut := j.gateOnce(j.repo, args...); code != 0 || strings.Contains(errOut, "campaign request") || readText(t, history) != before {
			t.Fatalf("resume: %d %s %s", code, out, errOut)
		}
	})
}
