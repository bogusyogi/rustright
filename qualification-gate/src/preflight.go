package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// G3, 11 December: a step whose program is not on the machine (cargo-deny and ruff on the Dell, ruff on the Mac)
// failed only when its turn came, after Class A and every compile before it. The programs the steps of a request
// name are looked up first now, and a request that needs one the machine does not have runs nothing.

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// What the shells answer themselves (sh and cmd.exe), and Cargo's own commands.
	shellWords = setOf([]string{"cd", "echo", "test", "[", "true", "false", "exit", "set", "export", ":", "if", "then",
		"fi", "for", "do", "done", "else", "while", "case", "esac", "exec", "env", "rem", "call", "pushd", "popd", "dir",
		"copy", "del", "md", "rd", "type", "move", "ren", "cls", "setlocal", "endlocal", "shift", "unset", "source", "."})
	cargoOwn = setOf([]string{"build", "b", "check", "c", "test", "t", "clippy", "fmt", "doc", "d", "run", "r",
		"metadata", "fetch", "tree", "install", "uninstall", "rustc", "rustdoc", "bench", "clean", "update", "vendor",
		"package", "publish", "new", "init", "search", "add", "remove", "locate-project", "pkgid", "help", "version",
		"generate-lockfile", "verify-project", "login", "logout", "owner", "yank", "report", "config", "info", "fix"})
)

// programsOf is the programs a step command starts by name: the first word of each command in it, and
// cargo-<name> for a Cargo command that is not Cargo's own. A path (./x.sh, bin\x) is the commit's own.
func programsOf(cmd string) []string {
	var out []string
	for _, seg := range commandsOf(cmd) {
		words := strings.Fields(strings.TrimLeft(strings.TrimSpace(seg), "(@"))
		for len(words) > 0 && assignment.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		name := strings.Trim(words[0], `"'`)
		if name == "" || strings.ContainsAny(name, `/\$%`) || shellWords[strings.ToLower(name)] {
			continue
		}
		out = append(out, name)
		if strings.TrimSuffix(strings.ToLower(name), ".exe") == "cargo" {
			for _, w := range words[1:] {
				if strings.HasPrefix(w, "+") || strings.HasPrefix(w, "-") {
					continue
				}
				if !cargoOwn[w] {
					out = append(out, "cargo-"+w)
				}
				break
			}
		}
	}
	return out
}

// commandsOf is the commands of a shell line: split at ;, |, && and || and a new line, outside quotes (a step's
// `node -e "...; if(a||b)..."` is one command: A26, 11 December).
func commandsOf(line string) (out []string) {
	var quote byte
	start := 0
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ';' || c == '|' || c == '\n' || c == '&' && strings.HasPrefix(line[i:], "&&"):
			out = append(out, line[start:i])
			if strings.HasPrefix(line[i:], "&&") || strings.HasPrefix(line[i:], "||") {
				i++
			}
			start = i + 1
		}
	}
	return append(out, line[start:])
}

// cargoShim says when the cargo a step would start is not Cargo's own: a script of another tool first on the PATH
// (rustright#1: the old system's cargo.cmd on the Dell sent a gate step's builds to a broker that no longer
// existed). Cargo, rustup's proxy for it and a toolchain's own copy (rustup puts that folder first on the PATH of
// what Cargo starts) are programs; a shim is a script: .cmd, .bat or .ps1, or a file that starts "#!".
func cargoShim() string {
	found, err := exec.LookPath("cargo")
	if err != nil {
		return ""
	}
	ext := strings.ToLower(filepath.Ext(found))
	head := make([]byte, 2)
	if f, err := os.Open(found); err == nil {
		_, _ = f.Read(head)
		_ = f.Close()
	}
	if ext == ".cmd" || ext == ".bat" || ext == ".ps1" || string(head) == "#!" {
		return fmt.Sprintf("cargo on this PATH is %s, a script, not Cargo's own: remove it, or its folder from the PATH (INSTALL.md)", found)
	}
	return ""
}

// missingPrograms is the programs the steps of a request to `to` name that are not on this machine, each with
// the first step that names it.
func (c *Config) missingPrograms(to string, only []string) []string {
	var cmds []string
	for _, check := range c.Checks {
		cmds = append(cmds, check.Cmd)
	}
	for _, step := range c.Setup {
		cmds = append(cmds, step.Cmd)
	}
	upTo := stageIndex(to)
	for _, ws := range c.Workspaces {
		if len(only) > 0 && !slices.Contains(only, ws.ID) || upTo < stageIndex("b") {
			continue
		}
		lists := [][]Step{ws.Setup, ws.B}
		if upTo >= stageIndex("build") {
			lists = append(lists, ws.Build, ws.Tests)
		}
		if upTo >= stageIndex("package") {
			lists = append(lists, ws.Package)
		}
		for _, list := range lists {
			for _, step := range list {
				cmds = append(cmds, step.Cmd)
			}
		}
	}
	first := map[string]string{}
	for _, cmd := range cmds {
		for _, name := range programsOf(cmd) {
			if _, seen := first[name]; !seen {
				first[name] = cmd
			}
		}
	}
	var missing []string
	for name, cmd := range first {
		if _, err := exec.LookPath(name); err != nil {
			missing = append(missing, fmt.Sprintf("%s (for: %s)", name, cmd))
		} else if strings.TrimSuffix(strings.ToLower(name), ".exe") == "cargo" {
			if shim := cargoShim(); shim != "" {
				missing = append(missing, shim)
			}
		}
	}
	sort.Strings(missing)
	return missing
}
