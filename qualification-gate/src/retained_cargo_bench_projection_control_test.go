package main

import "testing"

func TestRetainedCargoBenchProjectionRequiresMatchingImplicitScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		built, want []string
		ok          bool
	}{
		{"all targets lack bench membership", []string{"all/"}, []string{"bench/"}, false},
		{"mixed producer cannot prove implicit bench", []string{"bench/", "lib/"}, []string{"bench/"}, false},
		{"any implicit portion needs exact evidence", []string{"all/"}, []string{"bench/", "lib/"}, false},
		{"all targets do prove named benchmark", []string{"all/"}, []string{"bench/known"}, true},
		{"implicit producer can support a named member", []string{"bench/"}, []string{"bench/known"}, true},
		{"unrelated default selection preserved", []string{"all/"}, nil, true},
	} {
		if got := coversTestScope(tc.built, tc.want); got != tc.ok {
			t.Errorf("%s: coverage=%t want %t", tc.name, got, tc.ok)
		}
	}
}
