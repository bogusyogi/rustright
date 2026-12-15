// wrapper stands in as a caller's RUSTC_WRAPPER (as sccache is): Cargo runs it with the compiler's command line. It
// records that it was run, in the way sccache keeps its own numbered cache folders (<SCCACHE_DIR>/g/099/used), and
// then runs the compiler it was given.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	if dir := os.Getenv("SCCACHE_DIR"); dir != "" {
		used := filepath.Join(dir, "g", "099")
		if os.MkdirAll(used, 0o755) == nil {
			if f, err := os.OpenFile(filepath.Join(used, "used"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				_, _ = f.WriteString("run\n")
				_ = f.Close()
			}
		}
	}
	c := exec.Command(os.Args[1], os.Args[2:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(127)
	}
}
