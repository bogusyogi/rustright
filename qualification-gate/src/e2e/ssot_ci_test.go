package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The cache fields RightKit's rendered workflow saves and restores: every one is a path `gate paths --json` reports.
// A restore of exactly these onto a runner with an empty gate home is what a hosted cache hit does.
var ssotCiCacheFields = []string{"cache_dir", "artifacts_dir", "builds_dir", "build_dir", "local_identities_file", "unit_use_dir"}

func ssotCiNeedCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("this test compiles a real crate and needs cargo on PATH: %v", err)
	}
}

// ssotCiReported is what `gate paths --json` says, which is all the hosted workflow is allowed to cache.
func ssotCiReported(b *envBox) map[string]string {
	b.t.Helper()
	code, out, errOut := b.gate("paths", "--json")
	var layout map[string]string
	if code != 0 || json.Unmarshal([]byte(out), &layout) != nil {
		b.t.Fatalf("gate paths --json: %d %s %s", code, out, errOut)
	}
	for _, field := range append([]string{"shared_root"}, ssotCiCacheFields...) {
		if !filepath.IsAbs(layout[field]) {
			b.t.Fatalf("gate paths --json names no absolute %s: %v", field, layout)
		}
	}
	return layout
}

// ssotCiSave is the save step of the hosted cache: it copies each of the named reported paths into a snapshot folder,
// leaving out the Cargo lock sentinels as the workflow does. It returns the bytes it saved.
func ssotCiSave(t *testing.T, layout map[string]string, fields []string, snapshot string) int64 {
	t.Helper()
	var bytes int64
	for _, field := range fields {
		from, to := layout[field], filepath.Join(snapshot, field)
		info, err := os.Lstat(from)
		if err != nil {
			continue // a reported path nothing has written yet is saved as nothing
		}
		if !info.IsDir() {
			raw, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(to, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			bytes += int64(len(raw))
			continue
		}
		err = filepath.WalkDir(from, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, _ := filepath.Rel(from, path)
			target := filepath.Join(to, rel)
			switch name := d.Name(); {
			case d.IsDir():
				return os.MkdirAll(target, 0o755)
			case name == ".cargo-lock" || name == ".cargo-build-lock":
				return nil
			case d.Type()&fs.ModeSymlink != 0:
				link, err := os.Readlink(path)
				if err != nil {
					return err
				}
				return os.Symlink(link, target)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			bytes += int64(len(raw))
			return ssotCiWrite(d, target, raw)
		})
		if err != nil {
			t.Fatalf("saving %s: %v", field, err)
		}
	}
	return bytes
}

// ssotCiWrite writes a copied file and keeps its mode and modification time, as the cache's archive does: Cargo decides
// what is fresh by comparing those times, and the gate's record of what a step built holds both (15 December 2026: a copy
// that made every file 0755 voided the restored build on Linux and macOS, and not on Windows, where Go reports no such
// mode, so the same commit asked again on a fresh runner was compiled on two hosts and reused on the third).
func ssotCiWrite(d fs.DirEntry, target string, raw []byte) error {
	info, err := d.Info()
	if err != nil {
		return err
	}
	if err := os.WriteFile(target, raw, info.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Chmod(target, info.Mode().Perm()); err != nil { // the mode WriteFile gives is narrowed by the umask
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

// ssotCiFresh makes the runner a new one: every reported path is gone, as on a runner that has run nothing.
func ssotCiFresh(t *testing.T, layout map[string]string) {
	t.Helper()
	for _, field := range append([]string{"shared_root"}, ssotCiCacheFields...) { // the account's whole data folder, not only what is reported
		if err := os.RemoveAll(layout[field]); err != nil {
			t.Fatalf("emptying %s: %v", field, err)
		}
	}
}

// ssotCiRestore is the restore step: it puts a snapshot back at the paths the gate reports.
func ssotCiRestore(t *testing.T, layout map[string]string, snapshot string) {
	t.Helper()
	for _, field := range ssotCiCacheFields {
		from, to := filepath.Join(snapshot, field), layout[field]
		info, err := os.Lstat(from)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			raw, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(to, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		err = filepath.WalkDir(from, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, _ := filepath.Rel(from, path)
			target := filepath.Join(to, rel)
			switch {
			case d.IsDir():
				return os.MkdirAll(target, 0o755)
			case d.Type()&fs.ModeSymlink != 0:
				link, err := os.Readlink(path)
				if err != nil {
					return err
				}
				return os.Symlink(link, target)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return ssotCiWrite(d, target, raw)
		})
		if err != nil {
			t.Fatalf("restoring %s: %v", field, err)
		}
	}
}

// ssotCiBuild asks for the build through the real gate and returns the crates Cargo compiled at this consumer (the
// registry crate shared between runners is among them when it was not reused) and the number of jobs queued.
func ssotCiBuild(b *envBox, what string) (compiled []string, jobs int) {
	b.t.Helper()
	code, reply := b.ciJSON("b")
	if code != 0 || reply["final"] != "pass" {
		b.t.Fatalf("%s: the build did not pass: code=%d reply=%v", what, code, reply)
	}
	queued, _ := reply["jobs"].([]any)
	if len(queued) == 0 {
		return nil, 0
	}
	results, _ := reply["results"].([]any)
	if len(results) == 0 {
		b.t.Fatalf("%s: a queued build gave no result: %v", what, reply)
	}
	return compiledIn(b.t, results[0].(map[string]any)), len(queued)
}

// L133 L135 L136 L142 L189: a hosted run restores the cache another run saved, and the saved cache is only worth
// what the compiler then does with it. Save A, restore A on a fresh runner and produce B, save B, restore B on
// another fresh runner: the restore of B must differ from the restore of A, and a restore that names a key and
// brings bytes but not the gate's real shared units must not look warm. The registry crate vend_a stands for the
// dependencies a hosted run would otherwise compile again.
func TestL133L135L136L142L189ARestoredGateHomeMakesTheNextRunnerReuseCompilerUnits(t *testing.T) {
	ssotCiNeedCargo(t)
	b := registryRepo(t, [2]string{"one", "vend_a"})
	layout := ssotCiReported(b)
	edit := func(n int) {
		if n == 1 { // the next commit starts using a second registry crate, which only runner 2 compiles
			workspaceOn(b, "one", "vend_c")
		}
		b.write("one/src/lib.rs", fmt.Sprintf("pub fn f() -> u32 {\n    vend_c::a() + %d\n}\n", n))
		b.commit(fmt.Sprintf("edit %d", n))
	}

	// Runner 1: cold. It compiles the registry crate and the workspace crate, and saves its home as snapshot A.
	compiled, _ := ssotCiBuild(b, "runner 1, cold")
	if sorted(compiled) != "[one vend_a]" {
		t.Fatalf("a cold build should compile the registry crate and the workspace crate, compiled %v", compiled)
	}
	snapshotA := filepath.Join(b.tmp, "saved-A")
	bytesA := ssotCiSave(t, layout, ssotCiCacheFields, snapshotA)
	if bytesA == 0 {
		t.Fatalf("the cold build left nothing at the paths the gate reports: %v", layout)
	}

	// Runner 2: fresh, restores A, builds a commit that needs one more registry crate, and so produces B. vend_a is reused
	// from what was restored; vend_c and the workspace crate are compiled.
	edit(1)
	ssotCiFresh(t, layout)
	ssotCiRestore(t, layout, snapshotA)
	compiled, _ = ssotCiBuild(b, "runner 2, restored A")
	if sorted(compiled) != "[one vend_c]" {
		t.Fatalf("restoring the saved paths on a fresh runner gave no compiler reuse of vend_a: compiled %v (the saved cache was %d bytes)", compiled, bytesA)
	}
	snapshotB := filepath.Join(b.tmp, "saved-B")
	bytesB := ssotCiSave(t, layout, ssotCiCacheFields, snapshotB)
	if bytesB <= bytesA {
		t.Fatalf("B holds nothing A did not: B %d bytes, A %d bytes", bytesB, bytesA)
	}

	// Runner 3: fresh, restores B and builds the next commit: only the workspace crate is compiled, vend_c comes from B.
	edit(2)
	ssotCiFresh(t, layout)
	ssotCiRestore(t, layout, snapshotB)
	if compiled, _ = ssotCiBuild(b, "runner 3, restored B"); sorted(compiled) != "[one]" {
		t.Fatalf("a fresh runner that restored B did not reuse what B was made with: compiled %v", compiled)
	}

	// The same runner restoring A instead of B has to compile vend_c again: B is not the first snapshot.
	ssotCiFresh(t, layout)
	ssotCiRestore(t, layout, snapshotA)
	if compiled, _ = ssotCiBuild(b, "runner 3, restored A instead"); sorted(compiled) != "[one vend_c]" {
		t.Fatalf("restoring A reused what only B holds: compiled %v", compiled)
	}

	// The defect arm: a restore that hits and brings bytes, but not the shared units (the retired layout watched only the
	// private paths and missed the shared build folder). The next edit compiles the registry crates again: it is not warm.
	edit(3)
	ssotCiFresh(t, layout)
	ssotCiRestore(t, layout, snapshotB)
	for _, field := range []string{"build_dir", "unit_use_dir", "local_identities_file"} {
		if err := os.RemoveAll(layout[field]); err != nil {
			t.Fatal(err)
		}
	}
	compiled, _ = ssotCiBuild(b, "runner 4, restore without the shared units")
	if sorted(compiled) != "[one vend_a vend_c]" {
		t.Fatalf("a restore with no shared units was counted warm: compiled %v", compiled)
	}
}

// L144: Go work is cached by Go's own build cache, which is not a Rust target and is not among the paths the Rust cache
// saves. Repeated compatible Go work reuses it: the second run of a module whose one package changed adds a fraction of
// the cache entries the first run did, and it still does after every Rust cache path is gone. A run with an empty Go cache
// adds as many as the first, so the measure is not blind.
func TestL144RepeatedGoWorkReusesGoCachesThatNoRustPathHolds(t *testing.T) {
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b := newBox(t)
	goCache := filepath.Join(b.tmp, "go-build-cache")
	b.env["GOCACHE"] = goCache
	b.env["GOMODCACHE"] = filepath.Join(b.tmp, "go-mod-cache")
	b.write("qa/go.mod", "module qa\n\ngo 1.24\n")
	b.write("qa/lib/lib.go", "package lib\n\nimport \"strings\"\n\nfunc Shout(s string) string { return strings.ToUpper(s) + \"!\" }\n")
	b.write("qa/app/app_test.go", "package app\n\nimport (\n\t\"testing\"\n\n\t\"qa/lib\"\n)\n\nfunc TestShout(t *testing.T) {\n\tif lib.Shout(\"a\") != \"A!\" {\n\t\tt.Fatal(\"no\")\n\t}\n}\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "src", "cmd": stepCmd("pass"), "reads": []string{"qa"}}},
		"workspaces": []map[string]any{
			{"id": "qa", "dir": "qa", "kind": "go", "reads": []string{"qa"}, "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test ./..."}},
		},
	})
	b.commit("go module")
	layout := ssotCiReported(b)

	entries := func() int {
		n := 0
		_ = filepath.WalkDir(goCache, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				n++
			}
			return nil
		})
		return n
	}
	goRun := func(what string) int {
		t.Helper()
		before := entries()
		code, reply := b.ciJSON("b")
		tests, _ := reply["go_qa"].([]any)
		if code != 0 || len(tests) != 1 || fmt.Sprint(tests[0].(map[string]any)["status"]) != "pass" {
			t.Fatalf("%s: Go QA did not pass: code=%d %v", what, code, reply)
		}
		return entries() - before
	}
	cold := goRun("cold")
	if cold < 20 {
		t.Fatalf("Go's build cache at GOCACHE gained %d entries from a cold run: the gate's Go QA did not use the cache it was given (%s)", cold, goCache)
	}

	// The two cache families do not overlap: Go's cache is under none of the Rust paths, and a Go run wrote nothing to the shared Rust units.
	for _, field := range ssotCiCacheFields {
		if rel, err := filepath.Rel(layout[field], goCache); err == nil && !strings.HasPrefix(rel, "..") {
			t.Fatalf("the Go cache %s is inside the Rust cache path %s = %s", goCache, field, layout[field])
		}
	}
	units := 0
	_ = filepath.WalkDir(layout["build_dir"], func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			units++
		}
		return nil
	})
	if units != 0 {
		t.Fatalf("a Go-only run wrote %d files into the shared Rust build folder %s", units, layout["build_dir"])
	}

	// Compatible repeated work: one package's test changes; the Rust cache paths are gone (a fresh Rust restore), Go's is kept.
	b.write("qa/app/app_test.go", "package app\n\nimport (\n\t\"testing\"\n\n\t\"qa/lib\"\n)\n\nfunc TestShout(t *testing.T) {\n\tif lib.Shout(\"b\") != \"B!\" {\n\t\tt.Fatal(\"no\")\n\t}\n}\n")
	b.commit("one test changes")
	ssotCiFresh(t, layout)
	warm := goRun("warm")
	if warm*3 > cold {
		t.Fatalf("a compatible repeat added %d Go cache entries against %d for the cold run: the compiled packages were not reused", warm, cold)
	}

	// The control: with Go's cache emptied, the same kind of change adds what a cold run adds.
	b.write("qa/app/app_test.go", "package app\n\nimport (\n\t\"testing\"\n\n\t\"qa/lib\"\n)\n\nfunc TestShout(t *testing.T) {\n\tif lib.Shout(\"c\") != \"C!\" {\n\t\tt.Fatal(\"no\")\n\t}\n}\n")
	b.commit("another test change")
	if err := os.RemoveAll(goCache); err != nil {
		t.Fatal(err)
	}
	again := goRun("cold again")
	if again*3 < cold*2 {
		t.Fatalf("with an empty Go cache the run added %d entries against %d for the first cold run: the measure does not tell a warm run from a cold one", again, cold)
	}
}

