// probe is a controlled external workload, not a pretend Rust compiler.
// Its append-only witness is independent of the gate's own success/caching reports.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func fatal(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func write(path string, b []byte) {
	fatal(os.MkdirAll(filepath.Dir(path), 0755))
	tmp, err := os.CreateTemp(filepath.Dir(path), ".probe-write-*")
	fatal(err)
	name := tmp.Name()
	_, err = tmp.Write(b)
	fatal(err)
	fatal(tmp.Close())
	// Test files are owned by this probe; Windows needs the prior destination
	// removed. Readiness markers are new files, so publication is atomic.
	_ = os.Remove(path)
	err = os.Rename(name, path)
	if err != nil {
		_ = os.Remove(name)
		fatal(err)
	}
}
func event(path, kind, label string, extra map[string]any) {
	row := map[string]any{"kind": kind, "label": label, "pid": os.Getpid(), "time_ns": time.Now().UnixNano(),
		"target": os.Getenv("GATE_TARGET_DIR"), "lease": os.Getenv("GATE_LEASE"), "lane": os.Getenv("GATE_LANE")}
	for k, v := range extra {
		row[k] = v
	}
	raw, err := json.Marshal(row)
	fatal(err)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	fatal(err)
	_, err = f.Write(append(raw, '\n'))
	fatal(err)
	fatal(f.Close())
}
func need(args []string, n int) {
	if len(args) < n {
		fatal(fmt.Errorf("probe: insufficient arguments: %v", args))
	}
}
func hold(args []string) {
	need(args, 5)
	event(args[1], "start", args[2], nil)
	write(args[3], []byte(strconv.Itoa(os.Getpid())))
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(args[4]); err == nil {
			event(args[1], "end", args[2], nil)
			return
		}
	}
	fatal(fmt.Errorf("probe hold deadline expired"))
}
func main() {
	args := os.Args[1:]
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe") {
	case "gh":
		os.Exit(fixtureGitHub(args))
	case "go":
		os.Exit(observeGo(args))
	case "git", "cargo", "rustc", "rustdoc", "clippy-driver":
		os.Exit(observeNativeTool(args))
	}
	need(args, 1)
	switch args[0] {
	case "pass":
		return
	case "fail":
		if len(args) > 1 {
			fmt.Fprintln(os.Stderr, args[1])
		}
		os.Exit(1)
	case "--version", "version":
		fmt.Println("rustright-test-probe 1")
		return
	case "fingerprint":
		need(args, 3)
		event(args[1], "call", args[2], nil)
		fmt.Println("rustright-test-probe fingerprint 1")
	case "check":
		need(args, 4)
		raw, err := os.ReadFile(args[3])
		fatal(err)
		sum := sha256.Sum256(raw)
		event(args[1], "start", args[2], map[string]any{"input_sha256": hex.EncodeToString(sum[:])})
		if strings.Contains(string(raw), "BAD") {
			fmt.Fprintln(os.Stderr, "declared input rejected: "+args[3])
			os.Exit(1)
		}
		event(args[1], "end", args[2], nil)
	case "step", "bundle":
		need(args, 5)
		raw, err := os.ReadFile(args[3])
		fatal(err)
		target := os.Getenv("GATE_TARGET_DIR")
		if target == "" {
			target = os.Getenv("CARGO_TARGET_DIR")
		}
		if target == "" {
			fatal(fmt.Errorf("step missing gate output directory"))
		}
		if args[0] == "bundle" {
			// Package the actual build products, not a second copy of their sources.
			need(args, 7)
			for _, product := range args[5:] {
				data, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(product)))
				fatal(err)
				raw = append(raw, data...)
			}
		}
		sum := sha256.Sum256(raw)
		event(args[1], "start", args[2], map[string]any{"input_sha256": hex.EncodeToString(sum[:])})
		out := args[4]
		if !filepath.IsAbs(out) {
			out = filepath.Join(target, filepath.FromSlash(out))
		}
		write(out, raw)
		event(args[1], "end", args[2], map[string]any{"output": out, "output_sha256": hex.EncodeToString(sum[:])})
	case "hold":
		hold(args)
	case "write":
		need(args, 3)
		write(args[1], []byte(args[2]))
	case "copy":
		need(args, 3)
		raw, err := os.ReadFile(args[1])
		fatal(err)
		write(args[2], raw)
	case "env":
		need(args, 3)
		m := map[string]string{}
		for _, k := range args[2:] {
			m[k] = os.Getenv(k)
		}
		raw, err := json.Marshal(m)
		fatal(err)
		write(args[1], raw)
	case "child":
		need(args, 5)
		self, err := os.Executable()
		fatal(err)
		c := exec.Command(self, "hold", args[1], args[2]+"-child", args[3], args[4])
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		fatal(c.Start())
		write(args[3]+".pid", []byte(strconv.Itoa(c.Process.Pid)))
		event(args[1], "start", args[2], map[string]any{"child_pid": c.Process.Pid})
		fatal(c.Wait())
		event(args[1], "end", args[2], nil)
	case "authorize":
		need(args, 5)
		event(args[1], "start", args[2], nil)
		c := exec.Command(args[3], "authorize", "--operation", args[4])
		raw, err := c.CombinedOutput()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				fatal(err)
			}
		}
		var answer any
		_ = json.Unmarshal(raw, &answer)
		event(args[1], "authorize", args[2], map[string]any{"code": code, "answer": answer, "raw": string(raw)})
		fmt.Print(string(raw))
		os.Exit(code)
	case "indirect-go":
		need(args, 5)
		output := args[4]
		if target := os.Getenv("GATE_TARGET_DIR"); target != "" {
			output = filepath.Join(target, "go-checker.a")
		}
		fatal(os.MkdirAll(filepath.Dir(output), 0o755))
		toolDir, err := exec.Command("go", "env", "GOTOOLDIR").Output()
		fatal(err)
		guard := filepath.Join(os.Getenv("GATE_HOME"), "bin", "gate-gotool"+filepath.Ext(os.Args[0]))
		compiler := filepath.Join(strings.TrimSpace(string(toolDir)), "compile"+filepath.Ext(os.Args[0]))
		// Compile one real leaf package without a repeated cold standard library.
		c := exec.Command(guard, compiler, "-p", "example.invalid/checker", "-pack", "-o", output, "main.go")
		raw, err := c.CombinedOutput()
		code := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				fatal(err)
			}
		}
		event(args[1], "go-child", args[2], map[string]any{"code": code, "output": output, "raw": string(raw)})
		fmt.Print(string(raw))
		// Both positive and negative use this script. It deliberately swallows
		// the child's status so the gate's own refusal witness is exercised.
	default:
		fatal(fmt.Errorf("unknown probe action %q", args[0]))
	}
}
