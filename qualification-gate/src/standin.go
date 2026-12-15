// The compiler stand-in.
//
// The gate binary, when Cargo runs it under the name gate-rustc, stands in
// for the compiler. It lets a Rust compile through only when the runner has
// issued a lease, so:
//
//   - inside a job's Class B, build and package steps, compiles run as usual;
//   - a Class A check or a setup step that tries to compile is refused;
//   - once `gate standin block` has added one line to Cargo's config, a
//     direct `cargo build`, an IDE's background check and any other route
//     outside the gate is refused too.
//
// This is detection of mistakes and skipped steps, not a wall: running a
// command with RUSTC_WRAPPER set to empty skips the stand-in.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// -- the stand-in itself: run by Cargo ------------------------------------------

func isLeaseName(s string) bool {
	if len(s) < 16 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func leased() bool { _, why := liveLease("compile"); return why == "" }

// inTree: this process descends from root, the command a gate step started
// (the gate recorded it).
func inTree(root int) bool {
	if sessionFirst && inSession(root) {
		return true
	}
	for pid, hops := os.Getpid(), 0; pid > 1 && hops < 64; hops++ {
		if pid == root {
			return true
		}
		pid, _ = procOf(pid)
	}
	return false
}

// sessionFirst: ask the session before walking up the tree. Only a test turns it off, to hold the walk.
var sessionFirst = true

// liveLease is the lease of the step running now, if the asker may use it
// for this operation: the lease is live, the asker is inside the process
// tree of the step it was given to, and that step may do this. A copied
// lease name, or a lease from another step or job, is refused.
func liveLease(op string) (M, string) {
	name := os.Getenv("GATE_LEASE")
	lease := readJSON(p("leases", name))
	for tries := 0; isLeaseName(name) && lease != nil && lease["root"] == nil && tries < 40; tries++ {
		time.Sleep(50 * time.Millisecond) // the step was started a moment ago: its root is being written
		lease = readJSON(p("leases", name))
	}
	root, _ := num(lease, "root")
	switch {
	case !isLeaseName(name) || lease == nil:
		return nil, "no live lease: only a running gate step may ask"
	case !inTree(int(root)):
		return nil, "the asker is not inside the process tree of the step this lease was given to"
	case !inSession(int(root)) && (started(int(root)) == 0 || str(lease, "root_started") != strconv.FormatInt(started(int(root)), 10)):
		// A process group in use keeps its id; a process id alone is given again once its process ends.
		return nil, "the process the lease was given to has ended: its id now names another"
	case !strings.Contains(" "+strings.Join(stringsOf(lease["ops"]), " ")+" ", " "+op+" "):
		return nil, fmt.Sprintf("the step running now (%s) is not allowed to %s", str(lease, "stage"), op)
	case op == "sign" && os.Getppid() != int(root):
		// A place in the tree is not authority to sign: the repository's own
		// code runs there too. Only the sealed program the gate started asks.
		return nil, "only the sealed signing program the gate started may sign, not a process it started"
	}
	return lease, ""
}

// cmdAuthorize is `gate authorize --operation compile|sign`, asked by a
// process inside a running step. It answers with the job, workspace,
// commit and stage it is bound to, or refuses.
func cmdAuthorize(args []string) int {
	a, err := parseArgs(args, []string{"operation"}, nil)
	if err != nil || len(a.pos) != 0 || a.one("operation", "") == "" {
		eprint("usage: gate authorize --operation compile|sign")
		return exitUsage
	}
	lease, why := liveLease(a.one("operation", ""))
	if why != "" {
		printJSON(M{"allowed": false, "reason": why})
		return exitFailed
	}
	printJSON(M{"allowed": true, "operation": a.one("operation", ""), "job": lease["job"], "workspace": lease["workspace"],
		"commit": lease["commit"], "stage": lease["stage"]})
	return exitOK
}

// compileAsked reads a compiler command line. Cargo passes the real
// compiler first. Questions about the compiler (version, capabilities) are
// not compiles; cargo's own capability probes use the crate name "___".
// Anything else is a compile, whether or not it names a crate.
func compileAsked(args []string) (crate string, compile bool) {
	probe := false
	for i, a := range args {
		if a == "--crate-name" && i+1 < len(args) {
			crate = args[i+1]
		}
		if strings.HasPrefix(a, "--print") || a == "-vV" || a == "-V" || a == "--version" {
			probe = true
		}
	}
	return crate, !probe || (crate != "" && crate != "___")
}

func recordRefusal(reason string) {
	if path := os.Getenv("GATE_REFUSAL_WITNESS"); path != "" {
		if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600); err == nil {
			_, _ = fmt.Fprintln(f, reason)
			_ = f.Close()
		}
	}
}

