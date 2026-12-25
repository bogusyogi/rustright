package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// TestP233 proves an option given twice is refused even when its first value is empty, and that a repeatable option is not.
func TestP233(t *testing.T) {
	if _, err := parseArgs([]string{"--commit", "", "--commit", "abc"}, []string{"commit"}, nil); err == nil {
		t.Error("--commit '' --commit abc: the option given twice is accepted")
	}
	if _, err := parseArgs([]string{"--workspace", "a", "--workspace", "b"}, []string{"workspace"}, nil); err != nil {
		t.Errorf("--workspace is repeatable, but was refused: %v", err)
	}
}

// TestP180 proves the output of a failed step shows its command and its exit code, in the step list and in the Class A FAIL line.
func TestP180(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = write
	printSteps([]M{{"name": "setup:tools", "status": "fail", "cmd": "cargo install --locked clippy-tool", "exit": 3, "tail": "error: no"}}, "")
	printRun(M{"class_a": M{"checks": []M{{"id": "clippy", "status": "fail", "exit": 2, "log": "l.log", "cmd": "cargo clippy --workspace --locked --release"}}}})
	os.Stdout = old
	write.Close()
	out, _ := io.ReadAll(read)
	text := string(out)
	for _, want := range []string{"cargo install --locked clippy-tool", "exit 3", "cargo clippy --workspace --locked --release", "exit 2"} {
		if !strings.Contains(text, want) {
			t.Errorf("the output does not show %q:\n%s", want, text)
		}
	}
}
