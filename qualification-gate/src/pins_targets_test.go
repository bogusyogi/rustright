package main

import (
	"path/filepath"
	"testing"
)

// Stream declares tests by name. Cargo checks the inferred paths at fetch,
// after a dry run of the lock resolution has already succeeded.
func TestPinFetchIncludesImplicitCargoTargets(t *testing.T) {
	if realTool("cargo") == "" {
		t.Skip("Cargo not installed")
	}
	r := refreshConsumer(t)
	r.write("desktop/Cargo.toml", `[package]
name = "desktop"
version = "1.0.0"
edition = "2021"
[[bin]]
name = "tool"
[[test]]
name = "service_page"
[[test]]
name = "window_buttons"
[[example]]
name = "client"
[[bench]]
name = "startup"
`)
	r.write("desktop/Cargo.lock", "version = 4\n\n[[package]]\nname = \"desktop\"\nversion = \"1.0.0\"\n")
	targets := []string{"src/lib.rs", "src/bin/tool.rs", "tests/service_page.rs", "tests/window_buttons/main.rs", "examples/client.rs", "benches/startup.rs"}
	for _, file := range targets {
		r.write("desktop/"+file, "compile_error!(\"a refresh must not compile targets\");\n")
	}
	r.write("desktop/src/other.rs", "unrelated source")
	files, _, err := commitFiles(r.dir, r.commit())
	if err != nil {
		t.Fatal(err)
	}
	plan := pinPlan{
		run:      &stageRun{repo: r.dir, cfg: &Config{}, rkey: "desktop"},
		deadline: now() + 60, files: files, before: map[string]string{}, after: map[string]string{},
		locks: map[string]bool{"desktop/Cargo.lock": true},
	}
	if err := plan.resolve(true); err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		file := "desktop/" + target
		if plan.before[file] == "" || readText(filepath.Join(r.dir, file)) != plan.before[file] {
			t.Errorf("target omitted or changed: %s", file)
		}
	}
	if _, staged := plan.before["desktop/src/other.rs"]; staged {
		t.Error("copied unrelated source into lock resolution")
	}
}
