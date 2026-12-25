package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Fetch is tied to the selected revision. Ignored inputs are not seen by Git's
// status check, but Go will still read them: go.mod selects dependencies and
// go.sum authenticates their bytes. Committing the same bytes must enable fetch.
func TestFetchRefusesIgnoredUncommittedGoInputs(t *testing.T) {
	for _, ignored := range []string{"go.mod", "go.sum"} {
		t.Run(ignored, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			fakeBin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "go-fetch-calls")
			writeFakeTool(t, fakeBin, "go",
				"if [ \"$1\" = env ] && [ \"$2\" = GOVERSION ]; then echo go1.27.5; exit 0; fi\necho downloaded >> \""+calls+"\"\nexit 0\n",
				"if \"%~1\"==\"env\" if \"%~2\"==\"GOVERSION\" (echo go1.27.5& exit /b 0)\r\necho downloaded>>\""+calls+"\"\r\nexit /b 0\r\n")
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			rel := "tool/" + ignored
			repo := initFetchRepo(t, map[string]string{
				".gate.toml":   "[workspace.tool]\ndir = \"tool\"\nkind = \"go\"\ntoolchain = \"go1.27.5\"\ntests = [\"go test ./...\"]\n",
				".gitignore":   rel + "\n",
				"tool/go.mod":  "module example.com/tool\n\ngo 1.27.5\n",
				"tool/go.sum":  "",
				"tool/main.go": "package tool\n",
			})
			git := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			git("check-ignore", "-q", rel)
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code == exitOK || readText(calls) != "" {
				t.Errorf("fetch must refuse ignored %s before downloading: exit=%d calls=%q reply=%v", rel, code, readText(calls), reply)
			}
			_ = os.Remove(calls)
			git("add", "-f", rel)
			git("commit", "-qm", "commit the same Go input bytes")
			if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code != exitOK || strings.Count(readText(calls), "downloaded") != 1 {
				t.Fatalf("control with the same input now committed should download once: exit=%d calls=%q reply=%v", code, readText(calls), reply)
			}
			if ignored == "go.sum" {
				_ = os.Remove(calls)
				git("rm", "-f", rel)
				git("commit", "-qm", "module intentionally has no checksums")
				if code, reply := captureFetchJSON(t, repo, "--workspace", "tool"); code != exitOK || strings.Count(readText(calls), "downloaded") != 1 {
					t.Fatalf("a module with no go.sum on disk or in its commit remains valid: exit=%d calls=%q reply=%v", code, readText(calls), reply)
				}
			}
		})
	}
}
