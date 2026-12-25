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
