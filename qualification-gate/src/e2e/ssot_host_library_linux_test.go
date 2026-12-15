package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// L155. Declare the system dependency using the existing fingerprint contract.
// Withdraw the host metadata on the same commit, including after a warm pass.
// No packages are installed or removed from the host.
func TestL155DeclaredLibraryIsCheckedBeforeCargoAndOnReuse(t *testing.T) {
	b := newBox(t)
	makeCargoWorkspace(b)
	loc, err := exec.Command("pkg-config", "--variable=pcfiledir", "zlib").Output()
	if err != nil {
		t.Fatalf("Linux library qualification needs pkg-config and zlib development files: %v", err)
	}
	pc, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(loc)), "zlib.pc"))
	if err != nil {
		t.Fatal(err)
	}
	metadata := t.TempDir()
	supplied := filepath.Join(metadata, "zlib.pc")
	b.env["PKG_CONFIG_LIBDIR"] = metadata
	b.env["PKG_CONFIG_PATH"] = ""
	cfg := readJSONFile(t, filepath.Join(b.repo, "gate.json"))
	const probe = "pkg-config --modversion zlib"
	cfg["env"] = []string{"PKG_CONFIG_LIBDIR", "PKG_CONFIG_PATH"}
	cfg["fingerprints"] = []string{probe}
	b.writeConfig(cfg)
	b.write("app/src/main.rs", "#[link(name = \"z\")] extern \"C\" { fn zlibVersion() -> *const i8; }\nfn main() { assert!(!unsafe { zlibVersion() }.is_null()); }\n")
	commit := b.commit("require zlib before compiling the native executable")
	jobs := func() []string {
		var files []string
		for _, pattern := range []string{"queue/*.json", "jobs/*/job.json"} {
			list, err := filepath.Glob(filepath.Join(b.home, pattern))
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, list...)
		}
		return files
	}
	absent := func() {
		t.Helper()
		before := jobs()
		for _, stage := range []string{"preflight", "build"} {
			code, reply := b.ciJSON(stage)
			if code != 2 || reply["commit"] != commit || reply["status"] != "error" ||
				!strings.Contains(reply["error"].(string), "fingerprint \""+probe+"\" failed") ||
				len(jobIDs(reply)) != 0 || !slices.Equal(before, jobs()) {
				t.Fatalf("absent zlib must refuse %s before scheduling: %d %v", stage, code, reply)
			}
		}
	}
	installMetadata := func() {
		t.Helper()
		if err := os.WriteFile(supplied, pc, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	absent()
	installMetadata()
	if code, reply := b.ciJSON("build"); code != 0 || reply["final"] != "pass" || len(jobIDs(reply)) != 1 || len(jobs()) != 1 {
		t.Fatalf("the committed zlib consumer did not build: %d %v", code, reply)
	}
	if err := os.Remove(supplied); err != nil {
		t.Fatal(err)
	}
	absent()
	installMetadata()
	if code, reply := b.ciJSON("build"); code != 0 || reply["final"] != "pass" || len(jobIDs(reply)) != 0 || len(jobs()) != 1 {
		t.Fatalf("the same library should restore the warm pass: %d %v", code, reply)
	}
}
