package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gate/internal/discover"
)

const stdProfileTable = "\n[profile.release]\nstrip = \"symbols\"\n"

const stdLock = "version = 4\n\n[[package]]\nname = \"core_types\"\nversion = \"0.1.0\"\n\n" +
	"[[package]]\nname = \"serde\"\nversion = \"1.0.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n"

// stdApp is an app laid out as the standard says: one Cargo workspace with its lock, profile and toolchain pin.
func stdApp(t *testing.T) *testRepo {
	t.Helper()
	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	r.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+stdProfileTable)
	r.write("app/Cargo.lock", stdLock)
	r.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("app/crates/core/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	r.write(".gate.toml", `[workspace.app]
dir = "app"
b = ["cargo clippy --workspace --locked --release", "cargo test --workspace --locked --release --no-run"]
build = ["cargo build --workspace --locked --release"]
tests = ["cargo test --workspace --locked --release"]
`)
	return r
}

// add appends text to a file of the folder.
func (r *testRepo) add(rel, text string) {
	body, _ := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(rel)))
	r.write(rel, string(body)+text)
}

// stdBroken is the rules the standard names for the commit of what is now in the folder, each once.
func stdBroken(t *testing.T, r *testRepo) (string, []string) {
	t.Helper()
	var lines []string
	var err error
	if len(r.edits) == 0 {
		lines, err = standardCommit(r.dir, r.commit())
	} else {
		lines, err = standardOnEditedPlan(r)
	}
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]bool{}
	for _, line := range lines {
		rules[strings.Fields(line)[0]] = true
	}
	var out []string
	for rule := range rules {
		out = append(out, rule)
	}
	sort.Strings(out)
	return fmt.Sprint(out), lines
}

// standardOnEditedPlan runs the standard on the step list the commit resolves to, after r.edits: the rules judge
// a plan a .gate.toml cannot write (a lock check of its own, an env the gate refuses).
func standardOnEditedPlan(r *testRepo) ([]string, error) {
	files, blobs, err := commitFiles(r.dir, r.commit())
	if err != nil {
		return nil, err
	}
	reader := &blobReader{repo: r.dir, blobs: blobs}
	defer reader.close()
	plan, source, _, err := discover.Discover(files, reader.read)
	if err != nil {
		return nil, err
	}
	for _, e := range r.edits {
		if !strings.Contains(plan, e[0]) {
			return nil, fmt.Errorf("the step list has no %q: %s", e[0], plan)
		}
		plan = strings.Replace(plan, e[0], e[1], 1)
	}
	return standardRulesOnPlan(realPath(r.dir), files, reader.read, source, plan)
}

func stdExpect(t *testing.T, r *testRepo, want, when string) {
	t.Helper()
	if got, lines := stdBroken(t, r); got != want {
		t.Fatalf("%s: the standard names %s, wanted %s\n%s", when, got, want, strings.Join(lines, "\n"))
	}
}

// rustright#35: a workspace member's folder is removed and its package stays in Cargo.lock. `cargo metadata
// --locked` can still pass, so the standard reads the lock itself.
func TestStandardOrphanedLockMember_Issue35(t *testing.T) {
	r := stdApp(t)
	stdExpect(t, r, "[]", "a lock that lists the commit's own packages")
	r.write("app/Cargo.lock", stdLock+"\n[[package]]\nname = \"removed_member\"\nversion = \"0.1.0\"\ndependencies = [\n \"serde\",\n]\n")
	got, lines := stdBroken(t, r)
	want := "R1 app/Cargo.lock: orphaned local package removed_member remains in Cargo.lock after its Cargo.toml was removed; refresh Cargo.lock"
	if got != "[R1]" || len(lines) != 1 || lines[0] != want {
		t.Fatalf("an orphaned lock entry: %s\n%s", got, strings.Join(lines, "\n"))
	}
	// a fixture's manifest is no member of the app: its name does not account for the entry
	r.write("app/testdata/old/Cargo.toml", "[package]\nname = \"removed_member\"\nversion = \"0.1.0\"\n")
	stdExpect(t, r, "[R1]", "the name only in a fixture's manifest")
	// a patched crate the workspace reaches by path is the commit's own, in vendor/ too (RightKit's citationberg)
	r.write("app/vendor/removed_member/Cargo.toml", "[package]\nname = \"removed_member\"\nversion = \"0.1.0\"\n")
	stdExpect(t, r, "[R1]", "a vendored manifest nothing names")
	r.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+stdProfileTable+"\n[patch.crates-io]\nremoved_member = { path = \"vendor/removed_member\" }\n")
	stdExpect(t, r, "[]", "a vendored crate the workspace patches in by path")
	_ = os.RemoveAll(filepath.Join(r.dir, "app/vendor"))
	r.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+stdProfileTable)
	r.write("app/crates/removed/Cargo.toml", "[package]\nname = \"removed_member\"\nversion = \"0.1.0\"\n")
	stdExpect(t, r, "[]", "the member's manifest committed again")
	// a path that leaves the repository names packages the commit cannot show: nothing is guessed
	_ = os.RemoveAll(filepath.Join(r.dir, "app/crates/removed"))
	r.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\n\n[dependencies]\nremoved_member = { path = \"../../../../beside\" }\n")
	stdExpect(t, r, "[]", "a path dependency outside the repository")
}

