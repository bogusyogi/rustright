package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchElapsedBudgetPrecedesMissingNodeLock(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{"web/package.json": "{}\n"})
	ws := &Workspace{ID: "web", Dir: "web", Kind: "node"}
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", filepath.ToSlash(trace))
	run := func(deadline float64) (M, int) {
		reply, code := forEach(repo, "HEAD", "fetch", []*Workspace{ws}, M{"status": "pass"}, deadline, func(ws *Workspace, lock string) (M, int) {
			return fetchWorkspace(repo, "HEAD", "fixture", "finder", ws, Env{}, deadline, lock)
		})
		return objs(reply["workspaces"])[0], code
	}
	row, code := run(now() + 60)
	lockProbe := "HEAD:web/pnpm-lock.yaml"
	if code != exitOK || str(row, "status") != "skipped" || !strings.Contains(str(row, "reason"), "no pnpm-lock.yaml") || !strings.Contains(readText(trace), lockProbe) {
		t.Fatalf("ordinary missing-lock control: exit=%d row=%v trace=%q", code, row, readText(trace))
	}

	trace = filepath.Join(t.TempDir(), "expired-git-trace")
	t.Setenv("GIT_TRACE", filepath.ToSlash(trace))
	row, code = run(now() - 1)
	if code != exitTimeout || str(row, "status") != "timeout" || readText(trace) != "" {
		t.Fatalf("expired budget must not inspect a missing lock: exit=%d row=%v trace=%q", code, row, readText(trace))
	}
}

func TestFetchGoProbeSpendingBudgetStopsNextWorkspace(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{
		"tool/go.mod":          "module example.com/tool\n\ngo 1.27.5\n",
		"later/pnpm-lock.yaml": "lock-fixture\n",
	})
	goWS := &Workspace{ID: "tool", Dir: "tool", Kind: "go", Toolchain: "go1.27.5"}
	laterWS := &Workspace{ID: "later", Dir: "later", Kind: "node"}
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GOMODCACHE", t.TempDir())
	controlBin := t.TempDir()
	writeFakeTool(t, controlBin, "go", `if [ "$2" = GOVERSION ]; then echo go1.26.4; exit 0; fi
exit 1
`, "if \"%~2\"==\"GOVERSION\" (echo go1.26.4& exit /b 0)\r\nexit /b 1\r\n")
	originalPath := os.Getenv("PATH")
	setPath := func(dir string) { t.Setenv("PATH", dir+string(os.PathListSeparator)+originalPath) }
	setPath(controlBin)
	row, code := fetchWorkspace(repo, "HEAD", "fixture", "finder", goWS, Env{}, now()+60, "")
	if code != exitFailed || str(row, "status") != "fail" || !strings.Contains(str(row, "tail"), "pins Go go1.27.5") {
		t.Fatalf("ordinary wrong-toolchain control: exit=%d row=%v", code, row)
	}

	probe := filepath.Join(t.TempDir(), "go-probed")
	probeEnv := Env{"GATE_TEST_GO_PROBE_MARKER": probe, "SystemRoot": os.Getenv("SystemRoot")}
	// Write the marker inside PowerShell so a failed launch cannot look like a slow probe.
	windowsProbe := `"%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -Command "[IO.File]::WriteAllText($env:GATE_TEST_GO_PROBE_MARKER, 'probe'); Start-Sleep -Seconds 20"`
	slowBin := t.TempDir()
	writeFakeTool(t, slowBin, "go",
		"printf 'probe\\n' > \""+probe+"\"\nsleep 20\nexit 1\n",
		windowsProbe+"\r\nexit /b 1\r\n")
	setPath(slowBin)
	trace := filepath.Join(t.TempDir(), "post-go-trace")
	t.Setenv("GIT_TRACE", filepath.ToSlash(trace))
	deadline := now() + 3
	var laterCalled bool
	reply, code := forEach(repo, "HEAD", "fetch", []*Workspace{goWS, laterWS}, M{"status": "pass"}, deadline, func(ws *Workspace, lock string) (M, int) {
		if ws == goWS {
			return fetchWorkspace(repo, "HEAD", "fixture", "finder", ws, probeEnv, deadline, lock)
		}
		laterCalled = true
		return M{"workspace": ws.ID, "status": "pass"}, exitOK
	})
	if readText(probe) == "" {
		t.Fatal("fixture never reached the Go probe")
	}
	rows := objs(reply["workspaces"])
	if code != exitTimeout || str(reply, "status") != "timeout" || len(rows) != 2 ||
		str(rows[0], "status") != "timeout" || str(rows[1], "status") != "not-run" || laterCalled ||
		strings.Contains(readText(trace), "HEAD:later/pnpm-lock.yaml") {
		t.Fatalf("Go probe consumed deadline: exit=%d reply=%v laterCalled=%v trace=%q", code, reply, laterCalled, readText(trace))
	}
}
