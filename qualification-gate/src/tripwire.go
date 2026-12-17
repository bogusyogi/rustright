// Stage 1 compiles nothing. A check row, a fingerprint or a setup step that reaches rustc or rustdoc through Cargo
// finds this program there: RUSTC_WRAPPER and RUSTDOC name it, and GATE_TRIPWIRE is set only in Stage 1. A version
// or capability question is answered by the real tool; anything that compiles is refused. Stage 2 sets an empty RUSTC_WRAPPER and no RUSTDOC.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func tripwireEnv(env Env) Env {
	self, _ := os.Executable()
	return env.with("RUSTC_WRAPPER", self, "RUSTDOC", self, "GATE_TRIPWIRE", "1")
}

// tripwireCalled is whether Cargo ran this program as its rustc wrapper (rustc's path first) or as rustdoc (options first).
func tripwireCalled(args []string) bool {
	tool := ""
	if len(args) > 0 {
		tool = strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	}
	return os.Getenv("GATE_TRIPWIRE") != "" && (tool == "rustc" || tool == "rustdoc" || strings.HasPrefix(tool, "-") || strings.HasPrefix(tool, "@"))
}

func tripwireMain(args []string) int {
	line, crate, probe := expanded(args), "", false
	for i, a := range line {
		value := strings.TrimPrefix(a, "--print=")
		if a == "--print" && i+1 < len(line) {
			value = line[i+1]
		}
		switch {
		case a == "--crate-name" && i+1 < len(line):
			crate = line[i+1]
		case a == "-vV" || a == "-V" || a == "--version":
			probe = true
		case a == "--print" || value != a: // linking questions still link
			probe = probe || value != "link-args" && value != "native-static-libs"
			crate = either(value == "link-args" || value == "native-static-libs", "link", crate)
		}
	}
	if !probe || crate != "" && crate != "___" {
		recordRefusal("compile in preflight: " + crate)
		fmt.Fprintln(os.Stderr, "gate: preflight compiles no Rust (crate "+crate+"): a check or setup step must not build. Move the command to a workspace's 'b' or 'build' step.")
		return 1
	}
	prog, rest := args[0], args[1:]
	if strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "@") { // Cargo ran this as rustdoc, or as rustc for a doctest
		prog, rest = realTool(either(slices.Contains(line, "-"), "rustc", "rustdoc")), args
	}
	cmd := exec.Command(prog, rest...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() >= 0 {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "gate:", err)
		return 1
	}
	return 0
}

// recordRefusal tells the step's runner a refusal happened, even if the script around the compiler ignores its failure.
func recordRefusal(reason string) {
	if path := os.Getenv("GATE_REFUSAL_WITNESS"); path != "" {
		if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600); err == nil {
			_, _ = fmt.Fprintln(f, reason)
			_ = f.Close()
		}
	}
}

// expanded is the compiler's arguments with each response file (@file) read in, one argument a line.
func expanded(args []string) (out []string) {
	for _, a := range args {
		if name, ok := strings.CutPrefix(a, "@"); ok && isFile(name) {
			out = append(out, strings.Split(strings.TrimRight(strings.ReplaceAll(readText(name), "\r\n", "\n"), "\n"), "\n")...)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// realTool is the first program of that name on PATH that is not a gate home's shim (<home>/bin/native).
func realTool(name string) string {
	exts := either(exeSuffix != "", []string{".exe", ".cmd", ".bat"}, []string{""})
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, ext := range exts {
			if st, err := os.Stat(filepath.Join(dir, name+ext)); err == nil && !st.IsDir() && !strings.HasSuffix(filepath.ToSlash(dir), "/bin/native") {
				return filepath.Join(dir, name+ext)
			}
		}
	}
	return ""
}

// An earlier gate put this block in Cargo's config to refuse every compile outside the gate. `gate standin unblock` takes it out.
const (
	blockBegin = "# simple-gate: begin (added by `gate standin block`)"
	blockEnd   = "# simple-gate: end"
)

var blockRe = regexp.MustCompile(`(?s)` + regexp.QuoteMeta(blockBegin) + `.*?` + regexp.QuoteMeta(blockEnd) + `\n?`)

func cargoConfig() string {
	cargoHome := os.Getenv("CARGO_HOME")
	if cargoHome == "" {
		h, _ := os.UserHomeDir()
		cargoHome = filepath.Join(h, ".cargo")
	}
	return filepath.Join(cargoHome, "config.toml")
}

func readText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func cmdStandin(args []string) int {
	config := cargoConfig()
	text := readText(config)
	switch {
	case len(args) == 1 && args[0] == "status":
		fmt.Printf("Cargo config: %s\nthe gate's old block in it: %s\n", config, either(strings.Contains(text, blockBegin), "present (gate standin unblock)", "none"))
	case len(args) == 1 && args[0] == "unblock":
		if updated := blockRe.ReplaceAllString(text, ""); updated != text {
			if err := writeBytes(config, []byte(either(strings.TrimSpace(updated) != "", strings.TrimRight(updated, " \t\r\n")+"\n", ""))); err != nil {
				eprint(err.Error())
				return exitUsage
			}
			fmt.Println("removed the gate's block from " + config)
		} else {
			fmt.Println("no gate block in " + config)
		}
	default:
		eprint("usage: gate standin unblock|status")
		return exitUsage
	}
	return exitOK
}
