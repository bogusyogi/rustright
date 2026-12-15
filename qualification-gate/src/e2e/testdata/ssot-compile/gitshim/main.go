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
	if marker, err := os.ReadFile(os.Getenv("SSOT_GIT_CALLS") + ".inject"); err == nil {
		repo := string(marker)
		if once, err := os.OpenFile(os.Getenv("SSOT_GIT_CALLS")+".injected", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
			once.Close()
			me, err := os.Executable()
			if err != nil {
				panic(err)
			}
			extra := exec.Command(me, "-C", repo, "ls-tree", "HEAD", "--", "data/file-000.txt")
			if raw, err := extra.CombinedOutput(); err != nil || !strings.Contains(string(raw), "data/file-000.txt") {
				panic("injected git lookup failed: " + string(raw))
			}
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
