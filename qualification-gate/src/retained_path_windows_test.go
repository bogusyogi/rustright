package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func init() {
	if os.Getenv("CARGO_CRATE_NAME") != "retained_findstr_fixture" || os.Getenv("GATE_TEST_FINDSTR") != "yes" {
		return
	}
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/D", "/C", "findstr needle")
	cmd.Stdin = strings.NewReader("needle\r\n")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if cmd.Run() != nil {
		os.Exit(51)
	}
	os.Exit(0)
}

func TestRetainedWindowsFindstr(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const cmd = "cargo test --tests"
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatal("invalid test command")
	}
	set := testSet{Exes: []testExe{{Name: "retained_findstr_fixture", Kind: "test", Exe: exe, Dir: dir}}}
	for i := 0; i < 100; i++ {
		p, err := os.MkdirTemp(dir, strings.Repeat("static", 10))
		if err != nil {
			t.Fatal(err)
		}
		set.Launch.Paths = append(set.Launch.Paths, p, p)
	}
	if err := writeJSON(testExesFile(dir), map[string]testSet{c.key(): set}); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "test.log")
	env := stepEnv(nil).with("GATE_TEST_FINDSTR", "yes", "PATH", filepath.Join(os.Getenv("SystemRoot"), "System32"))
	code, _, timed, handled := runTestExes(cmd, dir, dir, env, log, 30)
	if code != 0 || timed || !handled || !strings.Contains(readText(log), "needle") {
		t.Fatalf("retained findstr code=%d timed=%t handled=%t: %s", code, timed, handled, readText(log))
	}
}
