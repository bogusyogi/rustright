package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func nativeFixtureFile(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNativeManifestSelection(t *testing.T) {
	root := t.TempDir()
	nativeFixtureFile(t, root, "Cargo.toml", "[workspace]\nmembers = [\"member\"]\n")
	nativeFixtureFile(t, root, "member/Cargo.toml", "[package]\nname = \"member\"\nversion = \"0.1.0\"\n")
	for _, tc := range []struct {
		command string
		single  bool
	}{
		{"cargo test --manifest-path member/Cargo.toml", true},
		{"cargo test --manifest-path Cargo.toml", false},
		{"cargo test --manifest-path missing/Cargo.toml", false},
		{"cargo test --manifest-path member/Cargo.toml --workspace", false},
	} {
		c, ok := parseCargoTest(tc.command)
		if !ok || c.singlePackageNamed(root) != tc.single {
			t.Errorf("%s: parse=%v single=%v", tc.command, ok, c.singlePackageNamed(root))
		}
	}
}

func TestNativeConfigOverridesAndEnvironment(t *testing.T) {
	root := t.TempDir()
	nativeFixtureFile(t, root, ".cargo/config.toml", "[env]\nOTHER = \"configured\"\n")
	nativeFixtureFile(t, root, "override.toml", "[target.fixture]\nrunner = [\"runner\", \"argument\"]\n[env]\nKEEP = { value = \"forced\", force = true }\nREL = { value = \"fixtures\", relative = true }\n")
	selection := []string{"--config", "override.toml"}
	runner, err := cargoNativeRunner(root, Env{}, "fixture", "", "", func() float64 { return 5 }, selection...)
	if err != nil || !reflect.DeepEqual(runner, []string{"runner", "argument"}) {
		t.Fatalf("runner=%v err=%v", runner, err)
	}
	env, err := cargoRuntimeEnv(root, Env{"KEEP": "original"}, selection)
	if err != nil || env["KEEP"] != "forced" || env["REL"] != filepath.Join(filepath.Dir(root), "fixtures") {
		t.Fatalf("environment did not match configured values: %v", err)
	}
	nativeFixtureFile(t, root, "invalid.toml", "[env]\nSECRET = { value = 5 }\n")
	if _, err := cargoRuntimeEnv(root, Env{}, []string{"--config", "invalid.toml"}); err == nil {
		t.Fatal("invalid typed environment accepted")
	}
	nativeFixtureFile(t, root, "unsupported.toml", "[build]\ntarget = [\"other\"]\n")
	if _, err := cargoNativeRunner(root, Env{}, "", "host/lib", "", func() float64 { return 5 }, "--config", "unsupported.toml"); err == nil {
		t.Fatal("unproved target accepted")
	}
}

func TestCompilerProofFollowsSamePathReplacement(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUSTC", filepath.Join(root, "selected"))
	cmd := "cargo test --release --no-run --lib"
	key := func() string { return workspaceKeyedCmd(cmd, false, []string{"RUSTC"}, root) }
	nativeFixtureFile(t, root, "selected", "first")
	first := key()
	if key() != first {
		t.Fatal("unchanged selected compiler changed the key")
	}
	nativeFixtureFile(t, root, "selected", "other")
	if key() == first {
		t.Fatal("selected compiler replacement reused its old key")
	}
}

func TestMissingRetainedDigestCannotAdmitBuild(t *testing.T) {
	root := t.TempDir()
	cmd := "cargo test --release --no-run --lib"
	_, c, _ := noRunCommand(cmd)
	nativeFixtureFile(t, root, "sample", "original program")
	item := testExe{Exe: filepath.Join(root, "sample"), Kind: "lib"}
	set := &testSet{Exes: []testExe{item}}
	kept := func() bool {
		if err := writeJSON(testExesFile(root), map[string]*testSet{c.key(): set}); err != nil {
			t.Fatal(err)
		}
		return testExesKept(root, cmd, true)
	}
	if kept() {
		t.Fatal("hashless retained proof admitted")
	}
	set.Hashes = map[string]string{item.Exe: fileDigest(item.Exe)}
	if !kept() {
		t.Fatal("matching executable digest refused")
	}
	nativeFixtureFile(t, root, "sample", "modified program")
	if kept() {
		t.Fatal("rewritten executable admitted")
	}
}

func TestCargoFetchPinStopsAtNearestSelection(t *testing.T) {
	root := t.TempDir()
	visited := []string{}
	check := func(rel string) bool {
		visited = append(visited, rel)
		return rel == "rust-toolchain.toml"
	}
	files := map[string]bool{"tool/rust-toolchain.toml": true, "rust-toolchain.toml": true}
	if rel := uncommittedCargoConfig(root, "tool", files, check); rel != "" || !reflect.DeepEqual(visited, []string{"tool/rust-toolchain", "tool/rust-toolchain.toml"}) {
		t.Fatalf("a shadowed pin was consulted: %q %v", rel, visited)
	}
	nativeFixtureFile(t, root, ".cargo/config", "[net]\noffline=true")
	if rel := uncommittedCargoConfig(root, "tool", files, check); rel != ".cargo/config" {
		t.Fatalf("ancestor Cargo config ignored: %q", rel)
	}
}

func TestCompilerProofUsesInlineSearchPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUSTC", "fixture-compiler")
	cmd := "PATH=selected cargo test --no-run --lib"
	if exeSuffix != "" {
		cmd = "set PATH=selected&& cargo test --no-run --lib"
	}
	key := func() string { return workspaceKeyedCmd(cmd, false, []string{"RUSTC"}, root) }
	bin := filepath.Join("selected", "fixture-compiler"+exeSuffix)
	nativeFixtureFile(t, root, bin, "first")
	if err := os.Chmod(filepath.Join(root, bin), 0755); err != nil {
		t.Fatal(err)
	}
	first := key()
	nativeFixtureFile(t, root, bin, "other")
	if key() == first {
		t.Fatal("inline compiler replacement reused old proof")
	}
}

