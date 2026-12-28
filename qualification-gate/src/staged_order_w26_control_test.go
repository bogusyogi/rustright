package main

import (
	"slices"
	"testing"
)

func stagedOrderFixture(t *testing.T, workspaceIDs, inputIDs, selected []string) []string {
	t.Helper()
	cfg := &Config{}
	for _, id := range workspaceIDs {
		workspace := Workspace{ID: id, Kind: "node", Build: []Step{{Cmd: "echo witness", Outputs: []string{"payload"}}}}
		if id == "consumer" {
			workspace.Kind = "go"
			for _, producer := range inputIDs {
				workspace.Inputs = append(workspace.Inputs, WorkspaceInput{Workspace: producer, Output: "payload"})
			}
		}
		cfg.Workspaces = append(cfg.Workspaces, workspace)
	}
	if problems := inputProblems(cfg.Workspaces); len(problems) != 0 {
		t.Fatalf("fixture violates the active producer/consumer contract: %v", problems)
	}
	run := &stageRun{cfg: cfg}
	got, err := run.selected(selected, false)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(got))
	for _, ws := range got {
		out = append(out, ws.ID)
	}
	return out
}

func TestAlreadyOrderedAndUnselectedStagedProducersDoNotMoveOtherWork(t *testing.T) {
	plan := []string{"producer", "other", "consumer", "last"}
	if got := stagedOrderFixture(t, plan, []string{"producer"}, plan); !slices.Equal(got, plan) {
		t.Fatalf("already admitted precedences must not reorder anything: %v", got)
	}
	plan = []string{"consumer", "other", "producer", "last"}
	selected := []string{"consumer", "other", "last"}
	if got := stagedOrderFixture(t, plan, []string{"producer"}, selected); !slices.Equal(got, selected) {
		t.Fatalf("unselected producer must not be added or move unrelated work: %v", got)
	}
}
