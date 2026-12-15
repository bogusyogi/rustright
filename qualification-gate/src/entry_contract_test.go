package main

import (
	"os"
	"path/filepath"
	"slices"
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
		if err := cfg.checkContext(request.to, request.only); err != nil {
			t.Fatalf("unselected Rust blocked %s %v: %v", request.to, request.only, err)
		}
	}
	ctx := cfg.workspaceContext(&cfg.Workspaces[1])
	if ctx.Kind != "node" || ctx.Repo == "" || len(ctx.Toolchain) != 0 || ctx.Cargo != "" || len(ctx.Go) != 0 {
		t.Fatalf("Node context lost source identity or acquired a workload toolchain: %#v", ctx)
	}
	if err := cfg.checkContext("build", []string{"rust"}); err == nil || !strings.Contains(err.Error(), "toolchain") {
		t.Fatalf("declared Cargo context silently bypassed its toolchain: %v", err)
	}
}

func TestNodeCapabilityHasNoHiddenCompilerAuthority(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	for _, kind := range []string{"", "cargo", "node"} {
		step := planStep{Class: "build", Extra: Extra{Context: Context{Kind: kind}}}
		lease := setLease(kind+"-lease", M{"id": "job", "workspace": "app", "commit": "commit"}, step)
		ops := lease["ops"].([]string)
		if slices.Contains(ops, "compile") != (kind != "node") {
			t.Fatalf("%q capability grants wrong authority: %v", kind, lease)
		}
	}
	for ws, accepted := range map[string]bool{
		`{"id":"web","kind":"node","tests":["node --test test.mjs"]}`:   true,
		`{"id":"web","kind":"node"}`:                                    false,
		`{"id":"rust","kind":"cargo","tests":["node --test test.mjs"]}`: false,
		`{"id":"web","kind":"unknown","b":["node build.mjs"]}`:          false,
	} {
		_, err := parseConfig(`{"checks":[`+standardCheck+`],"workspaces":[`+ws+`]}`, "gate.json")
		if (err == nil) != accepted {
			t.Errorf("%s: accepted %v, want %v: %v", ws, err == nil, accepted, err)
		}
	}
	caller := filepath.Join(t.TempDir(), "not-the-gate")
	t.Setenv("GATE_EXECUTABLE", caller)
	if got := stepEnv([]string{"GATE_EXECUTABLE"})["GATE_EXECUTABLE"]; got == "" || got == caller {
		t.Fatalf("prebuilt checker executable is caller-controlled: %q", got)
	}
}

func TestGoDriverReadOnlyCommandsCannotCompile(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"version"}, true}, {[]string{"env", "GOVERSION"}, true},
		{[]string{"-C", "module", "env", "GOVERSION"}, true}, {[]string{"tool", "compile", "-V=full"}, true},
		{[]string{"tool", "compile", "-o", "out.a", "input.go"}, false},
		{[]string{"tool", "project-analyzer", "-V=full"}, false},
		{[]string{"build", "-toolexec=unprotected", "./..."}, false}, {[]string{"run", "check.go"}, false},
		{[]string{"vet", "./..."}, false}, {[]string{"env", "-w", "GOFLAGS="}, false},
	} {
		if got := goReadOnly(tc.args); got != tc.want {
			t.Errorf("Go driver %v read-only %v, want %v", tc.args, got, tc.want)
		}
	}
}
