package main

import (
	"bytes"
	"encoding/json"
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

func writeFakeTool(t *testing.T, dir, name, shBody, cmdBody string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		full := filepath.Join(dir, name+".cmd")
		if err := os.WriteFile(full, []byte("@echo off\r\n"+cmdBody), 0o755); err != nil {
			t.Fatal(err)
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
		"gate.json": `{
  "checks": [{"id": "standard", "standard": true}],
  "workspaces": [
    {"id": "desk", "dir": "desk", "reads": ["desk"], "b": ["cargo clippy --workspace --locked --release --all-targets -- -D warnings", "cargo test --workspace --locked --release --no-run"], "build": ["cargo build --workspace --locked --release"], "tests": ["cargo test --workspace --locked --release"]},
    {"id": "tool", "dir": "tool", "kind": "go", "toolchain": "go1.27.5", "reads": ["tool"], "tests": ["go test ./..."]},
    {"id": "web", "dir": "web", "kind": "node", "reads": ["web"], "tests": ["node -e 1"]}
  ]
}`,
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
		"gate.json":  `{"checks":[{"id":"standard","standard":true}],"workspaces":[{"id":"app","dir":".","reads":["Cargo.toml"],"b":["cargo clippy --workspace --locked --release --all-targets -- -D warnings","cargo test --workspace --locked --release --no-run"],"build":["cargo build --workspace --locked --release"],"tests":["cargo test --workspace --locked --release"]}]}`,
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
	})
	code, reply := captureFetchJSON(t, noLockRepo)
	rows := objs(reply["workspaces"])
	if code != exitFailed || len(rows) == 0 || !strings.Contains(str(rows[0], "tail"), "Cargo.lock") {
		t.Fatalf("expected failure for missing Cargo.lock, got code=%d reply=%v", code, reply)
	}

	// Mutating a committed file during fetch must fail closed via copyDiffers.
	mutRepo := initFetchRepo(t, map[string]string{
		"gate.json":  `{"checks":[{"id":"standard","standard":true}],"workspaces":[{"id":"app","dir":".","reads":["Cargo.toml","Cargo.lock"],"b":["cargo clippy --workspace --locked --release --all-targets -- -D warnings","cargo test --workspace --locked --release --no-run"],"build":["cargo build --workspace --locked --release"],"tests":["cargo test --workspace --locked --release"]}]}`,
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