// The standard is a preflight row the gate runs itself: no program, no floor.json, on the commit.
func TestStandardRulesAreACheckRow(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := stdApp(t)
	r.write(".gate.toml", "exclude = [\"app\"]\n[[check]]\nid = \"ok\"\ncmd = \"echo ok\"\nreads = [\"app\"]\n")
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.99.0\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	sha := ""
	row := func() (M, string) {
		t.Helper()
		cfg, _, err := resolveConfig(r.dir, sha)
		if err != nil {
			t.Fatal(err)
		}
		rkey, _ := repoKey(r.dir)
		got, err := classARun(r.dir, sha, cfg, nil, false, rkey, t.TempDir(), now()+120)
		if err != nil {
			t.Fatal(err)
		}
		first := objs(got["checks"])[0]
		return first, str(got, "status")
	}
	sha = r.commit()
	first, status := row()
	if str(first, "id") != "standard" || str(first, "status") != "fail" || status != "fail" || !strings.Contains(readText(str(first, "log")), "P2 rust-toolchain.toml pins") {
		t.Fatalf("a broken rule did not fail the standard row: %v", first)
	}
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	sha = r.commit()
	if first, status = row(); str(first, "status") != "pass" || status != "pass" || !strings.Contains(readText(str(first, "log")), "app standard: met") {
		t.Fatalf("the standard row on a commit that meets it: %v %s", first, status)
	}
	if first, _ = row(); str(first, "status") != "cached" {
		t.Fatalf("the same commit ran the standard again: %v", first)
	}
	if isFile(p("floor.json")) {
		t.Fatal("a floor.json was written")
	}
}