func refuseCompile(crate string) int {
	recordRefusal("compile without lease: " + crate)
	cwd, _ := os.Getwd()
	_ = os.MkdirAll(p("logs"), 0o755)
	appendLine(p("logs", "refused.log"), fmt.Sprintf("%s  crate=%s  package=%s  lane=%s  folder=%s", time.Now().Format("2006-01-02 15:04:05"),
		crate, os.Getenv("CARGO_PKG_NAME"), os.Getenv("GATE_LANE"), cwd))
	switch os.Getenv("GATE_LANE") {
	case "test":
		fmt.Fprintln(os.Stderr, "gate: this test step tried to compile Rust. Tests are built by the broker and run outside it; build them in a 'b' step, for example: cargo test --no-run (doctests: cargo test --doc)")
	case "check", "setup":
		fmt.Fprintln(os.Stderr, "gate: this step tried to compile Rust. Class A checks and setup steps must not compile; move the command to a workspace's 'b' or 'build' steps.")
	default:
		fmt.Fprintln(os.Stderr, "gate: compiling Rust is only allowed inside the gate.\n  Checks:        gate run --to check\n  Clippy, tests: gate run --to b\n  Build:         gate run --to build")
	}
	return 1
}

func standinMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "gate-rustc: this program is run by Cargo, not by hand")
		return 2
	}
	// Run as RUSTDOC, Cargo names no compiler first: rustdoc compiles
	// doctests itself, so it is held to the lease too. rustdoc may in turn
	// start this program as the compiler of a doctest, again naming none
	// (the Dell, 11 December, Rust 1.100.1: `gate-rustc --edition=2021 ... -`
	// was handed to rustdoc and failed): that one is rustc's. What a response
	// file holds is read for every question; the words as given are passed on.
	// A call that names no program is held to the same rules as one that does (G9, 11 December: it was passed on
	// once leased, its profile and folder unread).
	line := expanded(args)
	tool, unnamed := unnamedCall(args)
	if crate, compile := compileAsked(line); compile {
		if !leased() {
			return refuseCompile(crate)
		}
		if why := offPolicy(args, readJSON(p("leases", os.Getenv("GATE_LEASE"))), unnamed && tool == "rustdoc"); why != "" {
			recordRefusal(why)
			fmt.Fprintf(os.Stderr, "gate: refused: %s. A script run by a step is held to the same rule as the step list.\n", why)
			return 1
		}
	}
	if unnamed {
		return passThrough("gate-rustc:", realTool(tool), args)
	}
	return passThrough("gate-rustc:", args[0], args[1:])
}

// unnamedCall says whether a call names no program first, and which one it is for. A first word that is an
// option names none; nor does a response file, `@path`, which is how Cargo hands over a long line (on Windows,
// pulse's rustdoc lines: the Dell, 11 December), so its contents decide. A program is never named inside one.
func unnamedCall(args []string) (tool string, unnamed bool) {
	if line := expanded(args); len(args) > 0 && (strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "@")) {
		return unnamedTool(line), true
	}
	return "", false
}

// unnamedTool is the program a command line that names none is for. A
// doctest's source reaches its compiler on standard input, written "-";
// Cargo never gives rustdoc its input that way.
func unnamedTool(args []string) string {
	for _, a := range args {
		if a == "-" {
			return "rustc"
		}
	}
	return "rustdoc"
}

// passThrough runs the real program with this one's stdin, stdout and
// stderr, and answers with its exit code.
func passThrough(label, prog string, args []string) int {
	cmd := exec.Command(prog, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() >= 0 {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, label, err)
		return 1
	}
	return 0
}

// -- the gate's side of it --------------------------------------------------------

const (
	blockBegin = "# simple-gate: begin (added by `gate standin block`)"
	blockEnd   = "# simple-gate: end"
)

func standinInstalled() string { return p("bin", "gate-rustc"+exeSuffix) }

// gotoolInstalled is Go's stand-in, the same program under another name, which Go runs before each of its tools
// (-toolexec) as Cargo runs gate-rustc before rustc.
func gotoolInstalled() string { return p("bin", "gate-gotool"+exeSuffix) }

