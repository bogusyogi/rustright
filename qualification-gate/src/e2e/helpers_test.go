package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func requireCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatal("cargo is not installed: a failure on the SSOT list would go untested")
	}
}

func cargoIn(b *envBox, dir string, args ...string) {
	b.t.Helper()
	c := fixtureCommand("cargo", args...)
	c.Dir, c.Env = dir, b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("cargo %v in %s: %v\n%s", args, dir, err, out)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// stageKey is Legion's repository key (A11): the first 16 hex of the SHA-256 of the git common directory's real path.
func stageKey(t *testing.T, b *envBox) string {
	t.Helper()
	common := b.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	real, err := filepath.EvalSymlinks(common)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimRight(filepath.ToSlash(real), "/")
	if len(key) > 1 && key[1] == ':' { // the drive letter is lower case in the key
		key = strings.ToLower(key[:1]) + key[1:]
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// stageDir is where the stage results of a commit's files are, by the key Legion derives.
func stageDir(t *testing.T, b *envBox, sha string) string {
	t.Helper()
	return filepath.Join(b.home, "results", stageKey(t, b), b.git("rev-parse", sha+"^{tree}"))
}

func readResult(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatalf("no %s.json: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s.json is not JSON: %v\n%s", name, err, raw)
	}
	return doc
}

func gateJSON(t *testing.T, b *envBox, args ...string) (int, map[string]any) {
	t.Helper()
	return gateJSONIn(t, b, b.repo, args...)
}

func gateJSONIn(t *testing.T, b *envBox, dir string, args ...string) (int, map[string]any) {
	t.Helper()
	if len(args) > 0 && args[0] != "stored" && !slices.Contains(args, "--json") {
		args = append(args, "--json")
	}
	code, out, errOut := b.gateIn(dir, args...)
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("gate %v: not JSON (exit %d): %v\nstdout: %s\nstderr: %s", args, code, err, out, errOut)
	}
	return code, doc
}

func checkRows(doc map[string]any) map[string]map[string]any {
	rows := map[string]map[string]any{}
	list, _ := doc["checks"].([]any) // a request that failed before its checks has none, and a panic here ended every journey beside it (the Dell, 23 December 2026)
	for _, c := range list {
		rows[c.(map[string]any)["id"].(string)] = c.(map[string]any)
	}
	return rows
}

// cargoCalls puts a cargo in front of the real one that notes each call: the target and build folders it was given,
// and its arguments.
func cargoCalls(t *testing.T, b *envBox) string {
	t.Helper()
	real, err := exec.LookPath("cargo")
	if err != nil {
		t.Fatal(err)
	}
	dir, calls := filepath.Join(b.tmp, "cargo-shim"), filepath.Join(b.tmp, "cargo-calls.log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(testStepBin)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string][]byte{"cargo" + exeExt: raw, "real.txt": []byte(real)} {
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env["PATH"] = dir + string(os.PathListSeparator) + b.env["PATH"]
	return calls
}

// compiles are the calls that build: test, build and check, with the folders they were given.
func compiles(calls string) (out []string) {
	raw, _ := os.ReadFile(calls)
	for _, line := range strings.Split(string(raw), "\n") {
		if parts := strings.SplitN(line, "|", 3); len(parts) == 3 {
			if verb, _, _ := strings.Cut(parts[2], " "); verb == "build" || verb == "test" || verb == "check" {
				out = append(out, line)
			}
		}
	}
	return out
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// standardStub is the files that make a root-level Cargo workspace meet the standard, for a test whose steps need
// the Cargo compile lane and no crate.
func standardStub(write func(rel, content string)) {
	write("Cargo.toml", "[package]\nname = \"stub\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"stub\"\nversion = \"0.1.0\"\n")
	write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
}

func goToolchain(t *testing.T) string {
	t.Helper()
	out, err := fixtureCommand("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// heldOpen is another process's reader of a file, one that shares deletion as the gate's own readers do.
func heldOpen(t *testing.T, b *envBox, path string) (release func()) {
	t.Helper()
	if runtime.GOOS != "windows" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = f.Close() }
	}
	hold, ready := b.held(filepath.Join(b.tmp, "reader-hold")), filepath.Join(b.tmp, "reader-ready")
	c := fixtureCommand("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$f=[IO.File]::Open('"+path+"','Open','Read','ReadWrite, Delete'); [IO.File]::WriteAllText('"+ready+"','1'); "+
			"while(Test-Path '"+hold+"'){Start-Sleep -Milliseconds 100}; $f.Close()")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	release = func() {
		letGo(t, hold)
		late := time.AfterFunc(time.Minute, func() { _ = c.Process.Kill() })
		_ = c.Wait()
		if !late.Stop() {
			t.Fatalf("the reader of %s did not end in a minute", path)
		}
	}
	t.Cleanup(func() { _ = c.Process.Kill() })
	for end := time.Now().Add(time.Minute); !exists(ready); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the reader never opened the file")
		}
	}
	return release
}
