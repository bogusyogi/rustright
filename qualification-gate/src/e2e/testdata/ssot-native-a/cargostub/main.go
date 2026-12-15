// cargostub stands in for cargo in one test: it writes the final arguments of each call, with the lane the gate
// gave it, to argv.jsonl beside itself, and for a step's lane ends at once. Any other call (the gate's own
// questions about the toolchain) is passed to the real cargo named in real.txt.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	exe, _ := os.Executable()
	dir := filepath.Dir(exe)
	lane := os.Getenv("GATE_LANE")
	cwd, _ := os.Getwd()
	line, _ := json.Marshal(map[string]any{"args": os.Args[1:], "lane": lane, "cwd": cwd})
	if f, err := os.OpenFile(filepath.Join(dir, "argv.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
	switch lane {
	case "b", "build", "test", "package":
		return
	}
	real, _ := os.ReadFile(filepath.Join(dir, "real.txt"))
	c := exec.Command(strings.TrimSpace(string(real)), os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(127)
	}
}
