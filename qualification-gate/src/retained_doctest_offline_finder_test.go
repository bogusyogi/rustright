package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRetainedDoctestKeepsNetworkConstraint(t *testing.T) {
	for _, flag := range []string{"", "--offline", "--frozen", "-- --offline"} {
		t.Run("flag="+flag, func(t *testing.T) {
			dir := t.TempDir()
			name, script := "cargo", "#!/bin/sh\nprintf '%s\\n' \"$@\" > cargo.argv\n"
			if runtime.GOOS == "windows" {
				name, script = "cargo.cmd", "@echo %* > cargo.argv\r\n"
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			env := stepEnv(nil)
			for k := range env {
				if strings.EqualFold(k, "PATH") {
					delete(env, k)
				}
			}
			env["PATH"] = dir
			c, ok := parseCargoTest(strings.TrimSpace("cargo test --no-run " + flag))
			if !ok {
				t.Fatal("producer did not parse")
			}
			buildLog := filepath.Join(dir, "build.log")
			const message = `{"reason":"compiler-artifact","profile":{"test":true},"target":{"name":"sample","kind":["lib"],"doctest":true},"executable":"sample","package_id":"sample 0.1.0 (path+file:///fixture)"}`
			if err := os.WriteFile(buildLog, []byte(message+"\n"+cargoFinishedFixture), 0o644); err != nil {
				t.Fatal(err)
			}
			if why := keepTestExes(c, dir, dir, buildLog, env, func() float64 { return 30 }); why != "" {
				t.Fatal(why)
			}
			argv, err := os.ReadFile(filepath.Join(dir, "cargo.argv"))
			if err != nil {
				t.Fatal(err)
			}
			has := func(words []string, flag string) bool {
				for _, arg := range words {
					if arg == flag {
						return true
					}
				}
				return false
			}
			words := strings.Fields(string(argv))
			if !has(words, "--doc") || !(has(words, "--locked") || has(words, "--frozen")) {
				t.Errorf("missing actual locked doctest invocation: %q", argv)
			}
			offline := flag == "--offline" || flag == "--frozen"
			if (has(words, "--offline") || has(words, "--frozen")) != offline {
				t.Errorf("network constraint %q lost or invented: argv=%q", flag, argv)
			}
			for _, consumerFlag := range []string{flag, "--frozen"} {
				cmd := strings.TrimSpace("cargo test --doc " + consumerFlag)
				want := consumerFlag == flag && flag != "-- --offline" || offline
				got, _, timedOut, handled := runTestExes(cmd, dir, dir, env, filepath.Join(dir, "doc.log"), 30)
				if (got == 0) != want || timedOut || !handled {
					t.Errorf("producer %q and consumer %q: verdict=%d, want pass=%t", flag, consumerFlag, got, want)
				}
			}
		})
	}
}
func TestRetainedDoctestCannotReuseLegacyFrozenVerdict(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := newRepo(t)
	repo.write("fixture", "retained tests")
	sha := repo.commit()
	const cmd = "cargo test --doc --frozen"
	ws := &Workspace{ID: "legacy-doc", Dir: ".", Reads: []string{"fixture"}, Tests: []Step{{Cmd: cmd}}}
	plan := func(runner bool) planStep {
		t.Helper()
		steps, err := workspacePlan(repo.dir, sha, &Config{}, ws, "test", runner)
		if err != nil || len(steps) != 1 {
			t.Fatalf("workspace plan: %+v, %v", steps, err)
		}
		return steps[0]
	}
	cold := plan(true)
	oldKey := cacheKey("test", ws.ID, cmd+"\x00current-retained-test-scope", cold.Inputs, cold.Extra)
	cachePut(oldKey, "test", ws.ID, sha, "legacy-frozen-doctests", 1, "")
	if !cacheGet(oldKey) {
		t.Fatal("legacy evidence fixture was not written")
	}
	for _, runner := range []bool{true, false} {
		if got := plan(runner); got.Hit || !got.Run {
			t.Errorf("runner=%t borrowed old proof without an offline invocation", runner)
		}
	}
	cachePut(cold.Key, "test", ws.ID, sha, "correct-frozen-doctests", 1, "")
	for _, runner := range []bool{true, false} {
		if got := plan(runner); !got.Hit || got.Run {
			t.Errorf("runner=%t did not reuse matching new evidence", runner)
		}
	}
}