// gotoolMain is Go's one door (agreed with RightKit, 13 December): Go runs it as `gate-gotool <tool> <args>`. A
// compiler/linker invocation needs a compile lease. Preflight runs already-built checkers, even on a cold Go
// cache; it cannot quietly compile a checker or a product. Direct Go QA is separate and installs no -toolexec.
// A tool's version question is always allowed. Like gate-rustc, this detects mistakes; it is not an OS wall.
func gotoolMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "gate-gotool: this program is run by Go (-toolexec), not by hand")
		return 2
	}
	tool := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	version := len(args) == 2 && strings.HasPrefix(args[1], "-V")
	compiles := tool == "compile" || tool == "asm" || tool == "cgo"
	if !version && (tool == "link" || compiles) && !leased() {
		why := fmt.Sprintf("go %s without a lease (lane %q)", tool, os.Getenv("GATE_LANE"))
		recordRefusal(why)
		_ = os.MkdirAll(p("logs"), 0o755)
		appendLine(p("logs", "refused.log"), time.Now().Format("2006-01-02 15:04:05")+"  "+why)
		fmt.Fprintf(os.Stderr, "gate: refused: %s. Preflight uses already-built checkers; Go compilation belongs to admitted build work or direct Go QA after preflight.\n", why)
		return 1
	}
	return passThrough("gate-gotool:", args[0], args[1:])
}

// standinPath is the stand-in in the gate's home, or "" if it is not
// installed.
func standinPath() string { return either(isFile(standinInstalled()), standinInstalled(), "") }

var guardInstallMu sync.Mutex

// Provision the same prebuilt engine's compiler doors before any repository command can run. A fresh
// resident home must not silently grant native compilation because PATH contains no stand-ins yet.
// This only copies/links this executable; it never probes or installs a workload toolchain.
func ensureCompilerGuards() error {
	guardInstallMu.Lock()
	defer guardInstallMu.Unlock()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	want := fileDigest(self)
	if want == "" {
		return fmt.Errorf("cannot identify the running gate executable")
	}
	intact := fileDigest(standinInstalled()) == want && fileDigest(gotoolInstalled()) == want
	base, _ := os.Stat(standinInstalled())
	for _, name := range nativeTools {
		file := filepath.Join(nativeDir(), name+exeSuffix)
		info, err := os.Stat(file)
		intact = intact && err == nil && (base != nil && os.SameFile(base, info) || fileDigest(file) == want)
	}
	if intact {
		return nil
	}
	_, err = standinInstall(self)
	return err
}

// standinInstall copies this program (or the one named) into the gate's
// home under the stand-in's name.
func standinInstall(source string) (string, error) {
	if source == "" {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		source = self
	}
	dest := standinInstalled()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	tmp := dest + ".new"
	if err := copyFile(source, tmp); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	if err := copyFile(source, gotoolInstalled()+".new"); err != nil {
		return "", err
	} else if err := os.Chmod(gotoolInstalled()+".new", 0o755); err != nil {
		return "", err
	} else if err := os.Rename(gotoolInstalled()+".new", gotoolInstalled()); err != nil {
		return "", err
	}
	return dest, installNative()
}

func cargoConfig() string {
	cargoHome := os.Getenv("CARGO_HOME")
	if cargoHome == "" {
		h, _ := os.UserHomeDir()
		cargoHome = filepath.Join(h, ".cargo")
	}
	return filepath.Join(cargoHome, "config.toml")
}

func tomlString(s string) string { return strings.TrimSpace(string(encodeJSON(s))) }

func blockText() string {
	return fmt.Sprintf("%s\n[build]\nrustc-wrapper = %s\n%s\n", blockBegin, tomlString(standinInstalled()), blockEnd)
}

var (
	blockRe    = regexp.MustCompile(`(?s)` + regexp.QuoteMeta(blockBegin) + `.*?` + regexp.QuoteMeta(blockEnd) + `\n?`)
	ownBuildRe = regexp.MustCompile(`(?m)^\s*(\[build\]|build\s*[.=])`)
)

// editConfig is the new text of Cargo's config. ok is false when the config
// already has a [build] section of its own and must be edited by hand.
func editConfig(text string, add bool) (string, bool) {
	if !strings.Contains(text, blockBegin) && !add {
		return text, true
	}
	rest := blockRe.ReplaceAllString(text, "")
	rest = either(strings.TrimSpace(rest) != "", strings.TrimRight(rest, " \t\r\n")+"\n", "")
	if !add {
		return rest, true
	}
	if ownBuildRe.MatchString(rest) {
		return "", false
	}
	if rest != "" {
		rest += "\n"
	}
	return rest + blockText(), true
}

func readText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func standinBlocking() bool { return strings.Contains(readText(cargoConfig()), blockBegin) }

