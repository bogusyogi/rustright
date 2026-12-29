package main

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestCargoDeclarationsIncludesAliasesTargetsAndWorkspace(t *testing.T) {
	text := `[workspace.dependencies]
shared = { package = "rightkit-shell", version = "=0.9.8", features = ["ui"] }
[dependencies]
shared = { workspace = true }
plain = { package = "rightkit-fs", version = "=0.4.1" }
other = "1.0"
[build-dependencies.rightkit-codegen]
version = "=0.3.0"
optional = true
[target.'cfg(windows)'.dev-dependencies]
"rightkit-overlay-win" = "=0.1.9"
`
	got := cargoDeclarations("app/Cargo.toml", text)
	want := []pin{
		{lock: "app/Cargo.toml", kind: "crate", name: "rightkit-shell", version: "0.9.8", direct: true},
		{lock: "app/Cargo.toml", kind: "crate", name: "rightkit-fs", version: "0.4.1", direct: true},
		{lock: "app/Cargo.toml", kind: "crate", name: "rightkit-codegen", version: "0.3.0", direct: true},
		{lock: "app/Cargo.toml", kind: "crate", name: "rightkit-overlay-win", version: "0.1.9", direct: true},
	}
	sort.Slice(got, func(i, j int) bool { return got[i].name < got[j].name })
	sort.Slice(want, func(i, j int) bool { return want[i].name < want[j].name })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("declarations = %#v, want %#v", got, want)
	}
}

func TestRefreshCargoDeclarationsPreservesFormatting(t *testing.T) {
	text := strings.ReplaceAll(`# rightkit-shell = "=0.1.0" is only an example
[workspace.dependencies]
shared = { package = "rightkit-shell", version = "=0.9.8", features = ["ui"] } # retain
[dependencies]
shared = { workspace = true }
plain = { package = 'rightkit-fs', version = '=0.4.1', optional = true }
other = "1.0"
[build-dependencies.rightkit-codegen]
version  = "=0.3.0" # retain
features = ["fast"]
[target.'cfg(windows)'.dev-dependencies]
"rightkit-overlay-win" = "=0.1.9"
`, "\n", "\r\n")
	want := strings.NewReplacer("=0.9.8", "=0.9.9", "=0.4.1", "=0.4.2", "=0.3.0", "=0.3.1", "=0.1.9", "=0.1.10").Replace(text)
	got, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{
		"rightkit-shell": "0.9.9", "rightkit-fs": "0.4.2", "rightkit-codegen": "0.3.1", "rightkit-overlay-win": "0.1.10",
	})
	if err != nil || got != want {
		t.Fatalf("refresh error = %v\ngot  %q\nwant %q", err, got, want)
	}
}

func TestRefreshCargoDeclarationsRejectsOverridesAndInvalidInput(t *testing.T) {
	for _, text := range []string{
		"[dependencies]\nrightkit-shell = { path = \"../local\", version = \"=0.9.8\" }\n",
		"[dependencies]\nrightkit-shell = { git = \"https://example.com/repo\", version = \"=0.9.8\" }\n",
		"[dependencies]\nrightkit-shell = { version = \"=0.9.8\"\n",
	} {
		got, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{"rightkit-shell": "0.9.9"})
		if err == nil || got != text {
			t.Errorf("expected unchanged input and error for %q, got %q, %v", text, got, err)
		}
	}
}

func TestCargoDeclarationsMarksLocalOverridesUnverified(t *testing.T) {
	got := cargoDeclarations("Cargo.toml", "[dependencies]\nrightkit-shell = { path = \"../local\", version = \"=0.9.8\" }\n")
	if len(got) != 1 || got[0].name != "rightkit-shell" || got[0].source == "" {
		t.Fatalf("expected unverified local override, got %#v", got)
	}
}

