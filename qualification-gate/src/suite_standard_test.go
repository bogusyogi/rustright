package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func suiteStandardFixture(t *testing.T, journey, build string, extra map[string]string) []string {
	t.Helper()
	content := map[string]string{
		"journeys.toml":               "version = 1\napp = \"sample\"\n" + journey,
		"qa/go/go.mod":                "module sample/qa\ngo 1.27.5\n",
		"qa/go/journeys/flow_test.go": "package journeys\nimport \"testing\"\nfunc TestOne(t *testing.T) {}\n",
	}
	for name, text := range extra {
		content[name] = text
	}
	files := map[string]bool{}
	for name := range content {
		files[name] = true
	}
	var plan any
	if err := json.Unmarshal([]byte(build), &plan); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"workspaces": []any{plan}})
	if err != nil {
		t.Fatal(err)
	}
	broken, err := standardRulesOnPlan(".", files, func(name string) string { return content[name] }, ".gate.toml", string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return broken
}

func TestSuiteStandardRejectsUnrunnableOrAmbiguousJourneys(t *testing.T) {
	const good = "[[journey]]\nid = \"J-1\"\ntitle = \"Open\"\nplatforms = [\"macos\"]\nsurface = \"dev\"\ngo = { output = \"qa-go/flow\", dir = \"qa/go/journeys\", test = \"TestOne\" }\n"
	const build = `{"id":"qa-go","kind":"go","dir":"qa/go","build":[{"cmd":"go test -c -buildvcs=false -o \"$GATE_TARGET_DIR/flow\" ./journeys","systems":["macos"],"outputs":["flow"]}]}`
	if got := suiteStandardFixture(t, good, build, nil); strings.Contains(strings.Join(got, "\n"), "Q1 ") {
		t.Fatalf("valid journey refused: %v", got)
	}
	for _, tc := range []struct {
		name, journey, build string
		extra                map[string]string
	}{
		{"stale test", strings.Replace(good, "TestOne", "TestMissing", 1), build, nil},
		{"unsupported host", strings.Replace(good, "macos", "plan9", 1), build, nil},
		{"missing output", good, strings.Replace(build, `"outputs":["flow"]`, `"outputs":[]`, 1), nil},
		{"ambiguous default", good + strings.Replace(good, "J-1", "J-2", 1), build, nil},
		{"legacy pin", good, build, map[string]string{"Cargo.toml": "[package]\nname = \"sample\"\nversion = \"0.1.0\"\n[dependencies]\nrightkit-qa = \"=0.12.0\"\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := suiteStandardFixture(t, tc.journey, tc.build, tc.extra)
			if !strings.Contains(strings.Join(got, "\n"), "Q1 ") {
				t.Fatalf("unsafe journey accepted: %v", got)
			}
		})
	}
}

func TestSuiteLegacyPinsIncludeAliasesAndTargets(t *testing.T) {
	const manifest = `[target.'cfg(windows)'.dev-dependencies]
old = { package = "rightkit-qa", version = "=0.12.0" }
[features]
qa-native = []
`
	pins := suiteLegacyPins(map[string]bool{"Cargo.toml": true}, func(string) string { return manifest })
	if len(pins) != 2 {
		t.Fatalf("expected dependency and feature, got %v", pins)
	}
}

func TestSuiteRetirementSurvivesManifestRemoval(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"control alias": {"Cargo.toml": "[dependencies]\nold = { package = \"rightkit-control\", version = \"1\" }\n"},
		"control lock":  {"Cargo.lock": "[[package]]\nname = \"rightkit-control\"\nversion = \"1.0.0\"\n"},
		"template control": {
			"crates/rightkit-control/Cargo.toml": "",
			"crates/rightkit-qa-host/Cargo.toml": "",
			"desktop-app-template/Cargo.toml":    "[dependencies]\nrightkit-control = \"1\"\n",
		},
		"npm alias":  {"package.json": `{"devDependencies":{"old":"npm:@rightkit/qa@1.0.0"}}`},
		"shell":      {"scripts/qa.sh": "rightkit-qa run"},
		"powershell": {"scripts/qa.ps1": "rightkit-qa run"},
		"module":     {"scripts/qa.mjs": "import 'go-door.mjs'"},
	} {
		t.Run(name, func(t *testing.T) {
			paths := map[string]bool{}
			for path := range files {
				paths[path] = true
			}
			count := 0
			suiteRetired(paths, func(path string) string { return files[path] }, func(string, string, ...any) { count++ })
			if count == 0 {
				t.Fatal("restored route accepted without a journey manifest")
			}
		})
	}
}

func TestSuiteBuildMustProduceTheSelectedPackage(t *testing.T) {
	if suiteBuilds(`go test -c -o "$GATE_TARGET_DIR/flow" ./other`, []string{"flow"}, "flow", "journeys", "macos") {
		t.Fatal("a different package was accepted")
	}
	if suiteBuilds(`go test -c -o "$GATE_TARGET_DIR/flow" ./journeys; echo pass`, []string{"flow"}, "flow", "journeys", "macos") {
		t.Fatal("a shell fallback was accepted")
	}
	if !suiteBuilds(`go test -c -o "%GATE_TARGET_DIR%\flow.exe" ./journeys`, []string{"flow.exe"}, "flow", "journeys", "windows") {
		t.Fatal("the Windows executable was refused")
	}
}

func TestSuiteUnreadableJourneyManifestIsRefused(t *testing.T) {
	const build = `{"id":"qa-go","kind":"go","dir":"qa/go","build":[]}`
	got := suiteStandardFixture(t, "[[journey]\nid = \"open\"\n", build, nil)
	if !strings.Contains(strings.Join(got, "\n"), "journeys.toml cannot be read") {
		t.Fatalf("unreadable journey manifest accepted: %v", got)
	}
}
