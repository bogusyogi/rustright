package main

import (
	"slices"
	"testing"
)

func TestDesktopBuildSelection(t *testing.T) {
	c := Config{Workspaces: []Workspace{
		{ID: "shell", DevEntry: "example-dev"},
		{ID: "example-dev", PrivateDesktop: true},
		{ID: "pack", Package: []Step{{Outputs: []string{"app/Example.app"}}}},
		{ID: "cli"},
		{ID: "consumer", Inputs: []WorkspaceInput{{Workspace: "example-dev"}}},
	}}
	for _, tc := range []struct {
		ids           []string
		release, pack bool
		host          string
		want          []string
	}{
		{nil, false, false, "darwin", []string{"example-dev"}},
		{nil, true, false, "windows", []string{"shell"}},
		{nil, true, true, "windows", []string{"pack"}},
		{[]string{"shell", "example-dev", "cli"}, false, false, "windows", []string{"example-dev", "cli"}},
		{[]string{"shell"}, false, false, "linux", []string{"shell"}},
		{[]string{"shell"}, true, false, "darwin", []string{"shell"}},
		{[]string{"cli"}, false, false, "windows", []string{"cli"}},
		{[]string{"shell", "shell"}, false, false, "windows", nil},
		{[]string{"example-dev"}, true, false, "windows", nil},
		{[]string{"example-dev"}, false, true, "windows", nil},
		{[]string{"pack"}, false, true, "darwin", nil},
		{[]string{"consumer"}, true, false, "darwin", nil},
		{[]string{"unknown"}, false, false, "windows", nil},
	} {
		got, err := c.buildIDs(tc.ids, tc.release, tc.pack, tc.host)
		if (err != nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %v, %v", tc, got, err)
		}
	}
	c.Workspaces = c.Workspaces[:1]
	if _, err := c.buildIDs([]string{"shell"}, false, false, "darwin"); err == nil {
		t.Fatal("fell back to shipping entry")
	}
}
