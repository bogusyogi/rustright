package discover

import "testing"

// TestMutantTargetFolder proves a target's path that names a folder, not a .rs file, is not read as one of the root's sources
// (Cargo.toml is read, as the control).
func TestMutantTargetFolder(t *testing.T) {
	doc, _, found := run(t, kv(
		"Cargo.toml", named("root")+"[[bin]]\nname = \"tool\"\npath = \"tools\"\n",
		"Cargo.lock", "\n",
		"src/lib.rs", "\n",
		"tools/notes.txt", "\n"))
	if !found {
		t.Fatal("not found")
	}
	reads := strs(workspace(t, doc, "root")["reads"])
	wantIn(t, "reads", reads, "Cargo.toml")
	wantOut(t, "reads", reads, "tools")
}
