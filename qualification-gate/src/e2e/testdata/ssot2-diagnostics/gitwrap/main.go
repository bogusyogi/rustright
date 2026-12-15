// gitwrap stands in front of the real git program on PATH: it appends one JSON line with its arguments to the
// ledger named by SSOT2_GIT_LEDGER, then runs the real git (SSOT2_GIT_REAL) with the same arguments, input and
// output, and exits with its status. It changes nothing a caller sees.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
)

func main() {
	if ledger := os.Getenv("SSOT2_GIT_LEDGER"); ledger != "" {
		row, _ := json.Marshal(map[string]any{"args": os.Args[1:]})
		if f, err := os.OpenFile(ledger, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.Write(append(row, '\n'))
			_ = f.Close()
		}
	}
	c := exec.Command(os.Getenv("SSOT2_GIT_REAL"), os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Stderr.WriteString("gitwrap: " + err.Error() + "\n")
		os.Exit(127)
	}
}
