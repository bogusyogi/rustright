package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRetainedTestsProbeCargoCompilerOverride(t *testing.T) {
	dir := t.TempDir()
	for name, output := range map[string]string{"rustc": "default-rust-libs", "compiler-override": "selected-rust-libs"} {
		script := "#!/bin/sh\nprintf '%s\\n' '" + output + "'\n"
		if runtime.GOOS == "windows" {
			name, script = name+".cmd", "@echo "+output+"\r\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := stepEnv(nil)
	for key := range env {
		if strings.EqualFold(key, "PATH") || strings.EqualFold(key, "RUSTC") {
			delete(env, key)
		}
	}
	env["PATH"] = dir
	const record = `{"reason":"compiler-artifact","manifest_path":"Cargo.toml","package_id":"sample 0.1.0 (path+file:///sample)","executable":"sample","target":{"kind":["test"],"name":"integration"},"profile":{"test":true}}`
	c, ok := parseCargoTest("cargo test --no-run")
	if !ok {
		t.Fatal("default Cargo test command did not parse")
	}
	for _, override := range []string{"", filepath.Join(dir, "compiler-override"+either(runtime.GOOS == "windows", ".cmd", ""))} {
		local := env.with("RUSTC", override)
		if why := keepTestExes(c, dir, dir, writeLog(t, record+"\n"+cargoFinishedFixture), local, func() float64 { return 5 }); why != "" {
			t.Fatal(why)
		}
		var sets map[string]testSet
		readJSONInto(testExesFile(dir), &sets)
		if got, want := sets[c.key()].LibDir, either(override == "", "default-rust-libs", "selected-rust-libs"); got != want {
			t.Errorf("compiler override=%q: retained libdir=%q want %q", override, got, want)
		}
	}
	if err := os.Remove(testExesFile(dir)); err != nil {
		t.Fatal(err)
	}
	if why := keepTestExes(c, dir, dir, writeLog(t, record+"\n"+cargoFinishedFixture), env.with("RUSTC", filepath.Join(dir, "missing-compiler")), func() float64 { return 5 }); !strings.Contains(why, "selected RUSTC") {
		t.Errorf("missing selected compiler fell back rather than preserving unavailable evidence: %q", why)
	}
	if _, err := os.Stat(testExesFile(dir)); !os.IsNotExist(err) {
		t.Errorf("missing selected compiler wrote proof: %v", err)
	}
}
