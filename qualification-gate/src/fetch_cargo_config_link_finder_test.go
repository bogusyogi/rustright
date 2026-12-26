package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// A committed link records its destination name, not the Cargo configuration
// that Cargo actually reads there. This includes a linked .cargo directory.
func TestFetchNeedsCommittedBytesForCargoConfig(t *testing.T) {
	cases := []struct {
		name, rel string
		directory bool
	}{
		{"linked legacy config", ".cargo/config", false},
		{"linked config.toml", ".cargo/config.toml", false},
		{"linked parent folder", ".cargo/config.toml", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			fakeBin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "cargo-fetch-calls")
			writeFakeTool(t, fakeBin, "cargo",
				"echo downloaded >> \""+calls+"\"\nexit 0\n",
				"echo downloaded>>\""+calls+"\"\r\nexit /b 0\r\n")
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			repo := initFetchRepo(t, map[string]string{
				"tool/Cargo.toml": "[package]\nname = \"tool\"\nversion = \"0.1.0\"\n",
				"tool/Cargo.lock": "version = 4\n",
				"tool/src/lib.rs": "pub fn fixture() {}\n",
				".gate.toml":      "[workspace.tool]\ndir = \"tool\"\nb = [\"cargo build --locked\"]\n",
			})
			git := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return string(out)
			}
			const body = "[net]\noffline = false\n"
			external := t.TempDir()
			externalFile := filepath.Join(external, filepath.Base(tc.rel))
			if err := os.WriteFile(externalFile, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(repo, filepath.FromSlash(tc.rel))
			linkPath, target := config, externalFile
			if tc.directory {
				linkPath, target = filepath.Dir(config), external
			}
			if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, linkPath); err != nil {
				if linkPrivilegeUnavailable(runtime.GOOS, err) {
					t.Skipf("host does not permit symbolic links: %v", err)
				}
				t.Fatal(err)
			}
			git("config", "core.symlinks", "true")
			git("add", "--", ".cargo")
			git("commit", "-qm", "commit a path link rather than the config bytes")
			if tree := git("ls-tree", "-r", "HEAD", "--", ".cargo"); !strings.HasPrefix(tree, "120000 blob ") {
				t.Fatalf("fixture did not commit a Git link: %q", tree)
			}
			if got := readText(config); got != body {
				t.Fatalf("fixture link does not resolve to the external config bytes: %q", got)
			}
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code == exitOK || readText(calls) != "" {
				t.Errorf("fetch must refuse an unsealed Cargo config before invoking Cargo: exit=%d calls=%q reply=%v", code, readText(calls), reply)
			}

			_ = os.Remove(calls)
			if err := os.Remove(linkPath); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			git("add", "-A", "--", ".cargo")
			git("commit", "-qm", "commit the same effective bytes as a regular config")
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code != exitOK || strings.Count(readText(calls), "downloaded") != 1 {
				t.Fatalf("the same config committed as regular bytes must fetch once: exit=%d calls=%q reply=%v", code, readText(calls), reply)
			}
		})
	}
}

// A missing native privilege blocks this fixture, not an unexpected link error.
func linkPrivilegeUnavailable(platform string, err error) bool {
	const privilegeNotHeld = syscall.Errno(1314) // ERROR_PRIVILEGE_NOT_HELD
	return platform == "windows" && errors.Is(err, privilegeNotHeld)
}

func TestCargoConfigLinkSkipRequiresAnExplicitPrivilegeError(t *testing.T) {
	privilege := &os.LinkError{Op: "symlink", Err: syscall.Errno(1314)}
	if !linkPrivilegeUnavailable("windows", privilege) {
		t.Error("actual Windows symlink privilege denial must be reported as uncovered")
	}
	for _, err := range []error{os.ErrNotExist, os.ErrPermission, os.ErrExist} {
		if linkPrivilegeUnavailable("windows", &os.LinkError{Op: "symlink", Err: err}) {
			t.Errorf("an unrelated symlink failure would hide the test: %v", err)
		}
	}
	if linkPrivilegeUnavailable("linux", privilege) {
		t.Error("Windows-only skip does not apply on Linux")
	}
}
