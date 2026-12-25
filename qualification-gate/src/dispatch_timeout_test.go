package main

import "testing"

func TestCIPolicyNativeTimeoutBounds(t *testing.T) {
	for _, tc := range []struct {
		name, jobs string
		pass       bool
	}{
		{"one minute", "jobs:\n  build:\n    timeout-minutes: 1\n", true},
		{"one hour with comment", "jobs : # comment\n  'build' : # comment\n    \"timeout-minutes\" : 60 # notes\n", true},
		{"actual RightKit bound", "jobs:\n  build:\n    timeout-minutes: ${{ needs.plan.outputs.gate_start == 'true' && 41 || 60 }}\n", true},
		{"actual RightKit hygiene bound", "jobs:\n  build:\n    timeout-minutes: ${{ needs.plan.outputs.gate_start == 'true' && 9 || 45 }}\n", true},
		{"second branch exceeds maximum", "jobs:\n  build:\n    timeout-minutes: ${{ needs.plan.outputs.gate_start == 'true' && 41 || 61 }}\n", false},
		{"first branch exceeds maximum", "jobs:\n  build:\n    timeout-minutes: ${{ needs.plan.outputs.gate_start == 'true' && 61 || 30 }}\n", false},
		{"zero", "jobs:\n  build:\n    timeout-minutes: 0\n", false},
		{"quoted number", "jobs:\n  build:\n    timeout-minutes: '5'\n", false},
		{"flow mapping", "jobs: {build: {timeout-minutes: 60}}\n", false},
		{"mixed job shape", "jobs:\n  build:\n    timeout-minutes: 60\n  another: {runs-on: ubuntu-latest}\n", false},
		{"nested limit only", "jobs:\n  build:\n    steps:\n      - timeout-minutes: 60\n", false},
		{"duplicate limit", "jobs:\n  build:\n    timeout-minutes: 60\n    \"timeout-minutes\": 61\n", false},
		{"reusable local caller", "jobs:\n  caller:\n    uses: ./.github/workflows/build.yml\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if reason := ciPolicy(tc.jobs, func(path string) (string, bool) {
				if path != ".github/workflows/build.yml" {
					t.Fatalf("unexpected reusable workflow %q", path)
				}
				return "on:\n  workflow_call:\njobs:\n  native:\n    timeout-minutes: 60\n", true
			}, map[string]string{}); (reason == "") != tc.pass {
				t.Fatalf("ciPolicy pass = %v, want %v; reason %q", reason == "", tc.pass, reason)
			}
		})
	}
}
