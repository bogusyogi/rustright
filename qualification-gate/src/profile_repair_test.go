package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"testing"
	"time"
)

// TestProfilePlanning is a measurement, not a check: where a dry-run preflight of the real RightKit spends its time.
func TestProfilePlanning(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	repo := filepath.Join(t.TempDir(), "rightkit")
	if out, err := exec.Command("git", "clone", "-q", "--depth", "1", "--branch", "candidate/full-build", "https://github.com/bogusyogi/rightkit", repo).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	profile := filepath.Join(t.TempDir(), "cpu.out")
	file, err := os.Create(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		os.Stdout = null
		began := time.Now()
		code := cliMain([]string{"preflight", repo, "--workspace", "rightkit-logs", "--dry-run"})
		os.Stdout = saved
		t.Logf("dry-run preflight: exit %d in %v", code, time.Since(began))
	}
	pprof.StopCPUProfile()
	_ = file.Close()
	self, _ := os.Executable()
	for _, how := range [][]string{{"-top", "-cum", "-nodecount=60"}, {"-top", "-nodecount=30"}, {"-peek", `regexp.\(\*Regexp\).(FindAllStringSubmatch|MatchString|FindStringSubmatch|FindAllString|ReplaceAllString)$`}} {
		out, _ := exec.Command("go", append(append([]string{"tool", "pprof"}, how...), self, profile)...).CombinedOutput()
		t.Logf("pprof %v\n%s", how, out)
	}
}
