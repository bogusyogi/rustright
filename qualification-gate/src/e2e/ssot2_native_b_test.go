package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Round 2 of the rows L149, L151, L166, L167, L171, L186, L194, L201 and L206 (batch native-b): the clauses the first
// round left unobserved. Every identifier here starts with ssot2NativeB.

// ssot2NativeBLongFlag is one rustdoc flag longer than any machine takes as a single argument: Linux refuses one
// argument over 128 KiB, macOS the whole line over 1 MiB, Windows the whole line over 32 KiB. Cargo's answer on every
// one of them is the same: it writes the line to a response file and hands rustdoc `@path`.
var ssot2NativeBLongFlag = strings.Repeat("a", 1200000)

// ssot2NativeBQuiet keeps the long flag out of a failure message.
func ssot2NativeBQuiet(s string) string {
	return strings.ReplaceAll(s, ssot2NativeBLongFlag, "<the long flag>")
}

// ssot2NativeBTomlLiteral is a path or word as a TOML literal string, which takes a Windows backslash as it is.
func ssot2NativeBTomlLiteral(s string) string { return "'" + s + "'" }

// L149: Cargo made a response file for a long rustdoc line and the stand-in ran its first word as a program. The first
// round pinned the stand-in with a response file it wrote by hand; this is the file Cargo itself makes. Cargo's own
// debug log says when it makes one, so the test sees the file made, not assumed (on Windows every wide crate's line
// passes the limit; here one flag makes it pass the limit on every host). What the file holds is held to the rules
// of the same words on the command line: documentation into the gate's target folder is built, and a profile the gate
// never builds, or a folder outside both, is refused with its own sentence and nothing is written there.
func TestL149ARealCargoResponseFileIsReadAndHeldToTheRules(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("cargo is needed to make a real response file: %v", err)
	}
	b := newBox(t)
	ssotNativeBInstall(t, b)
	b.env["CARGO_LOG"] = "cargo_util::process_builder=debug"
	b.write("Cargo.toml", "[package]\nname = \"small\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "/// one\npub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	config := func(more ...string) {
		flags := []string{`"--cfg"`, `"` + ssot2NativeBLongFlag + `"`}
		for _, m := range more {
			flags = append(flags, ssot2NativeBTomlLiteral(m))
		}
		b.write(".cargo/config.toml", "[build]\nrustdocflags = ["+strings.Join(flags, ", ")+"]\n")
	}
	plan := func(step string) {
		b.writeConfig(map[string]any{
			"env":    []string{"CARGO_LOG"},
			"checks": []any{map[string]any{"id": "ok", "cmd": stepCmd("pass"), "reads": []any{"Cargo.toml"}}},
			"workspaces": []any{map[string]any{"id": "main", "dir": ".", "reads": []any{"Cargo.toml", "Cargo.lock", "src", ".cargo"},
				"b": []any{step}}},
		})
	}
	plan(stepCmd("pass"))
	b.commit("a first step, to learn the gate's target folder")
	b.startServices()
	code, first := ssotNativeBAttempt(t, b)
	target, _ := first["target"].(string)
	if code != 0 || first["status"] != "pass" || target == "" {
		t.Fatalf("the first job: %d %v", code, first)
	}
	stepLog := func(result map[string]any) string {
		steps, _ := result["steps"].([]any)
		raw, _ := os.ReadFile(fmt.Sprint(steps[len(steps)-1].(map[string]any)["log"]))
		return string(raw)
	}
	made := regexp.MustCompile(`created argfile at \S*cargo-argfile\S* for ` + "`" + `\S*gate-rustc(\.exe)? `)

	// Good control: documentation into the target folder, from the real rustdoc, by way of Cargo's own response file.
	plan("cargo doc --locked --offline --release --no-deps")
	config()
	b.commit("documentation with a line too long to be a command line")
	code, ok := ssotNativeBAttempt(t, b)
	if code != 0 || ok["status"] != "pass" || !made.MatchString(stepLog(ok)) {
		t.Fatalf("documentation by way of Cargo's response file: %d %v made=%v\n%s", code, ok["status"], made.MatchString(stepLog(ok)), ssot2NativeBQuiet(ssotNativeBLastTail(ok)))
	}
	if !exists(filepath.Join(target, "doc", "small", "index.html")) {
		t.Fatalf("the real rustdoc did not run on the file Cargo made: no documentation under %s", filepath.Join(target, "doc"))
	}

	// Defect arms: the same real Cargo and the same file; the one flag that is added is the only fault.
	for _, arm := range []struct{ name, out, said string }{
		{"a profile the gate never builds", filepath.Join(target, "debug", "deps"), "only the release profile is built, and this compile is in the 'debug' profile"},
		{"a folder outside the gate's", filepath.Join(b.tmp, "elsewhere", "doc"), "this documentation is written outside the gate's target and build folders"},
	} {
		config("-o", arm.out)
		b.commit("documentation into " + arm.name)
		code, bad := ssotNativeBAttempt(t, b)
		if code != 1 || bad["status"] != "fail" || !strings.Contains(ssotNativeBLastTail(bad), "compiler admission refused during this step: "+arm.said) || !made.MatchString(stepLog(bad)) {
			t.Fatalf("%s: %d %v made=%v\n%s", arm.name, code, bad["status"], made.MatchString(stepLog(bad)), ssot2NativeBQuiet(ssotNativeBLastTail(bad)))
		}
		if exists(arm.out) {
			t.Fatalf("%s: the call was passed on and wrote %s", arm.name, arm.out)
		}
	}
}

