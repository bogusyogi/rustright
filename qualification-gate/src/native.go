// Native build tools (RR-7). The gate binary, run under one of the names
// below, stands in for that tool. `gate standin install` puts these names in
// <home>/bin/native, and every step the gate starts has that folder first on
// its PATH. Like the Rust stand-in, this catches mistakes and skipped steps;
// it is not a wall: a program run by its full path is not seen.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var nativeTools = []string{"xcodebuild", "gradle", "cmake", "cc", "c++", "gcc", "g++", "clang", "clang++", "cl", "msbuild", "swift", "swiftc", "go"}

func nativeDir() string { return p("bin", "native") }

func isNativeTool(name string) bool { return slices.Contains(nativeTools, name) }

// GOFLAGS=-toolexec does not intercept `go tool compile`. The existing PATH guard also stands in for
// the Go driver so opaque scripts cannot use that route or override -toolexec during preflight.
// Direct Go QA starts the real Go executable itself; its children receive no product compile authority.
func goReadOnly(args []string) bool {
	if len(args) >= 2 && args[0] == "-C" {
		args = args[2:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "-C=") {
		args = args[1:]
	}
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "help", "version":
		return true
	case "env":
		return !slices.ContainsFunc(args[1:], func(a string) bool {
			return a == "-w" || a == "-u" || strings.HasPrefix(a, "-w=") || strings.HasPrefix(a, "-u=")
		})
	case "tool":
		return len(args) == 1 || len(args) == 3 && slices.Contains([]string{"compile", "asm", "cgo", "link", "vet"}, args[1]) && strings.HasPrefix(args[2], "-V")
	}
	return false
}

// Direct Go QA may compile its cgo dependencies without taking the Rust/native product lane. That permission
// belongs only to the owned Go command and its cgo/link tools, not to the test program or arbitrary children.
// It never grants the compile operation used by Cargo/rustc, CMake or other product build tools.
// Go QA's command validator refuses -vettool/-exec/-toolexec: user-supplied direct children must never be
// admitted here merely because their executable is named cgo or link.
func goNativeCaller(name string) bool {
	if !slices.Contains([]string{"cc", "c++", "gcc", "g++", "clang", "clang++"}, name) {
		return false
	}
	lease, why := liveLease("go-native")
	if why != "" {
		return false
	}
	root, _ := num(lease, "root")
	parent := os.Getppid()
	if parent == int(root) {
		return true
	}
	grandparent, tool := procOf(parent)
	tool = strings.TrimSuffix(strings.ToLower(filepath.Base(tool)), ".exe")
	return grandparent == int(root) && (tool == "cgo" || tool == "link")
}

// nativeMain runs the real tool only for a step that may compile, so never
// outside the gate, in a Class A check, a setup or test step, or a step that
// only signs. It runs on its job's own place in the machine's allowance: the
// one every running job has, or the one cargo gave the build script that
// started it. A one-word question about the tool's version is not a build.
func nativeMain(name string, args []string) int {
	real := realTool(name)
	if real == "" {
		fmt.Fprintf(os.Stderr, "gate: %s is not installed on this machine\n", name)
		return 127
	}
	question := len(args) == 1 && strings.Contains(" --version -version --help -help ", " "+args[0]+" ") || name == "go" && goReadOnly(args)
	if !question {
		if _, why := liveLease("compile"); why != "" && !goNativeCaller(name) {
			recordRefusal(name + ": " + why)
			cwd, _ := os.Getwd()
			_ = os.MkdirAll(p("logs"), 0o755)
			appendLine(p("logs", "refused.log"), fmt.Sprintf("%s  tool=%s  lane=%s  folder=%s", time.Now().Format("2006-01-02 15:04:05"), name, os.Getenv("GATE_LANE"), cwd))
			fmt.Fprintf(os.Stderr, "gate: %s is only allowed inside a gate step that may compile (%s).\n  Build:  gate run --to build\n", name, why)
			return 1
		}
	}
	return passThrough("gate: "+name+":", real, args)
}

// realTool is the first program of that name on PATH that is not a stand-in,
// this one or another gate home's (<home>/bin/native, beside its gate-rustc).
func realTool(name string) string {
	self, _ := os.Executable()
	me, _ := os.Stat(self)
	exts := []string{""}
	if exeSuffix != "" {
		exts = []string{".exe", ".cmd", ".bat"}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, ext := range exts {
			candidate, standins := filepath.Join(dir, name+ext), filepath.Join(dir, "..", "gate-rustc"+exeSuffix)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() && (me == nil || !os.SameFile(me, st)) && !isFile(standins) {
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
