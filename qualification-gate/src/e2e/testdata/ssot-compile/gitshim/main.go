// Command gitshim stands in for git on a test's PATH: it appends one line per call (the arguments, joined by
// the unit separator) to the file named by SSOT_GIT_CALLS and then runs the real git, named by SSOT_REAL_GIT,
// with the same arguments, input and output, ending as it ends.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if log := os.Getenv("SSOT_GIT_CALLS"); log != "" {
		if f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, strings.Join(os.Args[1:], "\x1f"))
			f.Close()
		}
	}
	c := exec.Command(os.Getenv("SSOT_REAL_GIT"), os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "gitshim:", err)
		os.Exit(127)
	}
}