// L141: the door only runs the gate whose `version` line carries the pinned commit as `simple-gate X.Y.Z <40 hex>`. A gate
// built with its commit says exactly that on every repository it is run in, and a gate built without it does not, so the
// door refuses it instead of running an older engine.
func TestL141ABuiltGateNamesItsPinnedCommitInTheLineTheDoorReads(t *testing.T) {
	const pinned = "f2d28684787499ff03d26f75350e968aca9c5c74"
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "gate-ssot-ci-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	stamped := filepath.Join(dir, "gate"+exeExt)
	c := exec.Command("go", "build", "-trimpath", "-ldflags", "-X main.commit="+pinned, "-o", stamped, ".")
	c.Dir = srcDir
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build with the commit: %v\n%s", err, out)
	}
	door := regexp.MustCompile(`^simple-gate \d+\.\d+\.\d+ ([0-9a-f]{40})$`) // packages/release/gate/go-door.mjs GATE_VERSION_LINE
	run := func(bin, cwd string) (int, string) {
		cmd := exec.Command(bin, "version")
		cmd.Dir = cwd
		out, runErr := cmd.Output()
		code := 0
		if ee, ok := runErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if runErr != nil {
			t.Fatal(runErr)
		}
		return code, strings.TrimSpace(string(out))
	}
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	b.commit("a repository")
	for _, cwd := range []string{b.repo, dir} {
		code, said := run(stamped, cwd)
		if m := door.FindStringSubmatch(said); code != 0 || m == nil || m[1] != pinned {
			t.Fatalf("a gate built with its commit said %q (exit %d) in %s: the door would not take it as %s", said, code, cwd, pinned)
		}
	}
	// The shared gate may be the stamped acceptance candidate. The alternate
	// is explicitly built with -buildvcs=false and never carries a commit.
	if code, said := run(gateAltBin, b.repo); code != 0 || !strings.Contains(said, "9.9.9") || door.MatchString(said) {
		t.Fatalf("a gate built without a commit said %q (exit %d): the door would take it for a pinned gate", said, code)
	}
}
