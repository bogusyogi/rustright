package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stagedConsumerFixture struct {
	run         func() M
	putProducer func(string)
	runLog      string
	scratch     string
	switchFile  string
	goTrace     string
	wrongGoCWD  string
}

func newStagedConsumerFixture(t *testing.T, setupCommand ...string) stagedConsumerFixture {
	t.Helper()
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GATE_DISK_FLOOR_MB", "0")
	previous := held
	held = nil
	t.Cleanup(func() {
		if held != nil {
			held.leave()
		}
		held = previous
	})
	r := newRepo(t)
	r.write(".gitignore", "/consumer/prep-stamp\n") // ordinary untracked paths are deliberately treated as checkout changes
	r.write("producer/input", "producer checkout")
	r.write("consumer/input", "consumer checkout")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, Workspaces: []Workspace{
		{ID: "producer", Dir: "producer", Kind: "node", TimeoutS: 30, Reads: []string{"producer/input"}, Build: []Step{{Cmd: "echo producer", Outputs: []string{"payload"}}}},
		{ID: "consumer", Dir: "consumer", Kind: "go", TimeoutS: 30, Toolchain: "go1.27.5", Reads: []string{"consumer/input"},
			Inputs: []WorkspaceInput{{Workspace: "producer", Output: "payload"}}, Build: []Step{{Cmd: "gate-staged-consumer"}}},
	}, Checks: []Check{{ID: "check", Cmd: "echo preflight", Kind: "node", Dir: ".", Reads: []string{"consumer/input"}}}}
	if len(setupCommand) != 0 {
		cfg.Workspaces[1].Setup = []Step{{Cmd: setupCommand[0], Reads: []string{"consumer/input"}, Outputs: []string{"prep-stamp"}}}
		if strings.HasSuffix(setupCommand[0], " standalone") {
			cfg.Workspaces[1].Inputs = nil
		} else if strings.HasSuffix(setupCommand[0], " late") {
			cfg.Workspaces[1].B = []Step{{Cmd: "go fixture-staged-arm cargo clippy"}} // only the test-binary Go stand-in runs
		}
	}
	toolBin, swaps := t.TempDir(), t.TempDir()
	runLog, switchFile := filepath.Join(swaps, "consumer.log"), filepath.Join(swaps, "switch")
	toolSettings := filepath.Join(swaps, "go-settings.json")
	goTrace, wrongGoCWD := filepath.Join(swaps, "go-trace"), filepath.Join(swaps, "wrong-go-cwd")
	t.Setenv("FINDER_STAGED_NATIVE", toolSettings)
	cfg.Env = []string{"FINDER_STAGED_NATIVE"}
	plans, err := workspacePlan(r.dir, sha, cfg, &cfg.Workspaces[0], "build", false)
	if err != nil || len(plans) != 1 {
		t.Fatalf("producer plan: %v, %v", plans, err)
	}
	producer := plans[0]
	current, currentSeal := p("artifacts", producer.Key, "payload"), sumsFile(producer.Key)
	next, nextSeal := filepath.Join(swaps, "next"), filepath.Join(swaps, "next-seal")
	if err := writeJSON(toolSettings, M{"switch": switchFile, "next": next, "next_seal": nextSeal, "current": current, "current_seal": currentSeal, "trace": goTrace, "wrong_cwd": wrongGoCWD}); err != nil {
		t.Fatal(err)
	}
	slowTool(t, "go") // Native fixture binary, not a Windows batch file passed to exec.Command.
	if len(cfg.Workspaces[1].Inputs) == 0 {
		output := "echo standalone >> " + string(rune(34)) + runLog + string(rune(34))
		writeFakeTool(t, toolBin, "gate-staged-consumer", output+"\n", output+"\r\n")
	} else {
		writeFakeTool(t, toolBin, "gate-staged-consumer", "cat .gate-inputs/producer/payload >> \""+runLog+"\"\n",
			"type .gate-inputs\\producer\\payload >>\""+runLog+"\"\r\n")
	}
	t.Setenv("PATH", toolBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	target := t.TempDir()
	putProducer := func(bytes string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(target, "payload"), []byte(bytes), 0o644); err != nil {
			t.Fatal(err)
		}
		if why := copyOutputs(target, producer); why != "" || !outputsStored(producer.Key, producer.Outputs) {
			t.Fatalf("producer publication: %q", why)
		}
	}
	putProducer("new-generation\n")
	for dst, src := range map[string]string{next: current, nextSeal: currentSeal} {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	putProducer("old-generation\n")
	cachePut(producer.Key, "build", "producer", sha, "producer-fixture", 0, "")
	checks, err := planChecks(r.dir, sha, cfg, []string{"consumer"}, false)
	if err != nil || len(checks) != 1 {
		t.Fatalf("preflight fixture: %v, %v", checks, err)
	}
	cachePut(checks[0].key, "check", "check", sha, "", 0, "")
	cfg.workspaceContext(&cfg.Workspaces[1]) // finish tool identity before the runtime Go readiness call
	run := func() M {
		job := M{"repo": r.dir, "commit": sha, "workspace": "consumer", "to": "build", "id": "consumer-fixture",
			"steps_digest": cfg.digest(), "list": stepList(func() (*Config, string, error) { return cfg, "fixture", nil })}
		return execute(job, t.TempDir(), func() {})
	}
	return stagedConsumerFixture{run, putProducer, runLog, filepath.Join(r.dir, "consumer", ".gate-inputs"), switchFile, goTrace, wrongGoCWD}
}