// setBlocking adds or removes the line in Cargo's config. Returns
// (done, message).
func setBlocking(on bool) (bool, string) {
	config := cargoConfig()
	if on && standinPath() == "" {
		return false, "install the stand-in first: gate standin install"
	}
	text := readText(config)
	updated, ok := editConfig(text, on)
	if !ok {
		return false, fmt.Sprintf("%s already has a [build] section, so it was not changed. "+
			"Add this line to that section yourself:\n  rustc-wrapper = %s", config, tomlString(standinInstalled()))
	}
	if updated != text {
		if err := writeBytes(config, []byte(updated)); err != nil {
			return false, err.Error()
		}
	}
	return true, config
}

// -- leases: what lets a compile through ------------------------------------------

func newLease(jobID string) string {
	name := randomHex(16)
	_ = writeJSON(p("leases", name), M{"job": jobID})
	return name
}

// setLease binds the lease to the step about to run. Its root is written once started.
func setLease(name string, job M, step planStep) M {
	if name == "" {
		return nil
	}
	ops := []string{}
	if len(step.Signs) > 0 {
		ops = append(ops, "sign")
	} else if step.Extra.Context.Kind != "node" {
		ops = append(ops, "compile")
	}
	lease := M{"job": str(job, "id"), "workspace": str(job, "workspace"), "commit": str(job, "commit"), "stage": step.Class, "ops": ops}
	_ = writeJSON(p("leases", name), lease)
	return lease
}

// dropLeases removes the leases of one job whose runner has died.
func dropLeases(jobID string) {
	entries, _ := os.ReadDir(p("leases"))
	for _, e := range entries {
		if str(readJSON(p("leases", e.Name())), "job") == jobID {
			remove(p("leases", e.Name()))
		}
	}
}

func endLease(name string) { remove(p("leases", name)) }

type compileLine struct {
	crate, outDir string
}

// expanded is the compiler's arguments with each response file (@file) read
// in, one argument a line, as the compiler reads them.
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

func readCompileLine(args []string, doc bool) compileLine {
	var c compileLine
	args = expanded(args)
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--out-dir="); ok {
			c.outDir = v
		}
		if i+1 >= len(args) {
			break
		}
		switch a {
		case "--crate-name":
			c.crate = args[i+1]
		case "--out-dir":
			c.outDir = args[i+1]
		case "-o": // rustc's is an output file, whose folder is where it writes; rustdoc's is the folder itself
			c.outDir = either(doc, args[i+1], filepath.Dir(args[i+1]))
		}
	}
	return c
}

// offPolicy is the rule on the compiler call itself, so that a script a step runs is held to what the step list
// is (reviewer and Gate boss, 12 December). The step's lease names the two folders the gate gave it: a compile's
// Cargo must still name them (a nested script that changes or unsets either is refused), rustc writes only into the
// machine's build folder (Cargo puts every intermediate there and links the finished products into the target
// folder), rustdoc's documentation may go into the target folder, and only the release profile is built. A lease
// without its folders is refused: nothing is let through on a missing identity. A question to the compiler, with
// no output folder, is answered.
func offPolicy(args []string, lease M, doc bool) string {
	// Every real compile is held to the lease's folders first, with or without an output folder of its own (a
	// doctest's compile names none); only then where it writes. Questions to the compiler never come here.
	target, build := str(lease, "target"), str(lease, "build_dir")
	if target == "" || build == "" {
		return "this compile's step has no target and build folder on record, so where it may write cannot be told"
	}
	same := func(a, b string) bool { return a != "" && strings.EqualFold(realPath(a), realPath(b)) }
	if !same(os.Getenv("CARGO_TARGET_DIR"), target) || !same(os.Getenv("CARGO_BUILD_BUILD_DIR"), build) {
		return "this compile's Cargo was given other folders than the gate's (CARGO_TARGET_DIR or CARGO_BUILD_BUILD_DIR changed or unset by what the step ran)"
	}
	out := readCompileLine(args, doc).outDir
	if out == "" {
		return ""
	}
	root := build
	rel, err := filepath.Rel(realPath(build), realPath(out))
	if (err != nil || strings.HasPrefix(rel, "..")) && doc {
		root = target
		rel, err = filepath.Rel(realPath(target), realPath(out))
	}
	if err != nil || strings.HasPrefix(rel, "..") {
		return either(doc, "this documentation is written outside the gate's target and build folders",
			"this compile writes outside the machine's build folder, where every intermediate belongs")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if root == target && parts[0] == "doc" {
		return ""
	}
	if parts[0] == "release" || (len(parts) > 1 && parts[1] == "release") {
		return ""
	}
	return "only the release profile is built, and this compile is in the '" + parts[0] + "' profile"
}

func lastLines(path string, last int) (int, []string) {
	lines := splitLines(strings.ToValidUTF8(readText(path), "�"))
	return len(lines), lastN(lines, last)
}

func standinRefused() (int, []string) { return lastLines(p("logs", "refused.log"), 5) }