func TestDoctestOnlyMembersCannotReuseEarlierEmptyVerdict(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := newRepo(t)
	repo.write("Cargo.toml", "[workspace]\nmembers = [\"selected\"]\n")
	repo.write("selected/Cargo.toml", "[package]\nname = \"selected\"\nversion = \"0.1.0\"\n[lib]\ntest = false\ndoctest = true\n")
	sha := repo.commit()
	const consumer = "cargo test --release"
	const producer = consumer + " --no-run"
	ws := &Workspace{ID: "docs", Dir: ".", Reads: []string{"Cargo.toml", "selected"}, Build: []Step{{Cmd: producer}}, Tests: []Step{{Cmd: consumer}}}
	plan := func() []planStep {
		p, err := workspacePlan(repo.dir, sha, &Config{}, ws, "build", false)
		if err != nil || len(p) != 2 {
			t.Fatalf("plan=%v err=%v", p, err)
		}
		return p
	}
	p := plan()
	previous := keyedCmd(producer, false)
	extra := p[1].Extra
	extra.Builds = digestOf([]string{previous})
	oldBuild := cacheKey("build", ws.ID, previous, p[0].Inputs, p[0].Extra)
	oldTest := cacheKey("test", ws.ID, keyedCmd(consumer, false), p[1].Inputs, extra)
	cachePut(oldBuild, "build", ws.ID, sha, "empty-set", 1, "")
	cachePut(oldTest, "test", ws.ID, sha, "zero-ran", 1, "")
	if !cacheGet(oldBuild) || !cacheGet(oldTest) {
		t.Fatal("prior verdict was not seeded")
	}
	if got := plan(); got[0].Hit || got[1].Hit {
		t.Fatal("unverified default doctests admitted from earlier cache")
	}
	for _, step := range p {
		cachePut(step.Key, step.Class, ws.ID, sha, "current", 1, "")
	}
	if got := plan(); !got[0].Hit || !got[1].Hit {
		t.Fatal("current proof was not reusable")
	}
}

func TestWorkspacePackageSelectorsRespectVersions(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want bool
	}{
		{"selected", true}, {"selected@0.1.0", true}, {"selected:0.1.0", true},
		{"selected@0.1", true}, {"selected@0.2", false}, {"selected@0.1.1", false},
		{"selected@", false}, {"other@0.1.0", false},
	} {
		s := map[string]bool{tc.spec: true}
		if match := takePackageSelectors(s, "selected", "0.1.0"); match != tc.want || s[tc.spec] == tc.want {
			t.Fatalf("selector=%q match=%v remaining=%v", tc.spec, match, s)
		}
	}
}
