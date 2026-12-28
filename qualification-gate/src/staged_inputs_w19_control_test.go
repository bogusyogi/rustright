package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedGoWorkspaceMayNotDeclarePerWorkspaceSetup(t *testing.T) {
	producer := Workspace{ID: "producer", Kind: "node", Build: []Step{{Cmd: "echo producer", Outputs: []string{"a"}}}}
	consumer := Workspace{ID: "consumer", Kind: "go", Toolchain: "go1.27.5",
		Inputs: []WorkspaceInput{{Workspace: "producer", Output: "a"}}, Tests: []Step{{Cmd: "go test ./..."}}}
	parse := func() error {
		_, err := parseConfig(string(encodeJSON(Config{Workspaces: []Workspace{producer, consumer}, Checks: []Check{{ID: "check", Kind: "node", Cmd: "echo preflight"}}})), "fixture")
		return err
	}
	if err := parse(); err != nil {
		t.Fatalf("staged Go input without private setup is legal: %v", err)
	}
	consumer.Setup = []Step{{Cmd: "echo setup"}}
	if err := parse(); err == nil || !strings.Contains(err.Error(), "a Go workspace declares b, build and tests, no package or setup") {
		t.Fatalf("synthetic Go workspace setup should be refused before staging: %v", err)
	}
}

func TestWorkspaceWithoutInputsDoesNotClaimStagingFolder(t *testing.T) {
	f := newStagedConsumerFixture(t, true)
	if err := os.Mkdir(f.scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(f.scratch, "unowned")
	if err := os.WriteFile(sentinel, []byte("unowned"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if got["status"] != "pass" || strings.TrimSpace(readText(f.runLog)) != "standalone" ||
		readText(sentinel) != "unowned" {
		t.Fatalf("ordinary no-input consumer or its unrelated folder was changed: %v, log %q", got, readText(f.runLog))
	}
}
