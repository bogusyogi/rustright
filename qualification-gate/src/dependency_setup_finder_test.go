package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDependencyCommandsKeepDifferentSourcesAndNamedScope(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	fakeBin, call := t.TempDir(), filepath.Join(t.TempDir(), "cargo.log")
	writeFakeTool(t, fakeBin, "cargo",
		"printf '%s|%s|%s\\n' \"$GATE_LANE\" \"$GATE_WORKSPACE\" \"$*\" >> \""+call+"\"\nexit 0\n",
		"echo %GATE_LANE%^|%GATE_WORKSPACE%^|%*>>\""+call+"\"\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	const committed = `[workspace.original]
dir = "app"
kind = "cargo"
b = ["cargo build --locked --release"]
`
	const disk = `[workspace.dirty]
dir = "app"
kind = "cargo"
b = ["cargo build --locked --release"]

[workspace.other]
dir = "other"
kind = "cargo"
b = ["cargo build --locked --release"]
`
	repo := initFetchRepo(t, map[string]string{
		".gate.toml":       committed,
		"app/Cargo.toml":   "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
		"app/Cargo.lock":   "version = 4\n",
		"other/Cargo.toml": "[package]\nname = \"other\"\nversion = \"0.1.0\"\n",
		"other/Cargo.lock": "version = 4\n",
	})
	head, err := headOf(repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gate.toml"), []byte(disk), 0o644); err != nil {
		t.Fatal(err)
	}
	if fetch, code := execDependency(repo, head, "fetch", []string{"dirty"}, false, 30); code != exitUsage || !strings.Contains(str(fetch, "error"), `unknown workspace "dirty"`) {
		t.Fatalf("explicit-revision fetch did not refuse a workspace present only on disk: %d %v", code, fetch)
	}
	reply, code := execDependency(repo, "", "lock", []string{"dirty"}, true, 30)
	rows := objs(reply["workspaces"])
	if code != exitOK || str(reply, "commit") == head || reply["offline"] != true ||
		len(rows) != 1 || str(rows[0], "workspace") != "dirty" || str(rows[0], "status") != "pass" {
		t.Fatalf("offline lock did not use the named working-tree workspace: %d %v", code, reply)
	}
	b, err := os.ReadFile(call)
	log := strings.TrimSpace(string(b))
	if err != nil || strings.Contains(log, "\n") || !strings.HasPrefix(log, "lock|dirty|update --workspace") || !strings.HasSuffix(log, "--offline") {
		t.Fatalf("expected exactly one invoked Cargo, with lock lane, workspace and offline flag: %q (%v)", b, err)
	}
}
