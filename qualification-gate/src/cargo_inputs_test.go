package main

import (
	"slices"
	"strings"
	"testing"
)

const inputRoot = "[workspace]\nresolver='3'\nmembers=['crates/*']\n[workspace.dependencies]\n"
const inputMember = "[package]\nname='a'\nversion='1.0.0'\n"

func TestScopedCargoKeys(t *testing.T) {
	ws := &Workspace{ID: "a", Reads: []string{"crates/a", "crates/b", "Cargo.toml", "Cargo.lock"}}
	files := map[string]string{"Cargo.toml": inputRoot, "crates/a/Cargo.toml": inputMember, "crates/b/Cargo.toml": strings.Replace(inputMember, "'a'", "'b'", 1)}
	key := func() string {
		present := map[string]bool{}
		for f := range files {
			present[f] = true
		}
		return inspectRoot(present, func(name string) string { return files[name] }).memberKey(ws)
	}
	before := key()
	if before == "" {
		t.Fatal("ordinary virtual workspace excluded")
	}
	files["Cargo.toml"] += "unused = { version='1', features=['f'], default-features=false }\n"
	if key() != before {
		t.Fatal("unused dependency invalidated build")
	}
	for _, change := range []string{"unused={path='crates/b'}", "[profile.release]\nstrip=true", "[patch.crates-io]\nb={path='crates/b'}", "[workspace.lints.rust]\nunsafe_code='forbid'", "[unclosed"} {
		files["Cargo.toml"] = inputRoot + change
		if key() == before {
			t.Errorf("ignored %q", change)
		}
	}
	for _, change := range []string{strings.Replace(inputRoot, "'3'", "'2'", 1), strings.Replace(inputRoot, "crates/*", "crates/a", 1)} {
		files["Cargo.toml"] = change
		if key() == before {
			t.Errorf("ignored workspace change %q", change)
		}
	}
	for _, section := range []string{"dependencies", "dev-dependencies", "build-dependencies", "target.'cfg(windows)'.dependencies"} {
		files["crates/b/Cargo.toml"] = inputMember + "[" + section + "]\nalias.workspace=true\n"
		files["Cargo.toml"] = inputRoot + "alias={path='crates/a',package='a'}\n"
		old := key()
		files["Cargo.toml"] = inputRoot + "alias={path='crates/a',package='a',features=['f']}\n"
		if old == "" || key() == old {
			t.Errorf("missed inherited alias under %s", section)
		}
	}
	for _, field := range []string{"crate-type", "crate_type"} {
		files["crates/b/Cargo.toml"] = inputMember + "[lib]\n" + field + "=['proc-macro']"
		if key() != "" {
			t.Fatal("narrowed procedural macro", field)
		}
	}
	files["crates/b/Cargo.toml"] = inputMember + "[[bin]]\nname='shared'\npath='../../shared/main.rs'"
	files["shared/main.rs"] = `const ROOT: &str = include_str!("../Cargo.toml");`
	ws.Reads = append(ws.Reads, "shared")
	if key() != "" {
		t.Fatal("unscanned shared Rust source")
	}
	ws.Reads = ws.Reads[:len(ws.Reads)-1]
	delete(files, "shared/main.rs")
	files["crates/x/Cargo.toml"] = inputMember
	files["crates/x/build.rs"] = "fn main(){}"
	files["crates/x/src/shared.rs"] = `const ROOT: &str = include_str!("../../../Cargo.toml");`
	files["crates/b/Cargo.toml"] = inputMember + "[[bin]]\nname='shared'\npath='../x/src/shared.rs'"
	ws.Reads = append(ws.Reads, "crates/x/src")
	if key() != "" {
		t.Fatal("narrowed a source read below an opaque package")
	}
	ws.Reads = ws.Reads[:len(ws.Reads)-1]
	delete(files, "crates/x/Cargo.toml")
	delete(files, "crates/x/build.rs")
	delete(files, "crates/x/src/shared.rs")
	files["crates/b/Cargo.toml"] = inputMember
	ws.Reads = append(ws.Reads, "crates")
	if key() != "" {
		t.Fatal("accepted an ancestor read")
	}
	ws.Reads = ws.Reads[:len(ws.Reads)-1]
	for file, content := range map[string]string{"crates/a/src/lib.rs": `include_dir ! ("../..")`, "crates/a/Cargo.toml": inputMember + "[dependencies]\nexternal='1'", "crates/a/build.rs": "fn main(){}", "crates/b/src/lib.rs": `include_str!("../../../Cargo.toml")`, "crates/b/Cargo.toml": "[invalid"} {
		prior, had := files[file]
		files[file] = content
		if key() != "" {
			t.Errorf("narrowed opaque member %s", file)
		}
		if had {
			files[file] = prior
		} else {
			delete(files, file)
		}
	}
	raw := [][2]string{{"Cargo.toml", "100644:raw"}, {"Cargo.lock", "100644:lock"}}
	got := scopedRoot(raw, before)
	if got[0][1] != before || raw[0][1] != "100644:raw" || got[1] != raw[1] || !slices.Equal(scopedRoot(raw, ""), raw) {
		t.Fatal("mutated the shared inputs or lock")
	}
}

func TestStage0WorkspacePlanPreservesNonRecipeIdentity(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{"Cargo.toml": inputRoot, "Cargo.lock": "version = 4\n", "crates/a/Cargo.toml": inputMember, "crates/a/src/lib.rs": "pub fn a(){}"})
	sha, err := headOf(repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := commitFiles(repo, sha)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{repo: repo, sha: sha, Parallel: true, committed: files}
	ws := &Workspace{ID: "a", Dir: ".", Reads: []string{"Cargo.toml", "Cargo.lock", "crates/a"}, Build: []Step{{Cmd: "cargo build -p a --locked --release"}, {Cmd: "custom-reader"}}, Tests: []Step{{Cmd: "cargo test -p a --locked --release --no-fail-fast --lib --bins --tests"}}}
	steps, err := workspacePlan(repo, sha, cfg, ws, "build", false)
	if err != nil || len(steps) != 3 {
		t.Fatalf("plan: %v %v", steps, err)
	}
	for i, s := range steps {
		if strings.HasPrefix(s.Inputs[0][1], "cargo-root-v1:") != (i == 0) {
			t.Fatalf("wrong manifest scope %s: %v", s.Cmd, s.Inputs)
		}
	}
}
