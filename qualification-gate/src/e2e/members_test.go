package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// memberRepo is a repository of its own in the box: one crate named name, built by one `b` step.
func memberRepo(t *testing.T, b *envBox, dir, name, says string) {
	t.Helper()
	files := map[string]string{
		"Cargo.toml":          "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n",
		"rust-toolchain.toml": "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n",
		"src/main.rs":         "fn main() {\n    println!(\"" + says + "\");\n}\n",
		".gitignore":          "target/\n",
	}
	for rel, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cargoIn(b, dir, "generate-lockfile", "--offline")
	cfg, _ := json.Marshal(withStandard(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"}, "b": []string{"cargo build --release --locked --offline"}}},
	}))
	if err := os.WriteFile(filepath.Join(dir, "gate.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "e2e@orthic.local"}, {"config", "user.name", "E2E"}, {"config", "commit.gpgsign", "false"}, {"add", "-A"}, {"commit", "-q", "-m", name}} {
		b.gitIn(dir, args...)
	}
}

// memberEdit changes a repository's source and commits it, so that its next build compiles.
func memberEdit(b *envBox, dir, says string) {
	_ = os.WriteFile(filepath.Join(dir, "src", "main.rs"), []byte("fn main() {\n    println!(\""+says+"\");\n}\n"), 0o644)
	b.gitIn(dir, "add", "-A")
	b.gitIn(dir, "commit", "-q", "-m", says)
}

// plant leaves a file in each unit folder of a package, to tell whether the folder was taken out.
func plant(t *testing.T, b *envBox, pkg string) []string {
	t.Helper()
	units := unitsOf(b, pkg)
	if len(units) == 0 {
		t.Fatalf("no units of %s in the shared build folder", pkg)
	}
	var marks []string
	for _, unit := range units {
		mark := filepath.Join(unit, "planted")
		if err := os.WriteFile(mark, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, mark)
	}
	return marks
}

func anyExists(paths []string) bool {
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func buildIn(t *testing.T, b *envBox, dir string) {
	t.Helper()
	if code, out, errOut := b.gateIn(dir, "build", "--json"); code != 0 {
		t.Fatalf("gate build in %s: %d %s %s", dir, code, out, errOut)
	}
}

func memberOf(t *testing.T, b *envBox, name string) map[string]any {
	t.Helper()
	var paths map[string]string
	_, out, _ := b.gate("paths", "--json")
	if err := json.Unmarshal([]byte(out), &paths); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(paths["members_file"])
	if err != nil {
		t.Fatalf("no members file: %v", err)
	}
	var registry map[string]map[string]any
	_ = json.Unmarshal(raw, &registry)
	return registry[name]
}

// Two checkouts of one package name are not refused: the second takes the name over, and the first's units leave the
// shared build folder before it compiles.
func TestMembersClash(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	one, two := filepath.Join(b.tmp, "r-one"), filepath.Join(b.tmp, "r-two")
	memberRepo(t, b, one, "clashy", "one")
	memberRepo(t, b, two, "clashy", "two")
	buildIn(t, b, one)
	if got := memberOf(t, b, "clashy"); got["rel_dir"] != "." || got["repo_key"] == "" {
		t.Fatalf("the first checkout was not recorded: %v", got)
	}
	first := memberOf(t, b, "clashy")["repo_key"]
	marks := plant(t, b, "clashy")
	buildIn(t, b, two)
	if anyExists(marks) {
		t.Fatal("the first checkout's units were still in the shared build folder when the second compiled")
	}
	if got := memberOf(t, b, "clashy"); got["repo_key"] == first || got["rel_dir"] != "." {
		t.Fatalf("the second checkout did not take the name over: %v", got)
	}
	if len(unitsOf(b, "clashy")) == 0 {
		t.Fatal("the second checkout compiled no units of its own")
	}
}

// A reassignment wipes once: the new owner's next compile leaves its units, and the old owner's return wipes them.
func TestMembersReassignWipesOnce(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	one, two := filepath.Join(b.tmp, "r-one"), filepath.Join(b.tmp, "r-two")
	memberRepo(t, b, one, "wiped", "one")
	memberRepo(t, b, two, "wiped", "two")
	buildIn(t, b, one)
	buildIn(t, b, two)
	marks := plant(t, b, "wiped")
	memberEdit(b, two, "two again")
	buildIn(t, b, two)
	if !anyExists(marks) {
		t.Fatal("a second compile by the same owner took its units out")
	}
	memberEdit(b, one, "one again")
	buildIn(t, b, one)
	if anyExists(marks) {
		t.Fatal("the first checkout's return did not take the second's units out")
	}
}
