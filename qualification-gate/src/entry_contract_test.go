package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// `gate stored --to` names a stage as the step list does: preflight is the checks, compile is the build.
func TestStoredStageNames(t *testing.T) {
	for _, tc := range [][2]string{{"preflight", "check"}, {"compile", "build"}, {"build", "build"}, {"package", "package"}} {
		if to, ok := normalizeTo(tc[0]); !ok || to != tc[1] {
			t.Errorf("--to %s: (%s, %v), want (%s, true)", tc[0], to, ok, tc[1])
		}
	}
	if _, ok := normalizeTo("ci-only"); ok {
		t.Fatal("unknown stage was admitted")
	}
}

// An unrelated Cargo root and impossible Rust toolchain state must not be a dependency of a declared Node
// check/workspace. The same repository's declared Cargo work must still fail closed on that state.
func TestDeclaredLanguageScopesDoNotInheritUnrelatedRust(t *testing.T) {
	isolateAccountCache(t) // pinned toolchains are made in the account's shared directory, not in the gate home
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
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
	leaveFolder(t)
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

// Every verb answers --help and -h with the usage and exit 0: it never panics, and it never starts a stage.
func TestEveryVerbHelpDoesNotPanic(t *testing.T) {
	for _, verb := range verbs {
		for _, flag := range []string{"--help", "-h"} {
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("gate %s %s panicked: %v", verb, flag, p)
					}
				}()
				if code := cliMain([]string{verb, flag}); code != exitOK {
					t.Errorf("gate %s %s: exit %d, want 0", verb, flag, code)
				}
			}()
		}
	}
	var none *parsed
	if got := none.one("x", "def"); got != "def" {
		t.Errorf("a nil parsed gave %q", got)
	}
}

// P099 (Legion, 26 December 2026): an unsigned test binary is refused on macOS and Windows; Linux has no signature, so it installs as before.
func TestVersionJSONAndInstallBin(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "bin", "gate")
	code := cliMain([]string{"version", "--json", "--install-bin", "--to", dst})
	if runtime.GOOS == "linux" {
		if code != exitOK {
			t.Fatalf("gate version --json --install-bin: exit %d, want 0", code)
		}
		if st, err := os.Stat(dst); err != nil || st.Size() == 0 {
			t.Fatalf("installed binary missing or empty at %s: %v", dst, err)
		}
		return
	}
	if code != exitUsage {
		t.Fatalf("gate version --json --install-bin of an unsigned build: exit %d, want %d", code, exitUsage)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatalf("an unsigned build was installed at %s", dst)
	}
}

// What TestJourneyOneMachineManyProfiles proved about a running program being replaced (its installs are Linux-only now):
// stageBinary and replaceBinary replace the bytes of an existing file and leave no temporary file behind.
func TestCopyBinaryReplacesTheInstalledBytes(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "candidate"), filepath.Join(dir, "installed", "gate")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp, err := stageBinary(src, dst)
	if err == nil {
		err = replaceBinary(tmp, dst)
	}
	if err != nil {
		t.Fatalf("stage and replace: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "new program" {
		t.Fatalf("installed bytes are %q (%v), want the candidate's", got, err)
	}
	if left, _ := filepath.Glob(dst + ".tmp.*"); len(left) != 0 {
		t.Fatalf("copyBinary left temporary files: %v", left)
	}
}

