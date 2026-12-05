//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func TestShellPreservesQuotedCommandAndArguments(t *testing.T) {
	path, err := exec.LookPath("cmd.exe")
	if err != nil {
		t.Fatal(err)
	}
	cmd := shellCommand(fmt.Sprintf(`"%s" /d /c "echo two words"`, path))
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "two words" {
		t.Fatalf("quoted command: %q, %v", out, err)
	}
}
