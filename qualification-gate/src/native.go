// Native build tools (RR-7). The gate binary, run under one of the names
// below, stands in for that tool. `gate standin install` puts these names in
// <home>/bin/native, and every step the gate starts has that folder first on
// its PATH. Like the Rust stand-in, this catches mistakes and skipped steps;
// it is not a wall: a program run by its full path is not seen.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var nativeTools = []string{"xcodebuild", "gradle", "cmake", "clang", "clang++", "cl", "msbuild"}

func nativeDir() string { return p("bin", "native") }

func isNativeTool(name string) bool {
	for _, tool := range nativeTools {
		if name == tool {
			return true
		}
	}
	return false
}

// nativeMain runs the real tool only for a step that may compile, so never
// outside the gate, in a Class A check, a setup or test step, or a step that
// only signs; and while it runs it holds one token of the machine's one
// allowance, unless cargo or another native tool already holds one for it.
// A one-word question about the tool's version is not a build.
func nativeMain(name string, args []string) int {
	real := realTool(name)
	if real == "" {
		fmt.Fprintf(os.Stderr, "gate: %s is not installed on this machine\n", name)
		return 127
	}
	question := len(args) == 1 && strings.Contains(" --version -version --help -help ", " "+args[0]+" ")
	if !question {
		if _, why := liveLease("compile"); why != "" {
			recordRefusal(name + ": " + why)
			cwd, _ := os.Getwd()
			_ = os.MkdirAll(p("logs"), 0o755)
			appendLine(p("logs", "refused.log"), fmt.Sprintf("%s  tool=%s  lane=%s  folder=%s", time.Now().Format("2006-01-02 15:04:05"), name, os.Getenv("GATE_LANE"), cwd))
			fmt.Fprintf(os.Stderr, "gate: %s is only allowed inside a gate step that may compile (%s).\n  Build:  gate run --to build\n", name, why)
			return 1
		}
		if os.Getenv("CARGO_PKG_NAME") == "" && !underNativeTool() {
			give, err := takeToken(os.Getenv("CARGO_MAKEFLAGS"))
			if err != nil {
				fmt.Fprintf(os.Stderr, "gate: %s was not run: no token could be taken from the machine's allowance (%v)\n", name, err)
				return 1
			}
			defer give()
		}
	}
	cmd := exec.Command(real, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() >= 0 {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "gate: %s: %v\n", name, err)
		return 1
	}
	return 0
}

func parentOf(pid int) int { parent, _ := procOf(pid); return parent }

// underNativeTool: a native tool started this one, inside this step, and
// already holds the token for both.
func underNativeTool() bool {
	lease, _ := liveLease("compile")
	root, _ := num(lease, "root")
	for pid, hops := os.Getppid(), 0; pid > 1 && hops < 64; hops++ {
		parent, name := procOf(pid)
		if isNativeTool(strings.TrimSuffix(strings.ToLower(filepath.Base(name)), ".exe")) {
			return true
		}
		if pid == int(root) {
			return false
		}
		pid = parent
	}
	return false
}

// realTool is the first program of that name on PATH that is not a stand-in.
func realTool(name string) string {
	self, _ := os.Executable()
	me, _ := os.Stat(self)
	exts := []string{""}
	if exeSuffix != "" {
		exts = []string{".exe", ".cmd", ".bat"}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, ext := range exts {
			candidate := filepath.Join(dir, name+ext)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() && (me == nil || !os.SameFile(me, st)) {
				return candidate
			}
		}
	}
	return ""
}

// installNative links (or copies) the installed stand-in under every native
// tool's name.
func installNative() error {
	if err := os.MkdirAll(nativeDir(), 0o755); err != nil {
		return err
	}
	for _, tool := range nativeTools {
		dest := filepath.Join(nativeDir(), tool+exeSuffix)
		remove(dest)
		if os.Link(standinInstalled(), dest) != nil {
			if err := copyFile(standinInstalled(), dest); err != nil {
				return err
			}
			_ = os.Chmod(dest, 0o755)
		}
	}
	return nil
}
