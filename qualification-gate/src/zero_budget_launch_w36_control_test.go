package main

import (
	"os"
	"path/filepath"
	"testing"
)

func checkNativeLaunchBudget(t *testing.T, budget float64) (int, bool, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "new", "inert.log")
	code, _, timedOut := runLogged("inert native test binary", true, dir, Env{}, log, budget, exe, "-test.run=^$")
	return code, timedOut, log
}

func TestNativeLauncherWithTimeStartsInertProcess(t *testing.T) {
	code, timedOut, log := checkNativeLaunchBudget(t, 30)
	if code != 0 || timedOut || !exists(log) {
		t.Fatalf("legitimate process did not finish and log normally: code=%d timeout=%v", code, timedOut)
	}
}
