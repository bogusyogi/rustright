//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A test binary started as "stop-ignoring-p246" watches for stop requests, ignores them, and starts a child that must end with it.
func init() {
	if len(os.Args) == 2 && os.Args[1] == "stop-ignoring-p246" {
		watchStopSignals()
		child := exec.Command("sleep", "60")
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		fmt.Printf("child %d\n", child.Process.Pid)
		time.Sleep(time.Hour)
		os.Exit(0)
	}
}

// TestP246 a second interrupt ends a process that ignores the first, with its children (P246, 26 December 2026).
func TestP246(t *testing.T) {
	cmd := exec.Command(os.Args[0], "stop-ignoring-p246")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, _ := bufio.NewReader(out).ReadString('\n')
	child, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "child ")))
	if err != nil {
		t.Fatalf("the process did not start its child: %q", line)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	_ = cmd.Process.Signal(os.Interrupt)
	time.Sleep(300 * time.Millisecond)
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a second interrupt did not end a process that ignores the first")
	}
	for end := time.Now().Add(2 * time.Second); syscall.Kill(child, 0) == nil && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
	}
	if syscall.Kill(child, 0) == nil {
		t.Errorf("the child %d of the ended process is still running", child)
	}
}
