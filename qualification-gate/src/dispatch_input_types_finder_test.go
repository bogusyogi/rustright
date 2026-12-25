package main

import "testing"

// A call's inputs are not valid just because the names match. GitHub requires
// a supported type in the callee and checks the caller's value against it.
func TestCIAdmissionChecksLocalReusableInputTypes(t *testing.T) {
	const target = ".github/workflows/build.yml"
	for _, tc := range []struct {
		name, declaration, value string
		pass                     bool
	}{
		{"string_literal", "        type: string\n", "qualification", true},
		{"quoted_boolean_is_string", "        type: string\n", "'false'", true},
		{"number_literal", "        type: number\n", "12.5", true},
		{"boolean_literal", "        type: boolean\n", "false", true},
		{"expression_type_is_resolved_by_github", "        type: boolean\n", "${{ github.event_name == 'workflow_dispatch' }}", true},
		{"boolean_not_string", "        type: string\n", "false", false},
		{"number_not_boolean", "        type: boolean\n", "12", false},
		{"quoted_number_not_number", "        type: number\n", "'12'", false},
		{"missing_declaration", "", "qualification", false},
		{"unsupported_declaration", "        type: choice\n", "qualification", false},
		{"duplicate_declaration", "        type: string\n        type: string\n", "qualification", false},
		{"null_is_not_a_string", "        type: string\n", "~", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := "on:\n  workflow_dispatch:\njobs:\n  caller:\n    uses: ./" + target + "\n    with:\n      flavor: " + tc.value + "\n"
			child := "on:\n  workflow_call:\n    inputs:\n      flavor:\n        required: true\n" + tc.declaration +
				"jobs:\n  native:\n    runs-on: ubuntu-latest\n    timeout-minutes: 60\n    steps:\n      - run: echo fixture\n"
			reason := ciPolicy(caller, func(path string) (string, bool) { return child, path == target }, map[string]string{})
			if (reason == "") != tc.pass {
				t.Fatalf("ciPolicy pass = %v, want %v; reason %q", reason == "", tc.pass, reason)
			}
		})
	}
}
