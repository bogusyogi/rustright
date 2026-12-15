// Controlled external GitHub transport and delegating real-Go observer.
// This executable is never a gate or a compiler substitute.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func logCall(path, tool string, args []string) {
	if path == "" {
		fmt.Fprintln(os.Stderr, "missing owned observer ledger")
		os.Exit(2)
	}
	b, _ := json.Marshal(map[string]any{"tool": tool, "args": args, "time_ns": time.Now().UnixNano(), "pid": os.Getpid()})
	f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		panic(e)
	}
	_, e = f.Write(append(b, '\n'))
	if e != nil {
		panic(e)
	}
	if e = f.Close(); e != nil {
		panic(e)
	}
}

func main() {
	args := os.Args[1:]
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
	if name == "go" {
		logCall(os.Getenv("RR_GO_LEDGER"), "go", args)
		real := os.Getenv("RR_REAL_GO")
		if real == "" {
			fmt.Fprintln(os.Stderr, "no real Go binding")
			os.Exit(2)
		}
		c := exec.Command(real, args...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if e := c.Run(); e != nil {
			if x, ok := e.(*exec.ExitError); ok {
				os.Exit(x.ExitCode())
			}
			fmt.Fprintln(os.Stderr, e)
			os.Exit(2)
		}
		return
	}
	if name != "gh" {
		fmt.Fprintln(os.Stderr, "observer must be named gh or go")
		os.Exit(2)
	}
	logCall(os.Getenv("RR_GH_LEDGER"), "gh", args)
	modeBytes, _ := os.ReadFile(os.Getenv("RR_GH_MODE"))
	mode := strings.TrimSpace(string(modeBytes))
	slug := os.Getenv("RR_GH_SLUG")
	base := "repos/" + slug
	endpoint, method := "", "GET"
	for i, a := range args {
		if strings.HasPrefix(a, "repos/") {
			endpoint = a
		}
		if (a == "-X" || a == "--method") && i+1 < len(args) {
			method = args[i+1]
		}
	}
	if len(args) == 0 || args[0] != "api" || slug == "" {
		fmt.Fprintln(os.Stderr, "unexpected transport invocation")
		os.Exit(2)
	}
	switch {
	case method == "GET" && endpoint == base:
		if mode == "private" {
			fmt.Println("true")
		} else {
			fmt.Println("false")
		}
	case method == "GET" && strings.HasPrefix(endpoint, base+"/commits/"):
		if mode == "wrong-commit" {
			fmt.Println(strings.Repeat("0", 40))
		} else {
			fmt.Println(strings.TrimPrefix(endpoint, base+"/commits/"))
		}
	case method == "POST" && endpoint == base+"/actions/workflows/ci.yml/dispatches":
		if mode == "ambiguous" {
			fmt.Fprintln(os.Stderr, "controlled transport failure after possible dispatch")
			os.Exit(1)
		}
		if mode == "missing-run-id" {
			fmt.Println("{}")
		} else {
			fmt.Println("{\"workflow_run_id\":27100000001}")
		}
	case method == "POST" && endpoint == base+"/git/commits":
		fmt.Println(strings.Repeat("a", 40))
	case method == "POST" && endpoint == base+"/git/refs":
		fmt.Println("{}")
	default:
		fmt.Fprintf(os.Stderr, "unexpected controlled GitHub request: %v\n", args)
		os.Exit(2)
	}
}
