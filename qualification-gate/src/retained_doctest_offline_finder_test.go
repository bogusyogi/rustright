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
			if err := os.WriteFile(buildLog, []byte(message+"\n"), 0o644); err != nil {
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
