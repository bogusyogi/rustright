package discover

import (
	"slices"
	"strings"
	"testing"
)

// TestP228 proves a journey that names a misspelt platform is refused by name, and a journey that names macos is built (control).
func TestP228(t *testing.T) {
	plan := func(platform string) (string, error) {
		files := kv(
			"Cargo.toml", "[workspace]\nmembers = [\"core\"]\n",
			"Cargo.lock", "\n",
			"core/Cargo.toml", named("app_core"),
			"core/src/lib.rs", "\n",
			"journeys.toml", "[[adapter]]\nname = \"release\"\nbuild = [\"rustright\", \"cargo\", \"test\", \"--manifest-path\", \"core/Cargo.toml\", \"--no-run\"]\n\n"+
				"[[journey]]\nid = \"J-1\"\nplatforms = [\""+platform+"\"]\nadapter = \"release\"\nrelease_critical = true\n",
		)
		set := map[string]bool{}
		for name := range files {
			set[name] = true
		}
		out, _, _, err := Discover(set, func(rel string) string { return files[rel] })
		return out, err
	}
	out, err := plan("macos")
	if err != nil || !strings.Contains(out, "journeys-build") {
		t.Fatalf("setup: a journey on macos is not built: %v", err)
	}
	if _, err := plan("mac"); err == nil || !strings.Contains(err.Error(), "mac") {
		t.Fatalf("a journey that names the platform mac was let through: %v", err)
	}
}

// TestP229 proves a frontend whose build script names the gate runs its package's prebuild hook before vite, and a frontend with no
// prebuild runs vite alone (TestTauriSkipsGateWrapperBuildScript pins that).
func TestP229(t *testing.T) {
	doc, _, found := run(t, kv(
		"apps/desk/src-tauri/Cargo.toml", pkg,
		"apps/desk/src-tauri/Cargo.lock", "\n",
		"apps/desk/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`,
		"apps/desk/package.json", `{"scripts":{"build":"gate build . --workspace desk","prebuild":"node codegen.js"}}`,
		"apps/desk/pnpm-lock.yaml", "lockfileVersion: '9.0'\n",
		"apps/desk/index.html", "<!doctype html>\n",
		"apps/desk/src/main.ts", "export {};\n",
		"apps/desk/codegen.js", "\n"))
	if !found {
		t.Fatal("not found")
	}
	setup := workspace(t, doc, "apps-desk")["setup"].([]any)
	cmd := setup[1].(map[string]any)["cmd"].(string)
	if cmd != "pnpm --dir .. run prebuild && pnpm --dir .. exec vite build" {
		t.Errorf("setup[1].cmd = %q: the declared prebuild hook must run before vite", cmd)
	}
}

// TestP076Key proves allow_vendor is a key the .gate.toml reader accepts, a list of folders, and refuses a plain string.
func TestP076Key(t *testing.T) {
	conf, err := parseGateConfig("allow_vendor = [\"vendor\"]\n")
	if err != nil || !slices.Equal(conf.allowVendor, []string{"vendor"}) {
		t.Fatalf("allow_vendor = [vendor]: %v, %v", conf, err)
	}
	if _, err := parseGateConfig("allow_vendor = \"vendor\"\n"); err == nil || !strings.Contains(err.Error(), "allow_vendor") {
		t.Fatalf("allow_vendor as a string was accepted: %v", err)
	}
}
