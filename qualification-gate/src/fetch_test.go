package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func initFetchRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	for rel, body := range files {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-q", "-m", "initial")
	return repo
}

func captureFetchJSON(t *testing.T, args ...string) (int, M) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := cmdFetch(append(args, "--json"))
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	var out M
	if buf.Len() > 0 {
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json output (%v): %s", err, buf.String())
		}
	}
	return code, out
}

// fakeScript ends the name of the script a stand-in program of writeFakeTool runs on Windows.
const fakeScript = ".fake.cmd"

func init() {
	self, err := os.Executable()
	if err != nil || runtime.GOOS != "windows" {
		return
	}
	script := strings.TrimSuffix(self, ".exe") + fakeScript
	if !isFile(script) {
		return
	}
	cmd := exec.Command("cmd", append([]string{"/d", "/c", script}, os.Args[1:]...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); cmd.ProcessState == nil {
		fmt.Fprintln(os.Stderr, "stand-in:", err)
		os.Exit(1)
	}
	os.Exit(cmd.ProcessState.ExitCode())
}

func writeFakeTool(t *testing.T, dir, name, shBody, cmdBody string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		// A tool is a program on Windows, never a script (P104): this test binary under the tool's name runs the script beside it.
		script, full := filepath.Join(dir, name+fakeScript), filepath.Join(dir, name+".exe")
		if err := os.WriteFile(script, []byte("@echo off\r\n"+cmdBody), 0o755); err != nil {
			t.Fatal(err)
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if os.Link(self, full) != nil { // another volume, or a file system without links
			body, err := os.ReadFile(self)
			if err == nil {
				err = os.WriteFile(full, body, 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		return full
	}
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, []byte("#!/bin/sh\n"+shBody), 0o755); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestFetchCargoAndGoWorkspaces(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	record := filepath.Join(t.TempDir(), "calls.log")
	fakeBin := t.TempDir()
	writeFakeTool(t, fakeBin, "cargo",
		`printf 'CARGO|%s|%s|%s|%s\n' "$GATE_LANE" "$GATE_LEASE" "$RUSTC_WRAPPER" "$*" >> "`+record+`"`+"\nexit 0\n",
		`echo CARGO^|%GATE_LANE%^|%GATE_LEASE%^|%RUSTC_WRAPPER%^|%*>>"`+record+`"`+"\r\nexit /b 0\r\n")
	writeFakeTool(t, fakeBin, "go",
		`if [ "$1" = "env" ] && [ "$2" = "GOVERSION" ]; then echo go1.27.5; exit 0; fi
printf 'GO|%s|%s|%s|%s|%s\n' "$GATE_LANE" "$GOTOOLCHAIN" "$GOWORK" "$GATE_LEASE" "$*" >> "`+record+`"`+"\nexit 0\n",
		"if \"%~1\"==\"env\" if \"%~2\"==\"GOVERSION\" (echo go1.27.5& exit /b 0)\r\necho GO^|%GATE_LANE%^|%GOTOOLCHAIN%^|%GOWORK%^|%GATE_LEASE%^|%*>>\""+record+"\"\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	repo := initFetchRepo(t, map[string]string{
		".gate.toml": `[workspace.tool]
dir = "tool"
kind = "go"
toolchain = "go1.27.5"
tests = ["go test ./..."]

[workspace.web]
dir = "web"
kind = "node"
tests = ["node -e 1"]
`,
		"desk/src-tauri/Cargo.toml": "[package]\nname = \"desk\"\nversion = \"0.1.0\"\n",
		"desk/src-tauri/Cargo.lock": "version = 4\n",
		"tool/go.mod":               "module example.com/tool\n\ngo 1.27.5\n",
		"tool/go.sum":               "",
		"web/package.json":          "{}\n",
	})
	if err := os.WriteFile(filepath.Join(repo, "UNCOMMITTED.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, reply := captureFetchJSON(t, repo)
	if code != exitOK || str(reply, "status") != "pass" {
		t.Fatalf("expected pass (exit 0), got code=%d reply=%v", code, reply)
	}
	if n, _ := num(reply, "uncommitted"); n != 1 {
		t.Fatalf("expected uncommitted=1, got %v", reply["uncommitted"])
	}
	rows := objs(reply["workspaces"])
	if len(rows) != 3 {
		t.Fatalf("expected 3 workspace rows, got %d: %v", len(rows), rows)
	}
	if str(rows[0], "status") != "pass" || str(rows[1], "status") != "pass" || str(rows[2], "status") != "skipped" {
		t.Fatalf("unexpected statuses: %v", rows)
	}
	rawCalls, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(rawCalls)
	if !strings.Contains(calls, "CARGO|fetch|||fetch --locked --manifest-path ") {
		t.Fatalf("cargo call missing --locked, fetch lane, an empty rustc wrapper:\n%s", calls)
	}
	if !strings.Contains(calls, "GO|fetch|local|off||mod download") {
		t.Fatalf("go call missing expected env or mod download:\n%s", calls)
	}

	// Filter to one workspace and reject unknown workspace.
	code, reply = captureFetchJSON(t, repo, "--workspace", "tool")
	if code != exitOK || len(objs(reply["workspaces"])) != 1 || str(objs(reply["workspaces"])[0], "workspace") != "tool" {
		t.Fatalf("workspace filter failed: code=%d reply=%v", code, reply)
	}
	if badCode, _ := captureFetchJSON(t, repo, "--workspace", "missing"); badCode != exitUsage {
		t.Fatalf("expected exitUsage for unknown workspace, got %d", badCode)
	}
}

func TestFetchRejectsMissingCargoLockAndMutations(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	fakeBin := t.TempDir()
	writeFakeTool(t, fakeBin, "cargo",
		"echo mutated >> Cargo.lock\nexit 0\n",
		"echo mutated>>Cargo.lock\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Missing Cargo.lock must fail closed before invoking cargo.
	noLockRepo := initFetchRepo(t, map[string]string{
		".gate.toml": "[workspace.app]\ndir = \".\"\nb = [\"cargo clippy --workspace --locked --release\"]\n",
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
	})
	code, reply := captureFetchJSON(t, noLockRepo)
	rows := objs(reply["workspaces"])
	if code != exitFailed || len(rows) == 0 || !strings.Contains(str(rows[0], "tail"), "Cargo.lock") {
		t.Fatalf("expected failure for missing Cargo.lock, got code=%d reply=%v", code, reply)
	}

	// Mutating a committed file during fetch must fail closed.
	mutRepo := initFetchRepo(t, map[string]string{
		".gate.toml": "[workspace.root]\nb = [\"cargo clippy --workspace --locked --release\"]\n",
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
		"Cargo.lock": "version = 4\n",
	})
	code, reply = captureFetchJSON(t, mutRepo)
	rows = objs(reply["workspaces"])
	if code != exitFailed || len(rows) == 0 || !strings.Contains(str(rows[0], "tail"), "modified committed files") {
		t.Fatalf("expected failure when fetch mutates committed files, got code=%d reply=%v", code, reply)
	}
}

func TestFetchGoToolchainDiscoveryFromModCache(t *testing.T) {
	modCache := t.TempDir()
	fakeBin := t.TempDir()
	writeFakeTool(t, fakeBin, "go",
		`if [ "$1" = "env" ] && [ "$2" = "GOVERSION" ]; then echo go1.26.4; exit 0; fi
if [ "$1" = "env" ] && [ "$2" = "GOMODCACHE" ]; then echo "`+modCache+`"; exit 0; fi
exit 1
`,
		"if \"%~1\"==\"env\" if \"%~2\"==\"GOVERSION\" (echo go1.26.4& exit /b 0)\r\nif \"%~1\"==\"env\" if \"%~2\"==\"GOMODCACHE\" (echo "+modCache+"& exit /b 0)\r\nexit /b 1\r\n")
	tcBinDir := filepath.Join(modCache, "golang.org", "toolchain@v0.0.1-go1.27.5."+runtime.GOOS+"-"+runtime.GOARCH, "bin")
	if err := os.MkdirAll(tcBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantBin := writeFakeTool(t, tcBinDir, "go",
		`if [ "$1" = "env" ] && [ "$2" = "GOVERSION" ]; then echo go1.27.5; exit 0; fi
exit 0
`,
		"if \"%~1\"==\"env\" if \"%~2\"==\"GOVERSION\" (echo go1.27.5& exit /b 0)\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if runtime.GOOS == "windows" {
		// fetchGoBin checks go.exe on Windows; mirror the stub name so isFile matches.
		wantBin = filepath.Join(tcBinDir, "go.exe")
		if err := os.WriteFile(wantBin, []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, why := fetchGoBin("go1.99.0", Env{"PATH": os.Getenv("PATH")}, now()+15); !strings.Contains(why, "go1.99.0") {
			t.Fatalf("expected mismatch error for missing toolchain, got %q", why)
		}
		return
	}

	got, why := fetchGoBin("go1.27.5", Env{"PATH": os.Getenv("PATH")}, now()+15)
	if why != "" || got != wantBin {
		t.Fatalf("expected cached toolchain %q, got %q (why=%q)", wantBin, got, why)
	}
	if _, why := fetchGoBin("go1.99.0", Env{"PATH": os.Getenv("PATH")}, now()+15); !strings.Contains(why, "go1.99.0") {
		t.Fatalf("expected mismatch error for missing toolchain, got %q", why)
	}
}

func captureLockJSON(t *testing.T, args ...string) (int, M) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := cmdLock(append(args, "--json"))
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	var out M
	if buf.Len() > 0 {
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json output (%v): %s", err, buf.String())
		}
	}
	return code, out
}

// 47 web packages under one lock were fetched one after another, and RightKit's hosted fetch ran out of its 300 seconds (#109).
func TestPackagesOfOneLockAreFetchedOnce(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	notes := t.TempDir()
	at := func(name string) string { return filepath.Join(notes, name) }
	fakeBin := t.TempDir()
	// It notes the lock and the settings it was given. A file of these names makes it fail once, always, or take longer than there is.
	writeFakeTool(t, fakeBin, "pnpm",
		`cat pnpm-lock.yaml .npmrc >> "`+at("calls")+`"`+"\n"+
			`{ echo "== $(cat pnpm-lock.yaml)"; pwd; env | grep -v '^_=' | sort; } >> "`+at("contexts")+`"`+"\n"+
			`if [ -f "`+at("slow")+`" ]; then sleep 20; fi`+"\n"+
			`if [ -f "`+at("once")+`" ]; then rm "`+at("once")+`"; echo registry fault; exit 1; fi`+"\n"+
			`if [ -f "`+at("always")+`" ] && grep -q root pnpm-lock.yaml; then echo registry fault; exit 1; fi`+"\nexit 0\n",
		`type pnpm-lock.yaml .npmrc >> "`+at("calls")+`" 2>nul`+"\r\n"+
			`set /p LOCK=<pnpm-lock.yaml`+"\r\n"+`(echo == %LOCK%& cd & set) >> "`+at("contexts")+`"`+"\r\n"+
			`if exist "`+at("slow")+`" ping -n 20 127.0.0.1 >nul`+"\r\n"+
			`if exist "`+at("once")+`" (del "`+at("once")+`" & echo registry fault& exit /b 1)`+"\r\n"+
			`if exist "`+at("always")+`" findstr root pnpm-lock.yaml >nul && (echo registry fault& exit /b 1)`+"\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	files, list := map[string]string{"pnpm-lock.yaml": "lock-of-root\n", ".npmrc": "policy-of-root\n", "deep/own/pnpm-lock.yaml": "lock-of-own\n", "deep/own/.npmrc": "policy-of-own\n"}, ""
	for _, w := range [][2]string{{"a", "web/a"}, {"b", "web/b"}, {"c", "deep/c"}, {"own", "deep/own"}, {"own-part", "deep/own/part"}} {
		files[w[1]+"/package.json"] = "{}\n"
		list += fmt.Sprintf("[workspace.%s]\ndir = %q\nkind = \"node\"\ntests = [\"node -e 1\"]\n\n", w[0], w[1])
	}
	files[".gate.toml"] = list
	repo := initFetchRepo(t, files)
	fetch := func(marks []string, args ...string) (code int, status, rows string, root, own int) {
		t.Helper()
		_ = os.Remove(at("calls"))
		_ = os.Remove(at("contexts"))
		for _, name := range marks {
			if err := os.WriteFile(at(name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(at(name))
		}
		code, reply := captureFetchJSON(t, append([]string{repo}, args...)...)
		var each []string
		for _, row := range objs(reply["workspaces"]) {
			why := either(row["log"] == nil, str(row, "reason")+str(row, "tail"), "") // a real fetch has a log, and its end is no reason
			each = append(each, str(row, "workspace")+" "+str(row, "status")+either(why != "", ": "+why, ""))
		}
		calls := readText(at("calls"))
		if strings.Count(calls, "lock-of-root") != strings.Count(calls, "policy-of-root") || strings.Count(calls, "lock-of-own") != strings.Count(calls, "policy-of-own") {
			t.Errorf("a lock was fetched under the settings of another:\n%s", calls)
		}
		// All that a fetch is given, besides those files: were one workspace told from another here, ${GATE_WORKSPACE} or ${PWD} in a setting could differ.
		contexts := map[string]string{}
		for _, one := range strings.Split(strings.ReplaceAll(readText(at("contexts")), "\r", ""), "== ")[1:] {
			lock, context, _ := strings.Cut(one, "\n")
			if was, again := contexts[lock]; again && was != context {
				t.Errorf("two fetches of %s were not given the same:\n%s\n---\n%s", lock, was, context)
			}
			if contexts[lock] = context; strings.Contains(context, "GATE_WORKSPACE") || !strings.Contains(context, "GATE_LANE=fetch") {
				t.Errorf("the environment of a fetch:\n%s", context)
			}
		}
		if len(contexts) == 0 {
			t.Error("no fetch noted what it was given")
		}
		return code, str(reply, "status"), strings.Join(each, "\n"), strings.Count(calls, "lock-of-root"), strings.Count(calls, "lock-of-own")
	}
	expect := func(what string, marks []string, code int, status string, root, own int, rows ...string) {
		t.Helper()
		gotCode, gotStatus, gotRows, gotRoot, gotOwn := fetch(marks)
		if gotCode != code || gotStatus != status || gotRoot != root || gotOwn != own || gotRows != strings.Join(rows, "\n") {
			t.Errorf("%s: exit %d %s, the root's lock fetched %d times and the nested one %d; want exit %d %s, %d and %d\n%s\nwant\n%s", what, gotCode, gotStatus, gotRoot, gotOwn, code, status, root, own, gotRows, strings.Join(rows, "\n"))
		}
	}
	expect("two locks", nil, exitOK, "pass", 1, 1,
		"a pass", "b skipped: same pnpm-lock.yaml as a", "c skipped: same pnpm-lock.yaml as a", "own pass", "own-part skipped: same deep/own/pnpm-lock.yaml as own")
	expect("a first fetch that fails", []string{"once"}, exitFailed, "fail", 2, 1,
		"a fail", "b pass", "c skipped: same pnpm-lock.yaml as b", "own pass", "own-part skipped: same deep/own/pnpm-lock.yaml as own")
	expect("a lock whose fetch always fails", []string{"always"}, exitFailed, "fail", 2, 1,
		"a fail", "b fail", "c fail: pnpm-lock.yaml failed for a and b", "own pass", "own-part skipped: same deep/own/pnpm-lock.yaml as own")

	if code, status, rows, root, own := fetch([]string{"slow"}, "--timeout", "2"); code != exitTimeout || status != "timeout" || root != 1 || own != 0 ||
		rows != "a timeout\n"+strings.Join([]string{"b", "c", "own", "own-part"}, " not-run: the time was over before its turn\n")+" not-run: the time was over before its turn" {
		t.Errorf("a fetch that runs out of time: exit %d %s, %d and %d fetches\n%s", code, status, root, own, rows)
	}
	if code, _, rows, root, own := fetch(nil, "--workspace", "own-part", "--workspace", "c"); code != exitOK || root != 1 || own != 1 || strings.Contains(rows, "skipped") {
		t.Errorf("two workspaces with different locks: exit %d, %d and %d fetches\n%s", code, root, own, rows)
	}
	// Gate builds the files on disk, committed or not (OD-20), so a new lock counts at once, and for its own folder only.
	if err := os.WriteFile(filepath.Join(repo, "web", "b", "pnpm-lock.yaml"), []byte("lock-of-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	expect("a lock added since the commit", nil, exitOK, "pass", 1, 1,
		"a pass", "b pass", "c skipped: same pnpm-lock.yaml as a", "own pass", "own-part skipped: same deep/own/pnpm-lock.yaml as own")
	if calls := readText(at("calls")); strings.Count(calls, "lock-of-b") != 1 {
		t.Errorf("the new lock was not fetched once:\n%s", calls)
	}
}

// The crates of one Cargo workspace were told "same Cargo.lock as" one whose fetch had failed.
func TestCratesOfOneLockShareAPassAndNoFailure(t *testing.T) {
	crates := []*Workspace{{ID: "one", Dir: "."}, {ID: "two", Dir: "."}, {ID: "three", Dir: ".", Kind: "cargo"}, {ID: "tool", Dir: "tool", Kind: "go"}, {ID: "four", Dir: "."}, {ID: "side", Dir: "side"}}
	for name, c := range map[string]struct {
		fails int
		asked string
		want  string
		code  int
	}{
		"a pass":        {0, "one tool side", "pass skipped skipped pass skipped pass", exitOK},
		"one failure":   {1, "one two tool side", "fail pass skipped pass skipped pass", exitFailed},
		"two failures":  {2, "one two tool side", "fail fail fail pass fail pass", exitFailed},
		"more failures": {9, "one two tool side", "fail fail fail pass fail pass", exitFailed},
	} {
		var asked, got []string
		left := c.fails
		reply, code := forEach("", "", crates, M{"status": "pass"}, func(ws *Workspace) (M, int) {
			asked = append(asked, ws.ID)
			if ws.Dir == "." && left > 0 {
				left--
				return M{"workspace": ws.ID, "status": "fail"}, exitFailed
			}
			return M{"workspace": ws.ID, "status": "pass"}, exitOK
		})
		for _, row := range objs(reply["workspaces"]) {
			got = append(got, str(row, "status"))
		}
		if strings.Join(asked, " ") != c.asked || strings.Join(got, " ") != c.want || code != c.code || str(reply, "status") != either(code == exitOK, "pass", "fail") {
			t.Errorf("%s: asked %v, rows %v, exit %d %v", name, asked, got, code, reply["status"])
		}
	}
}
