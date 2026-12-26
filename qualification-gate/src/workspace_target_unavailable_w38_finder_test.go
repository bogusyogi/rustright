package main

import (
	"strings"
	"testing"
)

func TestUnavailableWorkspaceOutputFolderConsumesNoCommand(t *testing.T) {
	f, target := workspaceTargetPathFixture(t)
	if err := writeBytes(target, []byte("an earlier ordinary file")); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if str(got, "status") != "fail" || outcomeOf(got) != "infrastructure" || len(objs(got["steps"])) != 0 ||
		!strings.Contains(str(got, "reason"), "could not create the workspace output folder:") {
		t.Errorf("known precondition must be reported before a command is admitted: %v", got)
	}
	if exists(f.runLog) || readText(target) != "an earlier ordinary file" || exists(f.scratch) {
		t.Fatal("workspace command or staging ran despite invalid target, or the preexisting file was changed")
	}
}
