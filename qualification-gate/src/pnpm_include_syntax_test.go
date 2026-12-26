package main

import (
	"slices"
	"testing"
)

func TestPnpmLocalIncludesSyntax(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []string
		bad        bool
	}{
		{"spaced key and nested names", "packages: []\ninclude :\n  ./config/a.yaml:\n    - minimumReleaseAge\n    - trustPolicy\n  ./config/b.yaml: [other]\n", []string{"config/a.yaml", "config/b.yaml"}, false},
		{"quoted keys", "'include':\n  \"./config/a.yaml\": [minimumReleaseAge]\n", []string{"config/a.yaml"}, false},
		{"indented mapping", "  packages: []\n  include :\n    ./config/a.yaml: [name]\n", []string{"config/a.yaml"}, false},
		{"document marker", "---\n  include:\n    deps.yaml: [settings]\n", []string{"deps.yaml"}, false},
		{"directive", "%YAML 1.2\n---\n  include:\n    deps.yaml: [settings]\n", nil, true},
		{"multiple documents", "packages: []\n---\ninclude:\n  deps.yaml: [settings]\n", nil, true},
		{"regular scalar", "regular selected input\n", nil, false},
		{"explicit mapping", "? include\n: {a.yaml: [name]}\n", nil, true},
		{"no includes", "packages: []\ncatalogs:\n  example: value\n", nil, false},
		{"uneven keys", "include:\n  a.yaml: [one]\n b.yaml: [two]\n", nil, true},
		{"uneven names", "include:\n  a.yaml:\n    - one\n     - two\n", nil, true},
		{"parent traversal", "include:\n  ./../outside.yaml: [one]\n", nil, true},
		{"embedded traversal", "include:\n  config/../outside.yaml: [one]\n", nil, true},
		{"glob", "include:\n  config/*.yaml: [one]\n", nil, true},
		{"flow mapping", "include: {a.yaml: [one]}\n", nil, true},
		{"duplicate include", "include:\n  a.yaml: [one]\ninclude :\n  b.yaml: [two]\n", nil, true},
		{"empty list body", "include:\n  a.yaml:\n  b.yaml: [two]\n", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pnpmLocalIncludes(tc.yaml)
			if (err != nil) != tc.bad || !slices.Equal(got, tc.want) {
				t.Fatalf("includes = %q, error = %v; want %q, bad = %v", got, err, tc.want, tc.bad)
			}
		})
	}
}
