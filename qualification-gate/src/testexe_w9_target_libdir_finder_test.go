package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRetainedTestsUseSelectedRustTargetLibraryDirectory(t *testing.T) {
	target := t.TempDir()
	name := "rustc"
	script := "#!/bin/sh\nprintf '%s\\n' \"$* $RUSTUP_TOOLCHAIN\"\n"
	if runtime.GOOS == "windows" {
		name, script = "rustc.cmd", "@echo %* %RUSTUP_TOOLCHAIN%\r\n"
	}
	if err := os.WriteFile(filepath.Join(target, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil)
	for k := range env {
		if strings.EqualFold(k, "PATH") {
			delete(env, k)
		}
	}
	env["PATH"] = target
	const triple = "aarch64-unknown-linux-gnu"
	const special = "synthetic-toolchain"
	for _, tc := range []struct{ args, target, toolchain string }{
		{"cargo test --no-run", "", ""},
		{"cargo test --no-run --target=" + triple, "", ""},
		{"cargo test --no-run", triple, ""},
		{"cargo test --no-run --target=" + triple, "other-target", special},
		{"cargo test --no-run --target=host-tuple", "", ""},
		{"cargo test --no-run", "host-tuple", ""},
		{"cargo test --no-run --target=host-tuple", "other-target", special},
	} {
		args := tc.args
		probe := env.with("CARGO_BUILD_TARGET", tc.target)
		if tc.toolchain != "" {
			args = either(runtime.GOOS == "windows", "set RUSTUP_TOOLCHAIN="+tc.toolchain+"&& ", "RUSTUP_TOOLCHAIN="+tc.toolchain+" ") + args
		}

		c, ok := parseCargoTest(args)
		if !ok {
			t.Fatalf("valid Cargo command was not parsed: %q", args)
		}
		message, err := json.Marshal(map[string]any{
			"reason": "compiler-artifact", "package_id": "abc 0.1.0",
			"manifest_path": filepath.Join(target, "Cargo.toml"), "executable": "sample",
			"target":  map[string]any{"name": "sample", "kind": []string{"test"}},
			"profile": map[string]bool{"test": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		if why := keepTestExes(c, target, target, writeLog(t, string(message)+"\n"+cargoFinishedFixture), probe, func() float64 { return 5 }); why != "" {
			t.Fatal(why)
		}
		sets := map[string]testSet{}
		if readJSONInto(testExesFile(target), &sets) == nil {
			t.Fatal("could not read retained executable metadata")
		}
		got := sets[c.key()].LibDir
		if !strings.Contains(got, "target-libdir") || strings.Contains(got, triple) != (tc.target == triple || strings.Contains(tc.args, "--target="+triple)) || strings.Contains(got, "other-target") || strings.Contains(got, "host-tuple") || strings.Contains(got, special) != (tc.toolchain != "") {
			t.Errorf("Rust library query for %q with inherited target %q: got %q", args, tc.target, got)
		}
	}
}
