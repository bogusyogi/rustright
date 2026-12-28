package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func hasPackageWorkers() bool {
	return runtime.NumCPU() >= 3 || runtime.NumCPU() >= 2 && runtime.GOOS == "linux" && os.Getenv("GITHUB_ACTIONS") == "true"
}

// Each real Go test program has to observe the other one before exiting.
// A batch that starts just one, or gives each the whole machine, fails.
func TestJourneyIndependentGoWorkspaces(t *testing.T) {
	if !hasPackageWorkers() {
		t.Skip("the machine's job budget is one")
	}
	j := newJourney(t)
	version := goToolchain(t)
	var spaces []map[string]any
	for _, id := range []string{"first", "second"} {
		j.write(id+"/go.mod", "module example.org/"+id+"\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
		j.write(id+"/example.go", "package example\n\nfunc One() int { return 1 }\n")
		j.write(id+"/example_test.go", `package example

import (
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestMeet(t *testing.T) {
	ledger, id := os.Getenv("GATE_TEST_LEDGER"), os.Getenv("GATE_WORKSPACE")
	peer := map[string]string{"first":"second","second":"first"}[id]
	jobs, err := strconv.Atoi(os.Getenv("GATE_JOBS"))
	if ledger == "" || peer == "" || One() != 1 || err != nil || jobs < 1 || jobs > runtime.NumCPU()/2 || runtime.GOMAXPROCS(0) != jobs {
		t.Fatalf("workspace=%s workers=%d GOMAXPROCS=%d", id, jobs, runtime.GOMAXPROCS(0))
	}
	if err := os.WriteFile(ledger+"."+id, []byte(peer), 0600); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(90*time.Second); time.Now().Before(until); time.Sleep(25*time.Millisecond) {
		if other, err := os.ReadFile(ledger+"."+peer); err == nil && string(other)==id {
			return
		}
	}
	t.Fatal("the other Go test never ran alongside this one")
}
`)
		spaces = append(spaces, space(id, map[string]any{
			"dir": id, "kind": "go", "toolchain": version,
			"build": []string{"go build ./..."},
			"tests": []string{"go test -count=1 ./..."},
		}))
	}
	cfg := planOf(nil, spaces...)
	cfg["env"] = []string{"GATE_TEST_LEDGER"}
	j.plan(cfg)
	j.write(".gate.toml", "parallel_tests = true\n"+readText(t, filepath.Join(j.repo, ".gate.toml")))
	j.commit("two independent Go modules run together")
	doc := j.ask(0, "build", "--workspace", "first", "--workspace", "second")
	for _, id := range []string{"first", "second"} {
		mark, err := os.ReadFile(j.ledger + "." + id)
		if err != nil || len(mark) == 0 || at(doc, "build", "workspaces", id, "status") != "pass" {
			t.Errorf("missing execution evidence for %s: %q, %v", id, mark, err)
		}
	}
}

// Two independent Node workspaces must be able to make progress together. Each
// process waits for the other to start, so a serial scheduler cannot pass by
// chance on a fast machine. The control exercises the same commands without
// opting in, and a shared-directory producer must finish before its consumer.
func TestJourneyIndependentNodeWorkspaces(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("CI must provide Node for the workspace commands")
		}
		t.Skip("Node is required for the real workspace commands")
	}
	if !hasPackageWorkers() {
		t.Skip("the machine's job budget is one")
	}
	j := newJourney(t)
	j.write("barrier.cjs", `
const fs = require("node:fs");
const [name, mode] = process.argv.slice(2);
const ledger = process.env.GATE_TEST_LEDGER;
const event = value => fs.appendFileSync(ledger + ".events", value + "\n");
const marker = name => ledger + "." + name;
event(name + "-start");
if (mode === "meet") {
  if (!process.env.GATE_JOBS || process.env.VITEST_MAX_WORKERS !== process.env.GATE_JOBS) {
    throw Error("Vitest did not receive the share of this package");
  }
  fs.writeFileSync(marker(name), "started");
  const until = Date.now() + 120000;
  const peer = name === "a" ? "b" : "a";
  const poll = () => {
    if (fs.existsSync(marker(peer))) {
      event(name + "-end");
    } else if (Date.now() >= until) {
      throw Error("the other workspace never started");
    } else {
      setTimeout(poll, 25);
    }
  };
  poll();
} else {
  if (mode === "produce") fs.writeFileSync(marker("product"), "complete");
  if (mode === "consume" && fs.readFileSync(marker("product"), "utf8") !== "complete") {
    throw Error("the producer did not finish");
  }
  event(name + "-end");
}
`)
	j.write("a/input.txt", "a\n")
	j.write("b/input.txt", "b\n")
	workspace := func(id, dir, name, mode string) map[string]any {
		return space(id, map[string]any{
			"dir": dir, "kind": "node",
			"reads": []string{"barrier.cjs", "src.txt"},
			"build": []string{"node ../barrier.cjs " + name + " " + mode},
		})
	}
	events := func(t *testing.T) []string {
		t.Helper()
		raw, err := os.ReadFile(j.ledger + ".events")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(raw))
	}
	reset := func(t *testing.T) {
		t.Helper()
		for _, suffix := range []string{".events", ".a", ".b", ".product"} {
			if err := os.Remove(j.ledger + suffix); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
	}
	plan := func(parallel bool, spaces ...map[string]any) {
		cfg := planOf(nil, spaces...)
		cfg["env"] = []string{"GATE_TEST_LEDGER"}
		j.plan(cfg)
		if parallel {
			j.write(".gate.toml", "parallel_tests = true\n"+readText(t, filepath.Join(j.repo, ".gate.toml")))
		}
	}
	build := func(ids ...string) {
		args := []string{"build"}
		for _, id := range ids {
			args = append(args, "--workspace", id)
		}
		j.say(0, args...)
	}

	j.step("independent workspaces meet", func(t *testing.T) {
		reset(t)
		plan(true, workspace("a", "a", "a", "meet"), workspace("b", "b", "b", "meet"))
		j.commit("independent Node workspaces meet")
		build("a", "b")
		got := events(t)
		if len(got) != 4 || !slices.Contains(got[:2], "a-start") || !slices.Contains(got[:2], "b-start") ||
			!slices.Contains(got[2:], "a-end") || !slices.Contains(got[2:], "b-end") {
			t.Fatalf("both workspaces must start before either ends, got %v", got)
		}
	})
	j.step("Node test runners cannot each claim the whole machine", func(t *testing.T) {
		reset(t)
		j.write("src.txt", "built-in test runners\n")
		var spaces []map[string]any
		for _, id := range []string{"a", "b"} {
			w := workspace(id, id, id, "meet")
			w["tests"] = []string{"node --test one.test.cjs two.test.cjs"}
			spaces = append(spaces, w)
			for _, name := range []string{"one", "two"} {
				j.write(id+"/"+name+".test.cjs", `
const {test} = require("node:test");
const fs = require("node:fs");
const path = require("node:path");
const id = process.env.GATE_WORKSPACE;
const file = path.basename(__filename);
const record = phase => fs.appendFileSync(process.env.GATE_TEST_LEDGER + ".runs", id + "-" + file + "-" + phase + "\n");
test(file, async () => {
  record("start");
  await new Promise(resolve => setTimeout(resolve, 250));
  record("finish");
});
`)
			}
		}
		plan(true, spaces...)
		j.commit("independent builds with multi-file Node tests")
		build("a", "b")
		raw, err := os.ReadFile(j.ledger + ".runs")
		if err != nil {
			t.Fatal(err)
		}
		runs := strings.Fields(string(raw))
		if len(runs) != 8 {
			t.Fatalf("two files per package must start and finish: %v", runs)
		}
		for index, id := range []string{"a", "b"} {
			group := runs[index*4 : index*4+4]
			for _, name := range []string{"one", "two"} {
				for _, phase := range []string{"start", "finish"} {
					if !slices.Contains(group, id+"-"+name+".test.cjs-"+phase) {
						t.Fatalf("uncapped Node runners overlapped or skipped a test: %v", runs)
					}
				}
			}
		}
	})
	j.step("without opt in workspaces stay in order", func(t *testing.T) {
		reset(t)
		j.write("src.txt", "serial control\n")
		plan(false, workspace("a", "a", "a", "record"), workspace("b", "b", "b", "record"))
		j.commit("Node workspaces without parallel tests")
		build("a", "b")
		if got := events(t); !slices.Equal(got, []string{"a-start", "a-end", "b-start", "b-end"}) {
			t.Fatalf("the non-opted-in build ran in a different order: %v", got)
		}
	})
	j.step("shared directory preserves producer order", func(t *testing.T) {
		reset(t)
		j.write("src.txt", "shared directory control\n")
		plan(true, workspace("a", "a", "a", "produce"), workspace("b", "a", "b", "consume"))
		j.commit("Node workspaces sharing a directory")
		build("a", "b")
		if got := events(t); !slices.Equal(got, []string{"a-start", "a-end", "b-start", "b-end"}) {
			t.Fatalf("a shared directory was used out of order: %v", got)
		}
	})
	j.step("a version range can resolve to a sibling", func(t *testing.T) {
		reset(t)
		j.write("src.txt", "linked semver dependency\n")
		j.write("a/package.json", `{"name":"@example/producer","version":"1.0.0"}`+"\n")
		j.write("b/package.json", `{"name":"@example/consumer","dependencies":{"@example/producer":"^1.0.0"}}`+"\n")
		j.write("pnpm-workspace.yaml", "packages: [a, b]\nlinkWorkspacePackages: true\n")
		plan(true, workspace("a", "a", "a", "produce"), workspace("b", "b", "b", "consume"))
		j.commit("a linked producer finishes before its semver consumer")
		build("a", "b")
		if got := events(t); !slices.Equal(got, []string{"a-start", "a-end", "b-start", "b-end"}) {
			t.Fatalf("semver-linked packages overlapped: %v", got)
		}
	})
}

