package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSuiteNestedManifestPlans(t *testing.T) {
	const journey = `version = 1
app = "sample"
[[journey]]
id = "J-001"
platforms = ["macos"]
go = { output = "qa-go/flow", dir = "qa/go/engine", test = "TestEngine" }
`
	const source = "package engine\nimport \"testing\"\nfunc TestEngine(t *testing.T) {}\n"
	const config = `include_go = false
[workspace.qa-go]
dir = "qa/go"
kind = "go"
toolchain = "go1.27.5"
build = [{ systems = ["macos"], cmd = 'go test -c -buildvcs=false -o "$GATE_TARGET_DIR/flow" ./engine', outputs = ["flow{exe}"] }]
`
	var root stdSteps
	if err := json.Unmarshal([]byte(`{"workspaces":[{"id":"qa-go","kind":"go","dir":"app/qa/go","build":[{"cmd":"go test -c -buildvcs=false -o \"$GATE_TARGET_DIR/flow\" ./engine","systems":["macos"],"outputs":["flow"]}]}]}`), &root); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, config, manifest, source string
		valid                          bool
	}{
		{"root plan", "", journey, source, true},
		{"local plan", config, journey, source, true},
		{"bad local plan", "[workspace.broken\n", journey, source, false},
		{"missing test", config, journey, strings.ReplaceAll(source, "TestEngine", "TestOther"), false},
		{"traversal", config, strings.ReplaceAll(journey, "qa/go/engine", "../qa/go/engine"), source, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := map[string]string{"app/journeys.toml": tc.manifest, "app/qa/go/go.mod": "module example.org/qa\n\ngo 1.24\n\ntoolchain go1.27.5\n", "app/qa/go/engine/engine_test.go": tc.source}
			if tc.config != "" {
				content["app/.gate.toml"] = tc.config
			}
			files := map[string]bool{}
			for name := range content {
				files[name] = true
			}
			var issues []string
			suiteStandard(files, func(name string) string { return content[name] }, root, func(rule, format string, args ...any) {
				issues = append(issues, rule)
			})
			if got := !slicesContainsQ1(issues); got != tc.valid {
				t.Fatalf("valid = %v, want %v; issues %v", got, tc.valid, issues)
			}
		})
	}
}

func slicesContainsQ1(issues []string) bool {
	for _, issue := range issues {
		if issue == "Q1" {
			return true
		}
	}
	return false
}
