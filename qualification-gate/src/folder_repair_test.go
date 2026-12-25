package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// A test binary started as "hold-lock-for-p044 <lock>" takes that lock and keeps it until it is ended.
func init() {
	if len(os.Args) == 3 && os.Args[1] == "hold-lock-for-p044" {
		if !(&OsLock{path: os.Args[2]}).acquire() {
			os.Exit(1)
		}
		fmt.Println("held")
		time.Sleep(time.Hour)
		os.Exit(0)
	}
}

// TestP044 gate cancel does not report a run cancelled while its folder is still held: a run that survives the kill is not cancelled.
func TestP044(t *testing.T) {
	isolatedGate(t)
	if err := os.MkdirAll(p("running"), 0o755); err != nil {
		t.Fatal(err)
	}
	// holder starts a process that holds the run's lock; its pid is what the run's record names.
	holder := func(t *testing.T, id string) *exec.Cmd {
		hold := exec.Command(os.Args[0], "hold-lock-for-p044", p("running", id+".lock"))
		out, err := hold.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := hold.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hold.Process.Kill(); _ = hold.Wait() })
		if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
			t.Fatalf("the holder did not take its lock: %q", line)
		}
		return hold
	}
	t.Run("still held after the kill", func(t *testing.T) {
		id := "p044-stuck"
		holder(t, id) // its pid is not the record's: nothing ends it, so the run keeps its folder
		if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": 999999999}); err != nil {
			t.Fatal(err)
		}
		if code := cmdCancel([]string{id}); code == exitOK {
			t.Fatalf("cancel reported the run cancelled (exit %d) while its folder is still held", code)
		}
	})
	t.Run("ended by the stop", func(t *testing.T) {
		id := "p044-ends"
		hold := holder(t, id)
		if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": hold.Process.Pid}); err != nil {
			t.Fatal(err)
		}
		if code := cmdCancel([]string{id}); code != exitOK {
			t.Fatalf("cancel of a run that ends did not report it cancelled: exit %d", code)
		}
	})
}
