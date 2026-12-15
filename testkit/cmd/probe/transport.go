package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The observer always delegates to the real tool named in its owned sidecar.
// It records process invocation independently of gate status and Cargo JSON.
func observeNativeTool(args []string) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	raw, err := os.ReadFile(self + ".json")
	var config struct {
		Program, Ledger string
		ObserveRustup   bool
	}
	if err != nil || json.Unmarshal(raw, &config) != nil || config.Program == "" || config.Ledger == "" {
		fmt.Fprintln(os.Stderr, "native observer has no real tool/ledger binding")
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(self)), ".exe")
	event(config.Ledger, "call", name, map[string]any{"args": args, "cwd": cwd, "program": config.Program, "workspace": os.Getenv("GATE_WORKSPACE")})
	c := exec.Command(config.Program, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if config.ObserveRustup {
		// This opt-in records the real rustup proxy, including a refusal with
		// auto-install disabled. It never substitutes a compiler or installer.
		// The parent can interrupt only this owned delegate after real progress.
		c.Stderr = nil
		stderr, err := c.StderrPipe()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		auto, set := os.LookupEnv("RUSTUP_AUTO_INSTALL")
		fields := func() map[string]any {
			return map[string]any{"args": args, "cwd": cwd, "program": config.Program,
				"parent_pid": os.Getppid(), "child_pid": c.Process.Pid, "time_ms": time.Now().UnixMilli(),
				"rustup_home": os.Getenv("RUSTUP_HOME"), "auto_install_set": set, "auto_install": auto}
		}
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		event(config.Ledger, "rustup-start", name, fields())
		progress := &rustupProgress{ledger: config.Ledger, label: name, fields: fields}
		_, readErr := io.Copy(os.Stderr, io.TeeReader(stderr, progress))
		progress.flush()
		err = c.Wait()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				fmt.Fprintln(os.Stderr, err)
				code = 2
			}
		}
		if readErr != nil {
			fmt.Fprintln(os.Stderr, readErr)
			code = 2
		}
		ended := fields()
		ended["code"] = code
		event(config.Ledger, "rustup-exit", name, ended)
		return code
	}
	if err := c.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return e.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

// Rustup 1.28 names each component it fetches and installs; Rustup 1.29 says only
// how many it is downloading.
var rustupMilestone = regexp.MustCompile(`syncing channel updates|(downloading|installing) (component\b|\d+ components?\b)`)

// Retain only bounded, nonsecret installer progress. All bytes still reach
// the real command's stderr; arbitrary diagnostics are not copied to a ledger.
type rustupProgress struct {
	ledger, label string
	fields        func() map[string]any
	line          []byte
	count         int
}

func (p *rustupProgress) Write(raw []byte) (int, error) {
	for _, b := range raw {
		if b == '\n' || b == '\r' {
			p.flush()
		} else if len(p.line) < 4096 {
			p.line = append(p.line, b)
		}
	}
	return len(raw), nil
}

func (p *rustupProgress) flush() {
	line := strings.TrimSpace(string(p.line))
	p.line = p.line[:0]
	if p.count >= 32 || !rustupMilestone.MatchString(line) {
		return
	}
	fields := p.fields()
	fields["message"] = line
	event(p.ledger, "rustup-progress", p.label, fields)
	p.count++
}

// This is a controlled external GitHub transport, never a gate or compiler.
// It makes the real gate's request/binding behavior observable without sending
// any remote mutation. A hosted conclusion still requires the actual workflow.
func fixtureGitHub(args []string) int {
	ledger, slug := os.Getenv("RR_GH_LEDGER"), os.Getenv("RR_GH_SLUG")
	if ledger == "" || slug == "" {
		fmt.Fprintln(os.Stderr, "fixture gh has no explicit owned transport")
		return 2
	}
	event(ledger, "call", "gh", map[string]any{"args": args})
	endpoint, method := "", "GET"
	for i, arg := range args {
		if strings.HasPrefix(arg, "repos/") {
			endpoint = arg
		}
		if (arg == "-X" || arg == "--method") && i+1 < len(args) {
			method = args[i+1]
		}
	}
	if len(args) == 0 || args[0] != "api" {
		fmt.Fprintln(os.Stderr, "unexpected fixture gh command")
		return 2
	}
	base := "repos/" + slug
	switch {
	case method == "GET" && endpoint == base:
		fmt.Println("false")
	case method == "GET" && strings.HasPrefix(endpoint, base+"/commits/"):
		fmt.Println(strings.TrimPrefix(endpoint, base+"/commits/"))
	case method == "POST" && endpoint == base+"/actions/workflows/ci.yml/dispatches":
		fmt.Println("{\"workflow_run_id\":27100000001}")
	case method == "POST" && endpoint == base+"/git/commits":
		fmt.Println(strings.Repeat("a", 40))
	case method == "POST" && endpoint == base+"/git/refs":
		fmt.Println("{}")
	default:
		fmt.Fprintf(os.Stderr, "unrecognized fixture GitHub request: %v\n", args)
		return 2
	}
	return 0
}

// Observe the real Go entry as well as its test-binary witness. A test can fail
// before its body, so absence of that body's witness alone cannot prove that
// ci-only avoided local Go compilation.
func observeGo(args []string) int {
	ledger, realGo := os.Getenv("RR_GO_LEDGER"), os.Getenv("RR_REAL_GO")
	if ledger == "" || realGo == "" {
		fmt.Fprintln(os.Stderr, "Go observer requires an explicit real compiler and owned ledger")
		return 2
	}
	event(ledger, "call", "go", map[string]any{"args": args})
	c := exec.Command(realGo, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return e.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}
