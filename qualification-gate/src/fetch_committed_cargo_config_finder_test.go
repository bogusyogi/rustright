package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Cargo reads both forms of local .cargo config from ancestors of its working
// directory. Git status doesn't list an ignored, uncommitted config at such a
// path, but it can still change the effective sources or flags of a fetch.
func TestFetchRefusesIgnoredUncommittedCargoAncestorConfig(t *testing.T) {
	for _, relative := range []string{".cargo/config", ".cargo/config.toml"} {
		t.Run(relative, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			fakeBin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "cargo-fetch-calls")
			writeFakeTool(t, fakeBin, "cargo",
				"echo downloaded >> \""+calls+"\"\nexit 0\n",
				"echo downloaded>>\""+calls+"\"\r\nexit /b 0\r\n")
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			repo := initFetchRepo(t, map[string]string{
				".gitignore":      relative + "\n",
				relative:          "[net]\noffline = false\n",
				"tool/Cargo.toml": "[package]\nname = \"tool\"\nversion = \"0.1.0\"\n",
				"tool/Cargo.lock": "version = 4\n",
				"tool/src/lib.rs": "pub fn fixture() {}\n",
				".gate.toml":      "[workspace.tool]\ndir = \"tool\"\nb = [\"cargo build --locked\"]\n",
			})
			git := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			git("check-ignore", "-q", relative)
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code == exitOK || readText(calls) != "" {
				t.Errorf("fetch must refuse ignored %s before starting Cargo: exit=%d calls=%q reply=%v", relative, code, readText(calls), reply)
			}
			_ = os.Remove(calls)
			git("add", "-f", relative)
			git("commit", "-qm", "commit the same ancestor config bytes")
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code != exitOK || strings.Count(readText(calls), "downloaded") != 1 {
				t.Fatalf("control with the same ancestor config committed must fetch once: exit=%d calls=%q reply=%v", code, readText(calls), reply)
			}
			_ = os.Remove(calls)
			git("rm", "-f", relative)
			git("commit", "-qm", "omit optional ancestor config altogether")
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code != exitOK || strings.Count(readText(calls), "downloaded") != 1 {
				t.Fatalf("optional ancestor config may be absent both on disk and at the selected revision: exit=%d calls=%q reply=%v", code, readText(calls), reply)
			}
		})
	}
}
