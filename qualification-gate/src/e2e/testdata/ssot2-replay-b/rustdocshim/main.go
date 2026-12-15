//go:build ignore

// A rustdoc that notes what it was handed and runs the next rustdoc on the PATH. Each call leaves a file
// call-<pid> in the folder SHIMLOG names: the first argument's shape and, when the first argument is a response
// file (@path), the size of what it holds and whether it holds the marker SHIMMARK names.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	self, _ := os.Executable()
	me, _ := os.Stat(self)
	args := os.Args[1:]
	if dir := os.Getenv("SHIMLOG"); dir != "" {
		line := "plain"
		if len(args) > 0 {
			if name, ok := strings.CutPrefix(args[0], "@"); ok {
				raw, err := os.ReadFile(name)
				line = fmt.Sprintf("argfile bytes=%d readable=%v marker=%v", len(raw), err == nil, os.Getenv("SHIMMARK") != "" && strings.Contains(string(raw), os.Getenv("SHIMMARK")))
			}
		}
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("call-%d", os.Getpid())), []byte(line+"\n"), 0o644)
	}
	suffix := ""
	if filepath.Ext(self) == ".exe" {
		suffix = ".exe"
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		candidate := filepath.Join(dir, "rustdoc"+suffix)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() && (me == nil || !os.SameFile(me, st)) {
			c := exec.Command(candidate, args...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					os.Exit(ee.ExitCode())
				}
				fmt.Fprintln(os.Stderr, "shim:", err)
				os.Exit(127)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "shim: no real rustdoc on the PATH")
	os.Exit(127)
}