func TestStandardRepositoryRules(t *testing.T) {
	steps := func(r *testRepo, from, to string) { r.edits = append(r.edits, [2]string{from, to}) }
	for _, row := range []struct {
		when, want string
		change     func(r *testRepo)
	}{
		{"an app laid out as the standard says", "[]", func(r *testRepo) {}},
		{"no release profile", "[P1]", func(r *testRepo) { r.write("app/Cargo.toml", "[workspace]\nmembers = [\"crates/core\"]\n") }},
		{"a setting of its own in the release profile", "[P1]", func(r *testRepo) {
			r.write("app/Cargo.toml", "[workspace]\nmembers = [\"crates/core\"]\n"+stdProfileTable+"lto = true\n")
		}},
		{"a dev profile", "[P5]", func(r *testRepo) {
			r.write("app/Cargo.toml", "[workspace]\nmembers = [\"crates/core\"]\n"+stdProfileTable+"\n[profile.dev]\nopt-level = 1\n")
		}},
		{"another toolchain", "[P2]", func(r *testRepo) {
			r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"stable\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
		}},
		{"no clippy component", "[P2]", func(r *testRepo) {
			r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\"]\n")
		}},
		{"no toolchain file", "[P2]", func(r *testRepo) { _ = os.Remove(filepath.Join(r.dir, "rust-toolchain.toml")) }},
		{"a registry vendored in the repository", "[P3]", func(r *testRepo) { r.write(".cargo/config.toml", "[source.vendored]\ndirectory = \"vendored\"\n") }},
		{"a registry beside the repository", "[]", func(r *testRepo) { r.write(".cargo/config.toml", "[source.vendored]\ndirectory = \"../beside\"\n") }},
		{"--all-features", "[P4]", func(r *testRepo) { steps(r, "cargo build --workspace", "cargo build --all-features --workspace") }},
		{"flags in Cargo's configuration", "[P6]", func(r *testRepo) {
			r.write("app/.cargo/config.toml", "[build]\nrustflags = [\"-Ctarget-cpu=native\"]\n")
		}},
		{"no lock file", "[R1]", func(r *testRepo) { _ = os.Remove(filepath.Join(r.dir, "app/Cargo.lock")) }},
		{"a lock check with --no-deps", "[R1]", func(r *testRepo) { steps(r, "--locked --offline --format-version 1", "--locked --offline --no-deps") }},
		{"a lock check that is not offline", "[R1]", func(r *testRepo) { steps(r, "--locked --offline --format-version 1", "--locked --format-version 1") }},
		{"a frozen lock check", "[]", func(r *testRepo) { steps(r, "--locked --offline --format-version 1", "--frozen --format-version 1") }},
		{"a script that looks in target/release", "[R3]", func(r *testRepo) { r.write("scripts/pack.sh", "cp app/target/release/app dist/\n") }},
		{"target/release in a comment, a test and a fixture", "[]", func(r *testRepo) {
			r.write("scripts/pack.sh", "# not app/target/release/app\n")
			r.write("scripts/tests/pack.sh", "cp app/target/release/app dist/\n")
			r.write("testdata/pack.sh", "cp app/target/release/app dist/\n")
		}},
		{"a build script that watches the commit", "[B1]", func(r *testRepo) {
			r.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=../../../.git/HEAD\");\n}\n")
		}},
		{"a build script that downloads", "[B2]", func(r *testRepo) {
			r.write("app/crates/core/build.rs", "fn main() {\n    let _ = ureq::get(\"https://example.org\").call();\n}\n")
		}},
		{"a build script that writes into the source", "[B2]", func(r *testRepo) {
			r.write("app/crates/core/build.rs", "fn main() {\n    std::fs::write(\"src/made.rs\", \"\").unwrap();\n}\n")
		}},
		{"a build script that watches a file nobody has", "[B2]", func(r *testRepo) {
			r.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=gone.txt\");\n}\n")
		}},
		{"a build script that watches itself and writes to OUT_DIR", "[]", func(r *testRepo) {
			r.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n    std::fs::write(std::env::var(\"OUT_DIR\").unwrap() + \"/a\", \"\").unwrap();\n}\n")
		}},
		{"sccache in a workflow", "[W1]", func(r *testRepo) {
			r.write(".github/workflows/other.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - uses: mozilla-actions/sccache-action@v1\n")
		}},
		{"a wrapper in the step list", "[W1]", func(r *testRepo) { steps(r, `"workspaces"`, `"env": ["RUSTC_WRAPPER"], "workspaces"`) }},
		{"a wrapper in Cargo's configuration", "[W1]", func(r *testRepo) { r.write(".cargo/config.toml", "[build]\nrustc-wrapper = \"sccache\"\n") }},
		{"a script that signs with signtool", "[R4]", func(r *testRepo) { r.write("scripts/sign.ps1", "signtool sign /fd SHA256 app.exe\n") }},
		{"a workflow that notarizes and builds a disk image", "[R4]", func(r *testRepo) {
			r.write(".github/workflows/release.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - run: xcrun notarytool submit app.dmg\n      - run: hdiutil create app.dmg\n")
		}},
		{"an installer built with makensis", "[R4]", func(r *testRepo) { r.write("scripts/installer.mjs", "spawnSync(\"makensis\", [\"app.nsi\"]);\n") }},
		{"signing words in documents, tests, fixtures and comments", "[]", func(r *testRepo) {
			r.write("docs/release.sh", "signtool sign app.exe\n")
			r.write("scripts/sign.test.mjs", "spawnSync(\"signtool\", []);\n")
			r.write("fixtures/sign.sh", "xcrun notarytool submit app.dmg\n")
			r.write("scripts/release.sh", "# signtool is run by @rightkit/release\npnpm exec right-release build\n")
		}},
		{"RightKit itself, the home of the signing code and release-identity crate", "[]", func(r *testRepo) {
			r.write("packages/release/release.mjs", "export {};\n")
			r.write("scripts/sign.ps1", "signtool sign /fd SHA256 app.exe\n")
			r.write("crates/rightkit-context-runtime/build.rs", readText(filepath.Join("testdata", "reviewed-build-script.txt")))
		}},
		{"Legion's three tracked pre-0.6.104 signing scripts, but not a fourth", "[R4]", func(r *testRepo) {
			r.write("cmd/legion/main.go", "package main\n")
			r.write(".github/workflows/go.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - run: xcrun notarytool submit a.zip\n")
			r.write("scripts/ci/sign_macos.sh", "xcrun notarytool submit a.zip\n")
			r.write("scripts/ci/sign_windows.ps1", "Azure.CodeSigning\n")
			r.write("scripts/ci/extra_bespoke.sh", "hdiutil create extra.dmg\n")
		}},
		{"the gate's own repository", "[]", func(r *testRepo) {
			r.write("qualification-gate/src/main.go", "package main\n")
			r.write("scripts/sign.sh", "xcrun notarytool submit gate.zip\n")
		}},
		{"an app .gate.toml that packages with @rightkit/release", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "package = [\n  { cmd = \"pnpm exec right-release package --config right-release.config.mjs --platform mac\", systems = [\"macos\"] },\n]\n")
		}},
		{"an app .gate.toml that declares a package step", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "package = [{ cmd = \"pnpm --dir ../.. run gate-package-win\", systems = [\"windows\"] }]\n")
		}},
		{"an app .gate.toml with extra_package", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "extra_package = [\"x\"]\n")
		}},
		{"an app on @rightkit/release 0.6.118 that declares a package step", "[]", func(r *testRepo) {
			r.write("right-release.config.mjs", "export default {}\n")
			r.write("package.json", `{"devDependencies":{"@rightkit/release":"0.6.118"}}`+"\n")
			r.add(".gate.toml", "package = [{ cmd = \"pnpm exec right-release package --platform win\", systems = [\"windows\"] }]\n")
		}},
		{"the gate's own repository declaring a package step", "[]", func(r *testRepo) {
			r.write("qualification-gate/src/main.go", "package main\n")
			r.add(".gate.toml", "package = [{ cmd = \"pnpm --dir ../.. run gate-package-win\", systems = [\"windows\"] }]\n")
		}},
		{"an app .gate.toml that builds release journeys", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "extra_build = [\n  { systems = [\"macos\"], cmd = \"node ../node_modules/@rightkit/release/cli/right-release.mjs journeys-build --id J-017\", outputs = [\"journeys/J-017\"] },\n]\n")
		}},
		{"an app .gate.toml that declares a [[workspace.app.package]] table", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "[[workspace.app.package]]\ncmd = \"pnpm --dir ../.. run gate-package-win\"\n")
		}},
		{"an app .gate.toml whose command has a # in quotes before right-release", "[R5]", func(r *testRepo) {
			r.add(".gate.toml", "extra_build = [\"echo '#1' && pnpm exec right-release package\"]\n")
		}},
		{"an app .gate.toml that only reads right-release.config.mjs", "[]", func(r *testRepo) {
			r.write("right-release.config.mjs", "export default {}\n")
			r.add(".gate.toml", "extra_reads = [\"right-release.config.mjs\"]\n[[check]]\nid = \"cfg\"\ncmd = \"node check.mjs\"\nreads = [\"right-release.config.mjs\"]\n")
		}},
		{"a .gate.toml comment that mentions right-release", "[]", func(r *testRepo) {
			r.add(".gate.toml", "# packaging is right-release's, derived by the gate\n")
		}},
		// the declaration rules went with the second program: reads and repeated compiles are not judged. A debug compile is, since L163's test came back.
		{"no reads, a debug compile and cargo check beside clippy", "[P6]", func(r *testRepo) {
			r.write(".gate.toml", "[[check]]\nid = \"fmt\"\ncmd = \"cargo fmt --check\"\n[workspace.app]\ndir = \"app\"\nb = [\"cargo check\", \"cargo clippy\"]\nbuild = [\"cargo build\"]\n")
		}},
		{"a fixture's manifest, toolchain and configuration", "[]", func(r *testRepo) {
			r.write("testdata/app/Cargo.toml", "[package]\nname = \"fixture\"\n\n[profile.dev]\nopt-level = 3\n")
			r.write("testdata/app/rust-toolchain.toml", "[toolchain]\nchannel = \"nightly\"\n")
			r.write("testdata/app/.cargo/config.toml", "[build]\nrustflags = [\"-g\"]\nrustc-wrapper = \"sccache\"\n")
			r.write("testdata/app/Cargo.lock", "version = 4\n\n[[package]]\nname = \"gone\"\nversion = \"0.1.0\"\n")
		}},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			t.Parallel()
			r := stdApp(t)
			if row.want == "[R5]" { // R5 holds for an app on @rightkit/release 0.6.120 or later, whose config the gate derives from
				r.write("right-release.config.mjs", "export default {}\n")
				r.write("package.json", `{"devDependencies":{"@rightkit/release":"0.6.120-rc.5"}}`+"\n")
			}
			row.change(r)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

