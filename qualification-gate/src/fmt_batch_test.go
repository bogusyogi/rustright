package main

import (
	"strings"
	"testing"
)

func TestFmtBatchGroupsRespectWindowsCommandLength(t *testing.T) {
	names := []string{strings.Repeat("a", 45), strings.Repeat("b", 45), strings.Repeat("c", 45)}
	groups := fmtBatchGroups(names, 120)
	if len(groups) != 2 || len(groups[0]) != 2 || len(groups[1]) != 1 {
		t.Fatalf("unexpected groups: %v", groups)
	}
	for _, group := range groups {
		if len(fmtBatchCommand(group)) > 120 {
			t.Fatalf("command exceeds limit: %q", fmtBatchCommand(group))
		}
	}
}

func TestFmtBatchGroupsKeepOversizedNameForSingleCheck(t *testing.T) {
	names := []string{strings.Repeat("a", 150), "other"}
	groups := fmtBatchGroups(names, 100)
	if len(groups) != 2 || groups[0][0] != names[0] || groups[1][0] != "other" {
		t.Fatalf("lost a check: %v", groups)
	}
}

func TestPreflightScopeRequiresOneCoveringGroup(t *testing.T) {
	groups := [][]string{{"a", "b"}, {"c"}}
	if !preflightScopeCovers(groups[0], []string{"b"}) {
		t.Fatal("subset should be covered")
	}
	if preflightScopeCovers(groups[0], []string{"b", "c"}) {
		t.Fatal("separate admissions cannot prove a combined request")
	}
}

func TestFmtBatchOnlyGeneratedPackageCommands(t *testing.T) {
	for _, tc := range []struct{ cmd, workspace, want string }{
		{"cargo fmt -p rightkit-db -- --check", "rightkit-db", "rightkit-db"},
		{"cargo fmt --all -- --check", "rightkit-db", ""},
		{"cargo fmt -p x;echo -- --check", "rightkit-db", ""},
		{"cargo fmt -p rightkit-db -- --check", "", ""},
	} {
		item := &planItem{check: &Check{ID: "fmt-rightkit-db", Workspace: tc.workspace, Cmd: tc.cmd}}
		if got := fmtPackage(item); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.cmd, got, tc.want)
		}
	}
}
