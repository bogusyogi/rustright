//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStepCannotStartBeforeItsOwnerIsRecorded(t *testing.T) {
	for _, allow := range []bool{false, true} {
		path := t.TempDir() + "/started"
		cmd := exec.Command("/bin/sh", "-c", `printf '%s' "$$" > "$1"`, "step", path)
		tree := ownTree(cmd)
		refusal := fmt.Errorf("cannot persist running marker")
		owner := 0
		err := tree.start(cmd, func(pid int) error {
			owner = pid
			if !allow {
				return refusal
			}
			return nil
		})
		if err == nil {
			err = cmd.Wait()
		}
		tree.close()
		got, readErr := os.ReadFile(path)
		if !allow {
			if err != refusal || owner <= 1 || !os.IsNotExist(readErr) {
				t.Fatalf("workload released without a recorded owner: pid=%d, result=%v, output=%q", owner, err, got)
			}
		} else if err != nil || owner <= 1 || string(got) != strconv.Itoa(owner) {
			t.Fatalf("recorded owner %d differs from the step %q: %v", owner, got, err)
		}
	}
}

// The table macOS answers from: one ps for every process, read once. It names
// this process's parent as the system does. Run on Linux too, where ps is the
// same command.
func TestThePsTableNamesAProcesssParent(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps here")
	}
	row, ok := psTable()[os.Getpid()]
	if !ok || row[0] != strconv.Itoa(os.Getppid()) || row[1] == "" {
		t.Fatalf("the table says %v for this process; its parent is %d", row, os.Getppid())
	}
}

// A step's command leads a session of its own: whatever runs in that session is
// in the step's tree, and a root that is not this process's session is not
// taken for it on that ground.
func TestAStepsSessionIsItsTree(t *testing.T) {
	sid := syscall.Getpgrp()
	if !inTree(sid) {
		t.Fatal("a process in the step's session was not taken as in its tree")
	}
	if inSession(sid + 1000000) {
		t.Fatal("another session was taken for this process's")
	}
}

// From the review of 9c854ca on the Dell, 11 December 2026 (finding 1.2b). A dead runner's record names the
// process group its step ran in. A number is given out again, after a restart and within one boot: a group is
// ended only if it was recorded on this boot and is still led by the process that started then.
func TestADeadRunnersGroupIsEndedOnlyWhileItIsStillTheGatesOwn(t *testing.T) {
	c := exec.Command("sleep", "30") // stands for someone else's process that now has the number
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() }()
	pid := float64(c.Process.Pid)
	own := M{"step_pid": pid, "boot": bootID(), "leader_start": leaderStart(c.Process.Pid)}
	if bootID() == "" || own["leader_start"] == "" {
		t.Fatalf("this machine gives no boot name or no start time: %q %q", bootID(), own["leader_start"])
	}
	if got := stepGroup(own); got != c.Process.Pid {
		t.Fatalf("a group recorded on this boot and led by the same process is the gate's own: got %d", got)
	}
	for what, state := range map[string]M{
		"recorded on another boot":          {"step_pid": pid, "boot": "another-boot", "leader_start": own["leader_start"]},
		"led by a process started later":    {"step_pid": pid, "boot": bootID(), "leader_start": "Thu Jan  1 00:00:00 1970"},
		"recorded by a gate before the fix": {"step_pid": pid},
		"with no process recorded":          {"boot": bootID()},
	} {
		if got := stepGroup(state); got != 0 {
			t.Fatalf("a group %s would have been ended: %d", what, got)
		}
	}
}

// The Dell review, 1.6: what the gate starts inherits a raised limit on open files, not the one the gate found
// (macOS gives 256). Go raises its own and hands the old one on unless the program sets it itself.
func TestWhatTheGateStartsMayOpenManyFiles(t *testing.T) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil || lim.Max < 512 {
		t.Skip("no limit to raise here:", lim, err)
	}
	defer syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 256, Max: lim.Max}); err != nil {
		t.Fatal(err)
	}
	got := raiseFileLimit()
	out, err := exec.Command("sh", "-c", "ulimit -n").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != fmt.Sprint(got) || got < 512 {
		t.Fatalf("a program the gate starts may open %s files; the gate set %d", strings.TrimSpace(string(out)), got)
	}
}

// The child deliberately leads its own session. A file lock distinguishes a
// live worker from a zombie without ever signalling a number from a file.
func TestCancellationEndsAChildInAnotherSession(t *testing.T) {
	const key = "GATE_TEST_DETACHED_DIR"
	if dir := os.Getenv(key); dir != "" {
		if os.Getenv("GATE_TEST_DETACHED_LEAF") == "1" {
			file, err := os.Create(dir + "/lease")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/started", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(dir + "/stop"); err == nil {
					return
				}
			}
			return
		}
		leaf := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		leaf.Env = append(os.Environ(), "GATE_TEST_DETACHED_LEAF=1")
		leaf.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := leaf.Start(); err != nil {
			t.Fatal(err)
		}
		_ = leaf.Wait()
		return
	}
	root := t.TempDir()
	defer os.WriteFile(root+"/stop", nil, 0600)
	other := exec.Command("sleep", "25")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	owner := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	owner.Env = append(os.Environ(), key+"="+root)
	tree := ownTree(owner)
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Process.Kill(); _ = owner.Wait() }()
	var pid int
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		raw, _ := os.ReadFile(root + "/started")
		if pid, _ = strconv.Atoi(string(raw)); pid > 1 {
			break
		}
	}
	group, err := syscall.Getpgid(pid)
	if err != nil || pid <= 1 || group != pid || group == owner.Process.Pid {
		t.Fatalf("missing alternate session %d, %d, %v", pid, group, err)
	}
	probe, err := os.Open(root + "/lease")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	try := func() error { return syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if err := try(); err != syscall.EWOULDBLOCK {
		t.Fatalf("no live child holding its lease: %v", err)
	}
	tree.endAll(owner, false)
	for until := time.Now().Add(2 * time.Second); try() != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("cancelled child still holds its lease outside the step group")
		}
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("unrelated session was signalled: %v", err)
	}
}
