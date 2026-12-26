package main

import "testing"

// A scalar quoting choice does not change the fixed two-space layout or job
// meaning. A reusable workflow still has to be read and validated.
func TestCIAdmissionReadsQuotedReusableJobKey(t *testing.T) {
	const target = ".github/workflows/build.yml"
	for _, form := range []struct{ name, line string }{
		{"bare", "uses: ./" + target},
		{"single_quoted_key", "'uses': ./" + target},
		{"double_quoted_key", `"uses": ./` + target},
		{"single_quoted_path", "uses: './" + target + "'"},
		{"double_quoted_path", `uses: "./` + target + `"`},
	} {
		t.Run(form.name, func(t *testing.T) {
			caller := "on:\n  workflow_dispatch:\njobs:\n  caller:\n    " + form.line + "\n"
			for _, tc := range []struct {
				timeout string
				pass    bool
			}{{"60", true}, {"61", false}} {
				child := "on:\n  workflow_call:\njobs:\n  build:\n    runs-on: ubuntu-latest\n" +
					"    timeout-minutes: " + tc.timeout + "\n    steps:\n      - run: echo fixture\n"
				read := false
				why := ciPolicy(caller, func(path string) (string, bool) {
					read = read || path == target
					return child, path == target
				}, map[string]string{})
				if !read || (why == "") != tc.pass {
					t.Errorf("timeout %s: callee read = %v; reason %q; want admission = %v", tc.timeout, read, why, tc.pass)
				}
			}
		})
	}
}

// GitHub forbids native timeout-minutes on a reusable-workflow caller job.
// A bounded number is not proof that the caller is a native job.
func TestCIAdmissionRejectsMixedNativeAndReusableJob(t *testing.T) {
	const target = ".github/workflows/build.yml"
	const native = "    timeout-minutes: 60\n"
	const call = "    uses: ./" + target + "\n"
	const quotedCall = "    'uses': ./" + target + "\n"
	const steps = "    runs-on: ubuntu-latest\n    steps:\n      - run: echo fixture\n"
	for _, tc := range []struct {
		name, body string
		pass, read bool
	}{
		{"native", native + steps, true, false},
		{"native step uses", native + "    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n", true, false},
		{"unbounded native", steps, false, false},
		{"reusable", call, true, true},
		{"mixed", call + native, false, false},
		{"mixed quoted", native + quotedCall, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := false
			caller := "on:\n  workflow_dispatch:\njobs:\n  caller:\n" + tc.body
			child := "on:\n  workflow_call:\njobs:\n  build:\n" + native + steps
			why := ciPolicy(caller, func(path string) (string, bool) {
				read = read || path == target
				return child, path == target
			}, map[string]string{})
			if (why == "") != tc.pass || read != tc.read {
				t.Fatalf("admission = %q, read callee = %v; want admission = %v, read = %v", why, read, tc.pass, tc.read)
			}
		})
	}
}