func TestActiveConsumerStagesEachAdmittedProducerGeneration(t *testing.T) {
	f := newStagedConsumerFixture(t)
	for _, generation := range []string{"old-generation", "new-generation"} {
		if generation != "old-generation" {
			f.putProducer(generation + "\n")
		}
		result := f.run()
		if result["status"] != "pass" || !strings.HasSuffix(strings.TrimSpace(readText(f.runLog)), generation) {
			t.Fatalf("active consumer did not stage %s: %v; log %q", generation, result, readText(f.runLog))
		}
	}
}

// stagedNativeGo is the native go stand-in used by this fixture on all three systems.
func stagedNativeGo(settings string) int {
	if os.Args[1] == "fixture-staged-arm" {
		if os.WriteFile("prep-stamp", []byte("lint-invalidated"), 0o644) != nil {
			return 2
		}
		return 0
	}
	if os.Args[1] == "fixture-staged-setup" {
		repeated := len(os.Args) > 2 && os.Args[2] == "late" && readText("prep-stamp") == "lint-invalidated"
		if repeated || len(os.Args) > 2 && os.Args[2] == "rewrite" {
			input := filepath.Join(".gate-inputs", "producer", "payload")
			if os.Chmod(input, 0o644) != nil || os.WriteFile(input, []byte("setup-replacement\n"), 0o644) != nil || os.Chmod(input, 0o555) != nil {
				return 2
			}
		}
		if os.WriteFile("prep-stamp", []byte(either(repeated, "setup-repeated", "setup-completed")), 0o644) != nil {
			return 2
		}
		return 0
	}
	data := readJSON(settings)
	if len(os.Args) == 3 && os.Args[1] == "env" && os.Args[2] == "GOVERSION" {
		cwd, err := os.Getwd()
		if err != nil {
			return 2
		}
		inWorkspace := filepath.Base(cwd) == "consumer"
		appendLine(str(data, "trace"), either(inWorkspace, "workspace", "selection"))
		if inWorkspace && exists(str(data, "wrong_cwd")) {
			fmt.Println("go1.0.1")
			return 0
		}
	}
	switchFile := str(data, "switch")
	if exists(switchFile) {
		for dst, src := range map[string]string{"current": "next", "current_seal": "next_seal"} {
			bytes, err := os.ReadFile(str(data, src))
			if err != nil || writeBytes(str(data, dst), bytes) != nil {
				return 2
			}
		}
		if err := os.Remove(switchFile); err != nil {
			return 2
		}
	}
	if os.Args[1] == "version" {
		fmt.Println("go version go1.27.5 fixture")
	} else {
		fmt.Println("go1.27.5")
		if len(os.Args) > 3 && os.Args[3] == "GOROOT" {
			fmt.Println(filepath.Dir(os.Args[0]))
		}
	}
	return 0
}
