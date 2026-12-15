// Log the delegated program's actual arguments, process identity and exit code.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"time"
)

func main() {
	p, err := os.Executable()
	if err != nil {
		panic(err)
	}
	raw, err := os.ReadFile(p + ".json")
	if err != nil {
		panic(err)
	}
	var c struct {
		Program      string `json:"program"`
		Ledger       string `json:"ledger"`
		ChangeTarget bool   `json:"change_target"`
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		panic(err)
	}
	args := slices.Clone(os.Args[1:])
	// Single injected fault at the process boundary, used only by the argv
	// sensitivity control. Cargo still runs and must return a real result.
	if c.ChangeTarget && len(args) > 0 && args[0] == "clippy" {
		if i := slices.Index(args, "--all-targets"); i >= 0 {
			args[i] = "--bins"
		}
	}
	cwd, _ := os.Getwd()
	row := map[string]any{"program": c.Program, "args": args, "requested": os.Args[1:], "cwd": cwd,
		"start_ns": time.Now().UnixNano(), "pid": os.Getpid()}
	cmd := exec.Command(c.Program, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	code := 0
	if cmd.Process != nil {
		row["child_pid"] = cmd.Process.Pid
	}
	if err != nil {
		if x, ok := err.(*exec.ExitError); ok {
			code = x.ExitCode()
		} else {
			code = 127
		}
	}
	row["code"] = code
	row["end_ns"] = time.Now().UnixNano()
	b, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	f, err := os.OpenFile(c.Ledger, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		panic(err)
	}
	if _, err = f.Write(append(b, '\n')); err != nil {
		panic(err)
	}
	if err = f.Close(); err != nil {
		panic(err)
	}
	os.Exit(code)
}
