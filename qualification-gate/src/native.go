// RR-7. Steps find compiler guards and the Node reporter first on PATH in <home>/bin/native.
// They catch accidental misuse. An absolute executable path bypasses PATH.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var nativeTools = []string{"xcodebuild", "gradle", "cmake", "cc", "c++", "gcc", "g++", "clang", "clang++", "cl", "msbuild", "swift", "swiftc", "go", "rustc", "node"}

func allNativeTools() []string { return append(slices.Clone(nativeTools), "cargo") }

func nativeDir() string { return p("bin", "native") }

func isNativeTool(name string) bool { return slices.Contains(allNativeTools(), name) }

// Guard Go on PATH too. Direct go tool compile skips GOFLAGS=-toolexec.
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

// The Go driver and its own cgo/link tools may compile C dependencies.
// Go QA rejects -vettool/-exec/-toolexec. Test programs have no such permission.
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

// Only a live compile lease (or the narrow cgo exception) authorizes work.
// Version and help requests are read-only.
func nativeMain(name string, args []string) int {
	real := realTool(name)
	if real == "" {
		fmt.Fprintf(os.Stderr, "gate: %s is not installed on this machine\n", name)
		return 127
	}
	if name == "node" {
		return nodeMain(real, args)
	}
	if name == "cargo" {
		return cargoMain(real, args)
	}
	question := len(args) == 1 && strings.Contains(" --version -version --help -help ", " "+args[0]+" ") || name == "go" && goReadOnly(args)
	if name == "rustc" {
		_, compile := compileAsked(expanded(args))
		question = question || !compile
	}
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

// cargoMain holds a script's Cargo to the policy a step line is held to: it neither cleans the build folder nor
// chooses its own --target-dir. Everything else passes through; gate-rustc admits the compile and the profile.
func cargoMain(real string, args []string) int {
	sub := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--target-dir" || strings.HasPrefix(a, "--target-dir=") {
			recordRefusal("cargo must not choose --target-dir")
			fmt.Fprintln(os.Stderr, "gate: refused: step must not choose --target-dir")
			return 1
		}
		if sub == "" && slices.Contains([]string{"-C", "-Z", "--color", "--config", "--explain", "--manifest-path"}, a) {
			i++ // its value is not the subcommand
			continue
		}
		if sub == "" && !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			sub = a
		}
	}
	if sub == "clean" {
		recordRefusal("cargo must not clean")
		fmt.Fprintln(os.Stderr, "gate: refused: step must not clean the build folder")
		return 1
	}
	return passThrough("gate: cargo:", real, args)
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

// Install every tool alias, copying if hard links are unavailable.
func installNative() error {
	if err := os.MkdirAll(nativeDir(), 0o755); err != nil {
		return err
	}
	for _, tool := range allNativeTools() {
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