func TestStandardNoStepListAndNoRust(t *testing.T) {
	r := newRepo(t)
	r.write("README.md", "nothing to build\n")
	stdExpect(t, r, "[]", "a repository with no step list and no Rust")
	r.write("scripts/sign.sh", "hdiutil create app.dmg\n")
	stdExpect(t, r, "[R4]", "a bespoke installer in a repository with no step list")
}

// RightKit may pack its own Node libraries after removing the Node release tool.
// Apps in the same checkout must still use the shared release tools.
func TestStandardRightKitNativeReleaseOwner(t *testing.T) {
	for _, tc := range []struct{ title, want string }{
		{"native release tools", "[]"},
		{"unrelated app", "[R4 R5]"},
		{"app with only the crate", "[R4 R5]"},
		{"another module at the same path", "[R4 R5]"},
		{"unrelated app in the same repository", "[R4 R5]"},
		{"extra packaging command in an owned package", "[R5]"},
		{"app pretending to be a library", "[R5]"},
		{"extra signing script in CI", "[R4]"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			r := stdApp(t)
			r.write("right-release.config.mjs", "export default {}\n")
			r.write("package.json", `{"devDependencies":{"@rightkit/release":"0.6.120-rc.5"}}`+"\n")
			r.write("packages/ci/package.json", `{"name":"@rightkit/ci","version":"1.0.0"}`)
			r.write("packages/ci/manifest.mjs", "const signer = 'Azure.CodeSigning.Dlib.dll'\n")
			r.write("packages/logs/package.json", `{"name":"@rightkit/logs","version":"1.0.0"}`)
			r.write("crates/rightkit-ownership/Cargo.toml", "[package]\nname = \"rightkit-ownership\"\nversion = \"1.0.0\"\n")
			for _, tool := range []string{"right-stage", "right-publish"} {
				if tc.title != "app with only the crate" {
					r.write(tool+"/go.mod", "module github.com/bogusyogi/rightkit/"+tool+"\n\ngo 1.27.5\n")
				}
			}
			cmd := `pnpm pack --out "$GATE_TARGET_DIR/rightkit-logs.tgz"`
			switch tc.title {
			case "unrelated app":
				r.write("crates/rightkit-ownership/Cargo.toml", "[package]\nname = \"other\"\nversion = \"1.0.0\"\n")
			case "another module at the same path":
				r.write("right-stage/go.mod", "module example.org/app\n\ngo 1.27.5\n")
			case "unrelated app in the same repository":
				r.write("scripts/sign.ps1", "signtool sign app.exe\n")
				r.add(".gate.toml", "package = [\"pnpm pack\"]\n")
			case "extra packaging command in an owned package":
				cmd += " && pnpm pack"
			case "app pretending to be a library":
				r.write("packages/logs/package.json", `{"name":"@example/logs","version":"1.0.0"}`)
			case "extra signing script in CI":
				r.write("packages/ci/extra.ps1", "signtool sign app.exe\n")
			}
			r.add(".gate.toml", `
[workspace.logs]
kind = "node"
dir = "packages/logs"
build = ["pnpm run build"]
package = [{cmd = '`+cmd+`', outputs = ["rightkit-logs.tgz"]}]
`)
			stdExpect(t, r, tc.want, tc.title)
		})
	}
}

func TestStandardCommandReadsTheTrackedFilesAsTheyAre(t *testing.T) {
	r := stdApp(t)
	r.commit()
	if code := cmdStandard([]string{r.dir}); code != exitOK {
		t.Fatalf("an app that meets the standard: exit %d", code)
	}
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"stable\"\n") // not committed yet
	if code := cmdStandard([]string{filepath.Join(r.dir, "app")}); code != exitFailed {
		t.Fatalf("a broken rule in the working files: exit %d", code)
	}
	if code := cmdStandard([]string{t.TempDir()}); code != exitUsage {
		t.Fatalf("a folder that is no repository: exit %d", code)
	}
}
