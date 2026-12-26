package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoFetchOneDownloadPerModuleAndToolchain(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	control := t.TempDir()
	calls, failFirst := filepath.Join(control, "calls"), filepath.Join(control, "fail-first")
	bin := t.TempDir()
	writeFakeTool(t, bin, "go",
		"if [ \"$1\" = env ] && [ \"$2\" = GOVERSION ]; then echo go1.27.5; exit 0; fi\n"+
			"if [ \"$1\" != mod ] || [ \"$2\" != download ]; then exit 9; fi\n"+
			"echo download >> \""+calls+"\"\n"+
			"if [ -f \""+failFirst+"\" ]; then rm \""+failFirst+"\"; exit 17; fi\nexit 0\n",
		"if \"%~1\"==\"env\" if \"%~2\"==\"GOVERSION\" (echo go1.27.5& exit /b 0)\r\n"+
			"if not \"%~1\"==\"mod\" exit /b 9\r\nif not \"%~2\"==\"download\" exit /b 9\r\n"+
			"echo download>>\""+calls+"\"\r\n"+
			"if exist \""+failFirst+"\" (del /q \""+failFirst+"\"& exit /b 17)\r\nexit /b 0\r\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var cfg strings.Builder
	for _, entry := range [][2]string{{"a", "tool"}, {"b", "tool"}, {"c", "tool"}, {"separate", "other"}} {
		cfg.WriteString("[workspace." + entry[0] + "]\ndir = \"" + entry[1] + "\"\nkind = \"go\"\ntoolchain = \"go1.27.5\"\ntests = [\"go test ./...\"]\n\n")
	}
	const mod = "module example.com/tool\n\ngo 1.27.5\n"
	repo := initFetchRepo(t, map[string]string{
		".gate.toml":  cfg.String(),
		"tool/go.mod": mod, "other/go.mod": mod,
	})

	for _, tc := range []struct {
		name, want string
		workspaces []string
		fail       bool
		downloads  int
		code       int
	}{
		{"equal module bytes in different directories are not aliases", "pass pass", []string{"a", "separate"}, false, 2, exitOK},
		{"three aliases keep rows but download once", "pass skipped skipped", []string{"a", "b", "c"}, false, 1, exitOK},
		{"a failed command is not covered until its one real retry", "fail pass skipped", []string{"a", "b", "c"}, true, 2, exitFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(calls)
			if tc.fail {
				if err := os.WriteFile(failFirst, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{repo}
			for _, name := range tc.workspaces {
				args = append(args, "--workspace", name)
			}
			code, reply := captureFetchJSON(t, args...)
			var names, status []string
			for _, row := range objs(reply["workspaces"]) {
				names, status = append(names, str(row, "workspace")), append(status, str(row, "status"))
			}
			n := strings.Count(readText(calls), "download")
			if code != tc.code || strings.Join(status, " ") != tc.want || n != tc.downloads ||
				strings.Join(names, " ") != strings.Join(tc.workspaces, " ") {
				t.Fatalf("exit=%d rows=%v actual downloads=%d; want exit=%d names=%v statuses=%q downloads=%d, reply=%v",
					code, names, n, tc.code, tc.workspaces, tc.want, tc.downloads, reply)
			}
		})
	}
}
