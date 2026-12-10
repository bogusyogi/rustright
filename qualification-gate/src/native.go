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

var nativeTools = []string{"xcodebuild", "gradle", "cmake", "clang", "clang++", "cl", "msbuild", "swift", "swiftc"}

func nativeDir() string { return p("bin", "native") }

func isNativeTool(name string) bool { return slices.Contains(nativeTools, name) }

// nativeMain runs the real tool only for a step that may compile, so never
// outside the gate, in a Class A check, a setup or test step, or a step that
// only signs; and while it runs it holds one token of the machine's one
// allowance, unless cargo or another native tool already holds one for it.
// A one-word question about the tool's version is not a build. Cargo goes
// through here too: it runs anywhere, and in a step that may compile it holds
// a token for the compile it runs itself, which the pool it hands on to the
// compilers does not count.
func nativeMain(name string, args []string) int {
	real := realTool(name)
	if real == "" {
		fmt.Fprintf(os.Stderr, "gate: %s is not installed on this machine\n", name)
		return 127
	}
	question := len(args) == 1 && strings.Contains(" --version -version --help -help ", " "+args[0]+" ")
	cargo := name == "cargo" // runs anywhere; in a compile step it holds a token for its own compile slot
	if !question {
		lease, why := liveLease("compile")
		root, _ := num(lease, "root")
		if why != "" && !cargo {
			recordRefusal(name + ": " + why)
			cwd, _ := os.Getwd()
			_ = os.MkdirAll(p("logs"), 0o755)
			appendLine(p("logs", "refused.log"), fmt.Sprintf("%s  tool=%s  lane=%s  folder=%s", time.Now().Format("2006-01-02 15:04:05"), name, os.Getenv("GATE_LANE"), cwd))
			fmt.Fprintf(os.Stderr, "gate: %s is only allowed inside a gate step that may compile (%s).\n  Build:  gate run --to build\n", name, why)
			return 1
		}
		if why == "" && os.Getenv("CARGO_PKG_NAME") == "" && !inTree(int(root), true) {
			give, err := holdToken(os.Getenv("CARGO_MAKEFLAGS"))
			if err != nil {
				fmt.Fprintf(os.Stderr, "gate: %s was not run: no token could be taken from the machine's allowance (%v)\n", name, err)
				return 1
			}
			defer give()
		}
	}
	return passThrough("gate: "+name+":", real, args)
}

// holdToken takes a token and, while this process holds it, holds a lock on
// a note of the pool, so a token whose holder was killed (a cancelled or
// capped step) is given back by reclaimTokens and the pool stays whole.
func holdToken(flags string) (func(), error) {
	give, err := takeToken(flags)
	lock := &OsLock{path: p("state", "held", fmt.Sprintf("%d-%s", os.Getpid(), randomHex(4)))}
	if err != nil || !lock.acquire() || os.WriteFile(lock.path+".pool", []byte(flags), 0o644) != nil {
		return give, err
	}
	return func() { remove(lock.path + ".pool"); give(); lock.release(); remove(lock.path) }, nil
}

// reclaimTokens gives back each token whose holder ended without doing so.
// A holder's note is removed before its token is given back, so a token is
// never given back twice; at worst one is lost until the pool is made anew.
func reclaimTokens() {
	for _, name := range namesIn(p("state", "held"), ".pool") {
		lock := &OsLock{path: p("state", "held", name)}
		if lock.acquire() {
			if flags := readText(lock.path + ".pool"); flags != "" && os.Remove(lock.path+".pool") == nil {
				giveToken(flags)
			}
			lock.release()
			remove(lock.path)
		}
	}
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
	for _, tool := range append(nativeTools, "cargo") {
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