func TestGoWorkspaceResolvesCachedGoToolchainAndDoctorAgrees(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	realGo := realTool("go")
	if realGo == "" {
		t.Fatal("go not installed on test host")
	}
	bin, modCache, srcDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeStub := func(path, ver string) {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		src := filepath.Join(srcDir, strings.ReplaceAll(ver, ".", "_")+".go")
		code := "package main\nimport (\"fmt\"; \"os\")\nfunc main() {\n" +
			"if len(os.Args) > 2 && os.Args[1] == \"env\" && os.Args[2] == \"GOMODCACHE\" { if v := os.Getenv(\"GOMODCACHE\"); v != \"\" { fmt.Println(v); return }; fmt.Println(" + fmtQuote(modCache) + "); return }\n" +
			"if len(os.Args) > 1 && os.Args[1] == \"env\" { fmt.Println(" + fmtQuote(ver) + "); return }\n" +
			"fmt.Println(\"go version " + ver + "\")\n}\n"
		if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(realGo, "build", "-o", path, src).CombinedOutput(); err != nil {
			t.Fatalf("build stub %s: %v\n%s", path, err, out)
		}
	}
	writeStub(filepath.Join(bin, "go"+exeSuffix), "go1.26.4")
	cachedGo := filepath.Join(modCache, "golang.org", "toolchain@v0.0.1-go1.27.5."+runtime.GOOS+"-"+runtime.GOARCH, "bin", "go"+exeSuffix)
	writeStub(cachedGo, "go1.27.5")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := newRepo(t)
	r.write("go.mod", "module example.com/m\ngo 1.27.5\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, Workspaces: []Workspace{{ID: "go", Dir: ".", Kind: "go", Toolchain: "go1.27.5"}}}
	if err := cfg.checkContext(true, "build", nil); err != nil {
		t.Fatalf("doctor/checkContext rejected cached go1.27.5: %v", err)
	}
	env := stepEnv(nil)
	goBin, why := fetchGoBin("go1.27.5", env, now()+15)
	if why != "" || goBin != cachedGo {
		t.Fatalf("fetchGoBin = (%q, %q), want (%q, \"\")", goBin, why, cachedGo)
	}
	// gate build names the gate's own module cache (goEnv), which holds no toolchain: the one Go's automatic switch
	// downloaded into the default cache must still be found (Legion, 18 December: doctor ok, build refused).
	buildEnv := stepEnv(nil).with(goEnv("1")...)
	if goBin, why := fetchGoBin("go1.27.5", buildEnv, now()+15); why != "" || goBin != cachedGo {
		t.Fatalf("under build's GOMODCACHE fetchGoBin = (%q, %q), want (%q, \"\")", goBin, why, cachedGo)
	}
	env["PATH"] = filepath.Dir(goBin) + string(os.PathListSeparator) + env["PATH"]
	if why := goReady(&cfg.Workspaces[0], r.dir, env, 15); why != "" {
		t.Fatalf("goReady rejected cached go1.27.5: %s", why)
	}
	missing := &Config{repo: r.dir, sha: sha, Workspaces: []Workspace{{ID: "go", Dir: ".", Kind: "go", Toolchain: "go1.99.9"}}}
	if err := missing.checkContext(true, "build", nil); err == nil {
		t.Fatal("doctor/checkContext accepted missing go1.99.9")
	}
}

func fmtQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// gate fetch downloads Go modules into the cache gate build reads with GOPROXY=off (GATE_HOME/go-mod), not Go's default
// one (Legion, 18 December: fetch passed in 0.02 s, then build found no module).
func TestGoFetchDownloadsIntoTheModuleCacheBuildReads(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	realGo := realTool("go")
	if realGo == "" {
		t.Fatal("go not installed on test host")
	}
	bin, srcDir := t.TempDir(), t.TempDir()
	record := filepath.Join(t.TempDir(), "gomodcache")
	src := filepath.Join(srcDir, "stub.go")
	code := "package main\nimport (\"fmt\"; \"os\")\nfunc main() {\n" +
		"if len(os.Args) > 2 && os.Args[1] == \"env\" && os.Args[2] == \"GOMODCACHE\" { fmt.Println(os.Getenv(\"GOMODCACHE\")); return }\n" +
		"if len(os.Args) > 1 && os.Args[1] == \"env\" { fmt.Println(\"go1.27.5\"); return }\n" +
		"if len(os.Args) > 1 && os.Args[1] == \"mod\" { _ = os.WriteFile(" + fmtQuote(record) + ", []byte(os.Getenv(\"GOMODCACHE\")), 0o600); return }\n" +
		"fmt.Println(\"go version go1.27.5\")\n}\n"
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(realGo, "build", "-o", filepath.Join(bin, "go"+exeSuffix), src).CombinedOutput(); err != nil {
		t.Fatalf("build stub: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOCACHE", "")
	r := newRepo(t)
	r.write("go.mod", "module example.com/m\n\ngo 1.27.5\n")
	r.write("m_test.go", "package m\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
	r.commit()
	reply, exit := execFetch(r.dir, "", nil, 60)
	if exit != exitOK {
		t.Fatalf("gate fetch: exit %d: %v", exit, reply)
	}
	if got := readText(record); got != p("go-mod") {
		t.Fatalf("go mod download ran with GOMODCACHE %q, want the gate's %q", got, p("go-mod"))
	}
}

// `gate stored` names a failed build as fail, and a build that never ran (or ran for another tree) as missing.
func TestStoredBuildStatusTellsFailedFromNeverRun(t *testing.T) {
	doc := M{"commit": "abc", "tree": "t1", "status": "fail", "workspaces": M{"app": M{"status": "fail"}, "lib": M{"status": "pass"}}}
	for _, tc := range []struct {
		doc            M
		tree, ws, want string
	}{
		{doc, "t1", "", "fail"}, {doc, "t1", "app", "fail"}, {doc, "t1", "lib", "pass"},
		{doc, "t1", "other", "missing"}, {doc, "t2", "app", "missing"}, {nil, "t1", "", "missing"},
	} {
		if got := storedBuildStatus(tc.doc, tc.tree, tc.ws); got != tc.want {
			t.Errorf("%s %q: %s, want %s", tc.tree, tc.ws, got, tc.want)
		}
	}
}

// L350: a Go that did not answer is not a Go of another version.
func TestAGoThatDoesNotAnswerIsNotAnotherVersion(t *testing.T) {
	slowTool(t, "go")
	env, began := stepEnv(nil).with("SLOW_TOOL", "60s"), now()
	if _, why := fetchGoBin("go1.27.5", env, now()+1); why != goSilent {
		t.Errorf("a silent go: %q", why)
	}
	ws := Workspace{ID: "go", Dir: ".", Kind: "go", Toolchain: "go1.27.5"}
	if why := goReady(&ws, t.TempDir(), env, 1); !strings.HasSuffix(why, goSilent) {
		t.Errorf("a silent go before a build: %q", why)
	}
	if took := now() - began; took > 20 {
		t.Errorf("a go that is silent was asked for %.0f s with 2 s left", took)
	}
	// Preflight asks through a fingerprint. A go that does not start is as silent, and takes no minute to show it.
	for _, dir := range filepath.SplitList(os.Getenv("PATH"))[:1] {
		if err := os.WriteFile(filepath.Join(dir, "go"+exeSuffix), []byte("no program"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := newRepo(t)
	r.write("go.mod", "module example.com/m\ngo 1.27.5\n")
	cfg := &Config{repo: r.dir, sha: r.commit(), probeOnly: true, Workspaces: []Workspace{ws}, Checks: []Check{{ID: "vet", Dir: ".", Kind: "go"}}}
	if err := cfg.checkGoPins(); err == nil || !strings.HasSuffix(err.Error(), goSilent) {
		t.Errorf("a go that does not start, in preflight: %v", err)
	}
}