// A cold Gate process must read only the files discovery asks for. Increasing
// the number of Go modules must not start one Git process for each go.mod.
func TestJourneyFetchAndLockShareOneDiscoveryBatch(t *testing.T) {
	j := newJourney(t)
	j.write(".gate.toml", "include_go = true\n")
	version := goToolchain(t)
	trace := filepath.Join(j.tmp, "git-discovery-trace.json")
	for _, count := range []int{2, 8} {
		for i := 0; i < count; i++ {
			dir := string(rune('a' + i))
			j.write(dir+"/go.mod", "module example.org/"+dir+"\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
			j.write(dir+"/example_test.go", "package example\nimport \"testing\"\nfunc TestExample(t *testing.T) {}\n")
		}
		commit := j.commit("modules for discovery trace")
		for _, route := range []string{"fetch", "lock"} {
			_ = os.Remove(trace)
			j.env["GIT_TRACE2_EVENT"] = trace
			args := []string{route, "--workspace", "a"}
			if route == "fetch" {
				args = append(args, "--commit", commit)
			}
			doc := j.ask(0, args...)
			delete(j.env, "GIT_TRACE2_EVENT")
			events := readText(t, trace)
			batches := strings.Count(events, `"cat-file","--batch"]`)
			if batches != 1 || doc["status"] != "pass" {
				t.Errorf("%s with %d modules: want one owned Git batch and a pass, got %d batches, %v", route, count, batches, doc["status"])
			}
		}
	}
}

// An admitted build already resolved the requested tree for preflight.
// A second set of discoveries grows with the repository on every build.
func TestJourneyBuildResolvesThePlanOnce(t *testing.T) {
	j := newJourney(t)
	j.write(".gate.toml", "include_go = true\n")
	j.write("app/go.mod", "module example.org/app\n\ngo "+strings.TrimPrefix(goToolchain(t), "go")+"\n")
	j.write("app/example_test.go", "package app\nimport \"testing\"\nfunc TestActual(t *testing.T) {}\n")
	commit := j.commit("build a real module from its tracked plan")
	j.ask(0, "preflight", "--workspace", "app", "--commit", commit)
	for _, label := range []string{"first", "repeat"} {
		trace := filepath.Join(j.tmp, "git-"+label+".json")
		j.env["GIT_TRACE2_EVENT"] = trace
		doc := j.ask(0, "build", "--workspace", "app", "--commit", commit)
		delete(j.env, "GIT_TRACE2_EVENT")
		count := strings.Count(readText(t, trace), `"cat-file","--batch"]`)
		if count != 1 || doc["status"] != "pass" {
			t.Errorf("%s: resolved %d batches with status %v, want one batch and a pass", label, count, doc["status"])
		}
	}
}
