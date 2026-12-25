// Stage 1 compiles nothing. A check row, a fingerprint or a setup step that reaches rustc or rustdoc through Cargo finds this program there: RUSTC_WRAPPER and RUSTDOC name it, and GATE_TRIPWIRE is
// set only in Stage 1 and in test steps. A version or capability question is answered by the real tool; anything that compiles is refused. Stage 2 sets an empty RUSTC_WRAPPER and no RUSTDOC.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	if tool == "rustc" || tool == "clippy-driver" { // Cargo's own config names Gate as the wrapper: a compile outside Gate
		return true
	}
	return os.Getenv("GATE_TRIPWIRE") != "" && (tool == "rustdoc" || strings.HasPrefix(tool, "-") || strings.HasPrefix(tool, "@"))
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
	if os.Getenv("GATE_TRIPWIRE") == "" && (!probe || crate != "" && crate != "___") {
		folder, _ := sharedRoot()
		fmt.Fprintln(os.Stderr, "gate: Rust is compiled only by `gate build` on this machine, in its one build folder "+folder+". This compile (crate "+crate+") was started outside Gate and is refused.")
		return 1
	}
	if os.Getenv("GATE_TRIPWIRE") == "test" && (!probe || crate != "" && crate != "___") {
		fmt.Fprintln(os.Stderr, "gate: a test step compiles no Rust (crate "+crate+"), because tests run while another repository compiles. Its build step must build it, with the same flags and settings (cargo test --no-run); Cargo's `Dirty` line above says what differs.")
		return 1
	}
	if !probe || crate != "" && crate != "___" {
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

// cargoShim names the cargo a script first on PATH, which is no Cargo's own: on Windows a cargo.cmd or cargo.bat takes a step's builds to
// a broker that no longer exists (rustright#1, restored 26 December 2026; P104). Elsewhere nothing is named, for a script can be rustup's own.
func cargoShim() string {
	found, err := exec.LookPath("cargo")
	if err != nil || exeSuffix == "" {
		return ""
	}
	if ext := strings.ToLower(filepath.Ext(found)); ext == ".cmd" || ext == ".bat" || ext == ".ps1" {
		return fmt.Sprintf("cargo on this PATH is %s, a script, not Cargo's own: remove it, or its folder from the PATH", found)
	}
	return ""
}

// realTool is the first program of that name on PATH that is not a gate home's shim (<home>/bin/native). On Windows a script of that name
// is no tool: Cargo, Go and rustc are programs (P104).
func realTool(name string) string {
	exts := either(exeSuffix != "", []string{".exe"}, []string{""})
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, ext := range exts {
			if st, err := os.Stat(filepath.Join(dir, name+ext)); err == nil && !st.IsDir() && !strings.HasSuffix(filepath.ToSlash(dir), "/bin/native") {
				return filepath.Join(dir, name+ext)
			}
		}
	}
	return ""
}

// This block in Cargo's config makes Gate the compiler's wrapper, which refuses every compile Gate did not start: one build folder on the
// machine, and anything outside it fails (Adrian, 22 December 2026). Gate's own steps set an empty RUSTC_WRAPPER, which goes before it.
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
	case len(args) > 1 && args[0] == "block": // each folder is one Cargo reads its config from, a home's .cargo, or a disk's
		self, err := os.Executable()
		if self, err = filepath.EvalSymlinks(self); err != nil {
			eprint(err.Error())
			return exitUsage
		}
		for _, dir := range args[1:] {
			config := filepath.Join(dir, "config.toml")
			rest := strings.TrimSpace(blockRe.ReplaceAllString(readText(config), ""))
			if regexp.MustCompile(`(?m)^\s*(\[build\]|build\.)`).MatchString(rest) {
				eprint(config + " has a [build] table of its own: take it out, and run this again")
				return exitUsage
			}
			block := blockBegin + "\n[build]\nrustc-wrapper = " + strconv.Quote(filepath.ToSlash(self)) + "\n" + blockEnd + "\n"
			if err := writeBytes(config, []byte(either(rest == "", "", rest+"\n\n")+block)); err != nil {
				eprint(err.Error())
				return exitUsage
			}
			fmt.Println("compiles outside Gate are refused through " + config)
		}
	case len(args) == 1 && args[0] == "status":
		fmt.Printf("Cargo config: %s\nthe gate's block in it: %s\n", config, either(strings.Contains(text, blockBegin), "present", "none"))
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
		eprint("usage: gate standin block FOLDER...|unblock|status")
		return exitUsage
	}
	return exitOK
}
