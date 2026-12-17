package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The public routes share one planner. ci-only uses the preflight target and the same dispatch authority as ci.
func TestPublicRoutesHaveOneLocalAdmissionTarget(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		ci           bool
	}{{"preflight", "check", false}, {"check", "check", false}, {"compile", "build", false}, {"ci", "build", true}, {"ci-only", "check", true}} {
		to, ci, ok := normalizeTo(tc.name)
		if !ok || to != tc.target || ci != tc.ci {
			t.Errorf("route %s: (%s, %v, %v), want (%s, %v, true)", tc.name, to, ci, ok, tc.target, tc.ci)
		}
	}
	if _, _, ok := normalizeTo("CI-only"); ok {
		t.Fatal("unknown route was admitted")
	}
}

// An unrelated Cargo root and impossible Rust toolchain state must not be a dependency of a declared Node
// check/workspace. The same repository's declared Cargo work must still fail closed on that state.
func TestDeclaredLanguageScopesDoNotInheritUnrelatedRust(t *testing.T) {
	isolateAccountCache(t) // pinned toolchains are made in the account's shared directory, not in the gate home
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	r.write("Cargo.toml", "[workspace]\nmembers = []\n")
	r.write("Cargo.lock", "version = 4\n")
	r.write("web/package.json", "{}\n")
	sha := r.commit()
	if err := os.MkdirAll(filepath.Dir(sharedPath("toolchains")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedPath("toolchains"), []byte("Rust context cannot be created here"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{repo: r.dir, sha: sha, Checks: []Check{{ID: "node", Dir: "web", Kind: "node"}}, Workspaces: []Workspace{
		{ID: "rust", Dir: ".", Kind: "cargo"}, {ID: "node", Dir: "web", Kind: "node"},
	}}
	for _, request := range []struct {
		to   string
		only []string
	}{{"check", nil}, {"build", []string{"node"}}} {
		if err := cfg.checkContext(true, request.to, request.only); err != nil {
			t.Fatalf("unselected Rust blocked %s %v: %v", request.to, request.only, err)
		}
	}
	ctx := cfg.workspaceContext(&cfg.Workspaces[1])
	if ctx.Kind != "node" || ctx.Repo == "" || len(ctx.Toolchain) != 0 || ctx.Cargo != "" || len(ctx.Go) != 0 {
		t.Fatalf("Node context lost source identity or acquired a workload toolchain: %#v", ctx)
	}
	if err := cfg.checkContext(true, "build", []string{"rust"}); err == nil || !strings.Contains(err.Error(), "toolchain") {
		t.Fatalf("declared Cargo context silently bypassed its toolchain: %v", err)
	}
}

// S13: Stage 1 asks no compiler anything; Stage 2's key holds rustc -vV and cargo -V (and Go's `go version`).
func TestStageTwoKeysHoldTheCompilersStageOneAsksNone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in compilers are shell scripts")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "asked")
	for tool, say := range map[string]string{"rustc": "rustc 1.99.0", "cargo": "cargo 1.99.0"} {
		script := "#!/bin/sh\necho " + tool + " >> " + log + "\necho '" + say + "'\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := &Config{repo: r.dir, sha: sha, Checks: []Check{{ID: "c", Dir: "."}}, Workspaces: []Workspace{{ID: "rust", Dir: ".", Kind: "cargo"}}}
	if err := cfg.checkContext(false, "build", nil); err != nil {
		t.Fatal(err)
	}
	if ctx := cfg.contextOfCheck(&cfg.Checks[0]); len(ctx.Toolchain) != 0 || ctx.Cargo != "" {
		t.Fatalf("Stage 1 context holds a compiler: %#v", ctx)
	}
	if asked, _ := os.ReadFile(log); len(asked) != 0 {
		t.Fatalf("Stage 1 ran a compiler: %q", asked)
	}
	ctx := cfg.workspaceContext(&cfg.Workspaces[0])
	if len(ctx.Toolchain) != 3 || !strings.Contains(ctx.Toolchain[1], "rustc 1.99.0") || !strings.Contains(ctx.Toolchain[2], "cargo 1.99.0") {
		t.Fatalf("Stage 2 context lost rustc -vV or cargo -V: %#v", ctx.Toolchain)
	}
}
