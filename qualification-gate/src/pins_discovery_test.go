package main

import (
	"reflect"
	"testing"
)

func TestPinDiscoveryUsesImporterOnlyDependencies(t *testing.T) {
	lock := `lockfileVersion: '9.0'
importers:
  .:
    dependencies:
      '@rightkit/local':
        specifier: workspace:*
        version: link:../local
      '@rightkit/theme':
        specifier: catalog:
        version: 0.4.1(react@19.0.0)
      alias:
        specifier: npm:@rightkit/aliased@0.2.1
        version: '@rightkit/aliased@0.2.1'
    devDependencies:
      '@rightkit/file':
        specifier: file:../file
        version: file:../file
packages:
  '@rightkit/theme@0.4.1':
    resolution: {integrity: sha512-example}
snapshots:
  '@rightkit/theme@0.4.1(react@19.0.0)': {}
`
	got := map[string]pin{}
	for _, p := range lockedPins("app/pnpm-lock.yaml", lock) {
		got[p.name] = p
	}
	want := map[string]pin{
		"@rightkit/local":   {lock: "app/pnpm-lock.yaml", kind: "npm", name: "@rightkit/local", version: "link:../local", direct: true, source: "link:../local"},
		"@rightkit/file":    {lock: "app/pnpm-lock.yaml", kind: "npm", name: "@rightkit/file", version: "file:../file", direct: true, source: "file:../file"},
		"@rightkit/theme":   {lock: "app/pnpm-lock.yaml", kind: "npm", name: "@rightkit/theme", version: "0.4.1", direct: true},
		"@rightkit/aliased": {lock: "app/pnpm-lock.yaml", kind: "npm", name: "@rightkit/aliased", version: "0.2.1", direct: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestPinDiscoveryKeepsNestedCargoSourcesDistinct(t *testing.T) {
	lock := `version = 4
[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "rightkit-shell 0.9.9",
 "rightkit-shell 0.9.8",
]
[[package]]
name = "rightkit-shell"
version = "0.9.9"
source = "registry+https://github.com/rust-lang/crates.io-index"
[[package]]
name = "rightkit-shell"
version = "0.9.8"
source = "git+https://github.com/someone/rightkit#1234"
[[package]]
name = "rightkit-local-workspace"
version = "0.1.0"
`
	got := lockedPins("android/Cargo.lock", lock)
	want := []pin{
		{lock: "android/Cargo.lock", kind: "crate", name: "rightkit-shell", version: "0.9.9", direct: true},
		{lock: "android/Cargo.lock", kind: "crate", name: "rightkit-shell", version: "0.9.8", direct: true, source: "git+https://github.com/someone/rightkit#1234"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestPinDiscoveryChecksGoRequirementsReplacementsAndToolCommands(t *testing.T) {
	mod := `module example.com/app
require (
 github.com/bogusyogi/rightkit/qa/go v0.0.0-20261227061932-a41a08420852
 github.com/other/rightkit/qa/go v1.0.0 // indirect
)
replace github.com/bogusyogi/rightkit/qa/go => ../rightkit/qa/go
`
	got := lockedPins("qa/go/go.mod", mod)
	want := []pin{
		{lock: "qa/go/go.mod", kind: "go", name: "github.com/bogusyogi/rightkit/qa/go", version: "v0.0.0-20261227061932-a41a08420852", direct: true, source: "replace ../rightkit/qa/go"},
		{lock: "qa/go/go.mod", kind: "go", name: "github.com/other/rightkit/qa/go", version: "v1.0.0", source: "github.com/other/rightkit/qa/go"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	tools := `[[check]]
id = "swift"
cmd = "go run github.com/bogusyogi/rightkit/right-xcframework@01c9cb000e2770f49f3fa35e6606766b6076bf5e --check"
[[check]]
id = "stage"
cmd = "go run github.com/bogusyogi/rightkit/right-stage@v0.6.0"
`
	got = lockedPins(".gate.toml", tools)
	want = []pin{
		{lock: ".gate.toml", kind: "tool", name: "github.com/bogusyogi/rightkit/right-xcframework", version: "01c9cb000e2770f49f3fa35e6606766b6076bf5e", direct: true},
		{lock: ".gate.toml", kind: "tool", name: "github.com/bogusyogi/rightkit/right-stage", version: "v0.6.0", direct: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestPinDiscoveryDistinguishesSwiftOwnersAndDeclarations(t *testing.T) {
	resolved := `{"pins":[{"identity":"rightkit","location":"https://github.com/Orthic-Labs/rightkit.git","state":{"version":"0.13.2"}},{"identity":"rightkit","location":"https://github.com/other/rightkit","state":{"version":"9.9.9"}}]}`
	got := lockedPins("ios/Package.resolved", resolved)
	want := []pin{
		{lock: "ios/Package.resolved", kind: "swift", name: "rightkit", version: "0.13.2", direct: true, source: "https://github.com/Orthic-Labs/rightkit"},
		{lock: "ios/Package.resolved", kind: "swift", name: "rightkit", version: "9.9.9", direct: true, source: "https://github.com/other/rightkit"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	project := `packages:
  RightKitSwift:
    url: https://github.com/Orthic-Labs/rightkit
    exactVersion: "0.13.2"
targets:
  App:
    packages:
      Other:
        url: https://github.com/other/rightkit
        exactVersion: "9.9.9"
`
	got = lockedPins("ios/project.yml", project)
	want = []pin{{lock: "ios/project.yml", kind: "swift", name: "rightkit", version: "0.13.2", direct: true, source: "https://github.com/Orthic-Labs/rightkit"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestToolPinsReadActiveStepsWithBuildFlags(t *testing.T) {
	const tool = "github.com/bogusyogi/rightkit/right-stage"
	for _, verb := range []string{"run -trimpath", "install -mod=readonly", "run -tags desktop -trimpath"} {
		cmd := "go " + verb + " " + tool + "@v0.6.0"
		text := "# cmd = \"go run " + tool + "@v0.4.0\"\n[workspace.app]\n" +
			"package = [{ cmd = \"\"\"\n# go run " + tool + "@v0.2.0\n" + cmd + " -- macos\n\"\"\" }]\n" +
			"build = [\"echo go run " + tool + "@v0.1.0\"]\n"
		got := lockedPins(".gate.toml", text)
		want := []pin{{lock: ".gate.toml", kind: "tool", name: tool, version: "v0.6.0", direct: true}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("command %q: got %#v, want %#v", cmd, got, want)
		}
	}
}

func TestPinCommandsInSetupAndTests(t *testing.T) {
	const tool = "github.com/bogusyogi/rightkit/right-stage"
	for _, key := range []string{"setup", "b", "build", "tests", "package"} {
		text := "[workspace.app]\n" + key + " = [\"go run " + tool + "@v0.7.1\"]\n"
		got := lockedPins(".gate.toml", text)
		if len(got) != 1 || got[0].version != "v0.7.1" {
			t.Errorf("%s: %#v", key, got)
		}
	}
}