// ssot2NativeBGit runs git in dir with an identity of its own and no configuration of the machine's.
func ssot2NativeBGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "user.name=E2E", "-c", "user.email=e2e@orthic.local", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ssot2NativeBCopyTree copies the files of a folder that a gate build needs (its Go sources, its module file and its
// internal packages), not its tests, its test folders or what is built.
func ssot2NativeBCopyTree(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		src, dst := filepath.Join(from, name), filepath.Join(to, name)
		switch {
		case e.IsDir() && name == "internal":
			if err := os.MkdirAll(dst, 0o755); err != nil {
				t.Fatal(err)
			}
			ssot2NativeBCopyAll(t, src, dst)
		case !e.IsDir() && (name == "go.mod" || (strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"))):
			raw, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func ssot2NativeBCopyAll(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		if e.IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				t.Fatal(err)
			}
			ssot2NativeBCopyAll(t, src, dst)
			continue
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// L149 (build record, f7d2e1a): a gate built in a checkout said "with changes not committed" with no tracked file
// changed, because every agent checkout has .legion/, .rightkit/, node_modules/ and target/ untracked at its root and
// Go marks a build modified when git sees untracked files. The repository's own .gitignore is what stops it. This
// builds the real gate from a committed copy of its sources and that real .gitignore, with those four folders
// untracked at the root, and asks the built program its version: the commit and nothing after it. The same tree
// with an untracked file inside the gate's own folder, which could be compiled into it, still says it.
func TestL149ABuildInACheckoutWithToolFoldersAtItsRootNamesItsCommitOnly(t *testing.T) {
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	rule, err := os.ReadFile(filepath.Join(srcDir, "..", "..", ".gitignore"))
	if err != nil {
		t.Fatalf("the repository's .gitignore is the rule under test and cannot be read: %v", err)
	}
	tmp, err := os.MkdirTemp("", "gate-e2e-record-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	built := func(root string) string {
		out := filepath.Join(tmp, filepath.Base(root)+"-gate"+exeExt)
		c := exec.Command("go", "build", "-trimpath", "-buildvcs=true", "-o", out, ".")
		c.Dir = filepath.Join(root, "qualification-gate", "src")
		c.Env = append(os.Environ(), "GOFLAGS=")
		if raw, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go build in %s: %v\n%s", c.Dir, err, raw)
		}
		v := exec.Command(out, "version")
		raw, err := v.Output()
		if err != nil {
			t.Fatalf("%s version: %v", out, err)
		}
		return strings.TrimSpace(string(raw))
	}
	checkout := func(name string, gitignore []byte) (root, head string) {
		root = filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(root, "qualification-gate", "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		ssot2NativeBCopyTree(t, srcDir, filepath.Join(root, "qualification-gate", "src"))
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), gitignore, 0o644); err != nil {
			t.Fatal(err)
		}
		ssot2NativeBGit(t, root, "init", "-q")
		ssot2NativeBGit(t, root, "add", "-A")
		ssot2NativeBGit(t, root, "commit", "-q", "-m", "the gate")
		head = ssot2NativeBGit(t, root, "rev-parse", "HEAD")
		// What an agent's checkout writes at its root.
		for _, folder := range []string{".legion", ".rightkit", "node_modules", "target"} {
			if err := os.MkdirAll(filepath.Join(root, folder, "inner"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, folder, "inner", "file"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if status := ssot2NativeBGit(t, root, "status", "--porcelain", "--untracked-files=no"); status != "" {
			t.Fatalf("the committed copy has tracked changes: %q", status)
		}
		return root, head
	}

	// Good control: the real .gitignore; the four folders are untracked and the build says its commit and no more.
	good, head := checkout("good", rule)
	if said := built(good); said != "simple-gate 0.5.0 "+head {
		t.Fatalf("a build with only tool folders untracked at the root said %q, want %q", said, "simple-gate 0.5.0 "+head)
	}
	// The rule is anchored to the root: a stray file in the gate's own folder is compiled in, so it still marks the build.
	if err := os.WriteFile(filepath.Join(good, "qualification-gate", "src", "stray.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if said := built(good); said != "simple-gate 0.5.0 "+head+" with changes not committed" {
		t.Fatalf("a build with an untracked file in the gate's own folder said %q", said)
	}

	// Defect arm: the repository as it was before f7d2e1a, without the four root lines the fix added.
	var before []string
	for _, line := range strings.Split(string(rule), "\n") {
		switch strings.TrimSpace(line) {
		case "/.legion/", "/.rightkit/", "/node_modules/", "/target/":
		default:
			before = append(before, line)
		}
	}
	if len(before) >= len(strings.Split(string(rule), "\n")) {
		t.Fatalf("the repository's .gitignore no longer names the root tool folders it must hide")
	}
	bad, badHead := checkout("before", []byte(strings.Join(before, "\n")))
	if said := built(bad); said != "simple-gate 0.5.0 "+badHead+" with changes not committed" {
		t.Fatalf("the control did not bring the recorded fault back: the build said %q", said)
	}
}

// ssot2NativeBStandardFiles is a committed app that meets the standard: a Cargo workspace of two crates, one a path
// dependency of the other, a release profile with its one setting, the pinned toolchain, and a step list that reads
// what it compiles, compiles `--release --locked`, lints and compiles its tests, and runs them.
func ssot2NativeBStandardFiles() map[string]string {
	return map[string]string{
		"Cargo.toml":          "[workspace]\nmembers = [\"app\", \"shared\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n",
		"app/Cargo.toml":      "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nshared = { path = \"../shared\" }\n",
		"app/src/main.rs":     "fn main() {\n    println!(\"{}\", shared::one());\n}\n",
		"shared/Cargo.toml":   "[package]\nname = \"shared\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"shared/src/lib.rs":   "pub fn one() -> u32 {\n    1\n}\n",
		"Cargo.lock":          "# This file is automatically @generated by Cargo.\n# It is not intended for manual editing.\nversion = 4\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"shared\",\n]\n\n[[package]]\nname = \"shared\"\nversion = \"0.1.0\"\n",
		"rust-toolchain.toml": "[toolchain]\nchannel = \"1.100.1\"\nprofile = \"minimal\"\ncomponents = [\"rustfmt\", \"clippy\"]\n",
		"gate.json": ssot2NativeBStandardPlan(`"reads": ["Cargo.toml", "Cargo.lock", "app", "shared", "rust-toolchain.toml"]`,
			`"cargo clippy --workspace --locked --release -- -D warnings", "cargo test --workspace --locked --release --no-run"`,
			`"cargo build --workspace --locked --release"`, ""),
	}
}

func ssot2NativeBStandardPlan(reads, b, build, extra string) string {
	return "{\n  \"checks\": [{\"id\": \"standard\", \"standard\": true}],\n  \"workspaces\": [{\"id\": \"main\", \"dir\": \".\", " + reads + ",\n" + extra +
		"    \"b\": [" + b + "],\n    \"build\": [{\"cmd\": " + build + ", \"outputs\": [\"release/app\"]}],\n    \"tests\": [\"cargo test --workspace --locked --release\"]}]\n}\n"
}

// ssot2NativeBStandardRun commits the files as a repository of their own and runs the real standard checker over it:
// its exit code and every line it says.
func ssot2NativeBStandardRun(t *testing.T, checker, dir string, files map[string]string) (int, []string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ssot2NativeBGit(t, dir, "init", "-q")
	for rel, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ssot2NativeBGit(t, dir, "add", "-A")
	ssot2NativeBGit(t, dir, "commit", "-q", "-m", "the app")
	c := exec.Command(checker, dir)
	out, err := c.Output()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("%s: %v", checker, err)
		}
		code = ee.ExitCode()
	}
	return code, strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n")), "\n")
}

// L167: two standard findings overlapped, so a mutation that removed one of them survived: the other still failed the
// test. The real standard checker is run over an app that meets it, then over copies with one fault each, and what it
// says is asserted whole: the lines, their rules and their count. A fault is said once, under its own rule, and no
// other rule says anything for it; the rule that takes two words for one table says each of them. A finding that
// repeated another, or came from another rule, would change the list.
func TestL167EachStandardRuleSaysItsOwnFindingsForItsOwnFaultAndNothingElse(t *testing.T) {
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := os.MkdirTemp("", "gate-e2e-standard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	checker := filepath.Join(tmp, "gate-standard"+exeExt)
	build := exec.Command("go", "build", "-trimpath", "-o", checker, "./standard")
	build.Dir, build.Env = srcDir, append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the standard checker: %v\n%s", err, raw)
	}

	// Good control: the app that meets the standard is met, with nothing else said.
	if code, said := ssot2NativeBStandardRun(t, checker, filepath.Join(tmp, "met"), ssot2NativeBStandardFiles()); code != 0 || strings.Join(said, "\n") != "app standard: met" {
		t.Fatalf("an app that meets the standard: exit %d: %q", code, said)
	}

	plan := func(reads, b, build, extra string) map[string]string {
		files := ssot2NativeBStandardFiles()
		files["gate.json"] = ssot2NativeBStandardPlan(reads, b, build, extra)
		return files
	}
	const (
		goodReads = `"reads": ["Cargo.toml", "Cargo.lock", "app", "shared", "rust-toolchain.toml"]`
		goodB     = `"cargo clippy --workspace --locked --release -- -D warnings", "cargo test --workspace --locked --release --no-run"`
		goodBuild = `"cargo build --workspace --locked --release"`
	)
	faults := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"a path dependency the workspace's reads do not name",
			plan(`"reads": ["Cargo.toml", "Cargo.lock", "app", "rust-toolchain.toml"]`, goodB, goodBuild, ""),
			[]string{"S1 workspace main compiles shared, and its 'reads' do not name it"}},
		{"reads that are the whole repository",
			plan(`"reads": ["."]`, goodB, goodBuild, ""),
			[]string{"S1 workspace main: 'reads' must name what it reads, and not the whole repository"}},
		{"a compile that is not --release --locked",
			plan(goodReads, goodB, `"cargo build --workspace --locked"`, ""),
			[]string{`S4 workspace main: "cargo build --workspace --locked" must be --release --locked`}},
		{"every feature turned on",
			plan(goodReads, `"cargo clippy --workspace --locked --release --all-features -- -D warnings", "cargo test --workspace --locked --release --no-run"`, goodBuild, ""),
			[]string{`P4 workspace main: "cargo clippy --workspace --locked --release --all-features -- -D warnings" compiles with --all-features; name the features it needs`}},
		{"no lint and test compile in b",
			plan(goodReads, `"cargo clippy --workspace --locked --release -- -D warnings"`, goodBuild, ""),
			[]string{"S5 workspace main: 'b' lints and compiles the tests, and 'tests' runs them (a lint, a `cargo test --no-run`, a tests step; \"tests\": [] for tests that run only against the installed app)"}},
		{"a setup step that declares neither reads nor outputs",
			plan(goodReads, goodB, goodBuild, "    \"setup\": [\"node prepare.mjs\"],\n"),
			[]string{`S2 workspace main: setup step "node prepare.mjs" declares no 'reads' of its own`, `S2 workspace main: setup step "node prepare.mjs" declares no 'outputs'`}},
	}
	withFile := func(name, text string) map[string]string {
		files := ssot2NativeBStandardFiles()
		files[name] = text
		return files
	}
	withoutFile := func(name string) map[string]string {
		files := ssot2NativeBStandardFiles()
		delete(files, name)
		return files
	}
	faults = append(faults, []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"a release profile that sets strip to something else (two words for one table)",
			withFile("Cargo.toml", strings.Replace(ssot2NativeBStandardFiles()["Cargo.toml"], `strip = "symbols"`, `strip = "none"`, 1)),
			[]string{`P1 Cargo.toml: [profile.release] sets strip = "none"; the standard is ` + "`[profile.release]`" + ` with strip = "symbols" and nothing else`,
				"P1 Cargo.toml has no `[profile.release]` with strip = \"symbols\": every workspace of every app has it"}},
		{"a toolchain that is not the one every app pins",
			withFile("rust-toolchain.toml", strings.Replace(ssot2NativeBStandardFiles()["rust-toolchain.toml"], "1.100.1", "1.99.0", 1)),
			[]string{`P2 rust-toolchain.toml pins "1.99.0": every app pins 1.100.1`}},
		{"no Cargo.lock committed", withoutFile("Cargo.lock"),
			[]string{"R1 workspace main: no Cargo.lock committed in its folder"}},
	}...)
	for i, f := range faults {
		// A folder per fault, named by its place in the list: a name built from the fault's words can end in a space,
		// which Windows refuses as a folder name.
		code, said := ssot2NativeBStandardRun(t, checker, filepath.Join(tmp, fmt.Sprintf("fault-%02d", i)), f.files)
		want := append(append([]string{}, f.want...), fmt.Sprintf("app standard: %d rule(s) broken", len(f.want)))
		if code != 1 || strings.Join(said, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: exit %d\nsaid:\n%s\nwant:\n%s", f.name, code, strings.Join(said, "\n"), strings.Join(want, "\n"))
		}
	}
}