func TestRefreshCargoDeclarationsRejectsInvalidLatest(t *testing.T) {
	text := "[dependencies]\nrightkit-shell = \"=0.9.8\"\n"
	got, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{"rightkit-shell": "0.9.9\nmalicious = true"})
	if err == nil || got != text {
		t.Fatalf("expected unchanged input and error, got %q, %v", got, err)
	}
}

func TestCargoDeclarationsRecognizesPublishedRightKitTags(t *testing.T) {
	for _, url := range []string{
		"https://github.com/bogusyogi/rightkit",
		"https://github.com/Orthic-Labs/rightkit.git",
	} {
		text := "[dependencies]\nmesh = { package = \"rightkit-mesh-ffi\", git = \"" + url + "\", tag = \"0.14.1\" }\n"
		got := cargoDeclarations("phone/Cargo.toml", text)
		canonical, _ := swiftSource(url)
		want := []pin{{lock: "phone/Cargo.toml", kind: "cargo-tag", name: "rightkit-mesh-ffi", version: "0.14.1", source: canonical, direct: true}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, want %#v", url, got, want)
		}
	}
}

func TestRefreshCargoDeclarationsUpdatesOnlyPublishedRightKitTag(t *testing.T) {
	text := "# tag = \"0.14.1\"\r\n[dependencies]\r\nmesh = { package = 'rightkit-mesh-ffi', git = 'https://github.com/bogusyogi/rightkit', tag = '0.14.1', features = [\"ios\"] } # keep\r\nother = \"=0.14.1\"\r\n"
	want := strings.Replace(text, "tag = '0.14.1'", "tag = '0.14.2'", 1)
	got, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{"rightkit-mesh-ffi": "0.14.2"})
	if err != nil || got != want {
		t.Fatalf("refresh error = %v\ngot  %q\nwant %q", err, got, want)
	}
}

func TestRefreshCargoDeclarationsRejectsUnverifiedGitReferences(t *testing.T) {
	for _, spec := range []string{
		`git = "https://github.com/bogusyogi/rightkit", rev = "0123456789abcdef"`,
		`git = "https://github.com/bogusyogi/rightkit", branch = "main"`,
		`git = "https://github.com/bogusyogi/rightkit", tag = "0.14.1", rev = "0123456789abcdef"`,
		`git = "https://github.com/other/rightkit", tag = "0.14.1"`,
		`git = "https://github.com/bogusyogi/rightkit", tag = "main"`,
	} {
		text := "[dependencies]\nrightkit-mesh-ffi = { " + spec + " }\n"
		got, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{"rightkit-mesh-ffi": "0.14.2"})
		if err == nil || got != text {
			t.Errorf("expected unchanged input and error for %s, got %q, %v", spec, got, err)
		}
	}
}

func TestPinGitPackagesIncludePatchesFromSameRightKitRelease(t *testing.T) {
	dep := " = { git = \"https://github.com/bogusyogi/rightkit\", tag = \"0.14.1\" }\n"
	text := "[dependencies]\nrightkit-mesh-ffi" + dep + "[patch.crates-io]\nnetwatch" + dep
	seen := cargoDeclarations("Cargo.toml", text)
	if len(seen) != 2 {
		t.Fatalf("missed git dependency %v", seen)
	}
	result, err := refreshCargoDeclarations("Cargo.toml", text, map[string]string{"rightkit-mesh-ffi": "0.16.0", "netwatch": "0.16.0"})
	if err != nil || result != strings.ReplaceAll(text, "0.14.1", "0.16.0") {
		t.Fatalf("split release: %v %s", err, result)
	}
	lock := "[[package]]\nname = \"netwatch\"\nversion = \"0.1.0\"\nsource = \"git+https://github.com/bogusyogi/rightkit?tag=0.14.1#" + strings.Repeat("3", 40) + "\"\n"
	if pins := lockedPins("Cargo.lock", lock); len(pins) != 1 || pins[0].kind != "cargo-tag" {
		t.Fatalf("missed patched tag: %v", pins)
	}
}
