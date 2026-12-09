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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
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
// (the gate recorded it). With native, only when a native tool started this
// one inside the step: that tool already holds the token for both.
func inTree(root int, native bool) bool {
	for pid, hops := os.Getpid(), 0; pid > 1 && hops < 64; hops++ {
		parent, name := procOf(pid)
		if native && pid != os.Getpid() && isNativeTool(strings.TrimSuffix(strings.ToLower(filepath.Base(name)), ".exe")) {
			return true
		}
		if pid == root {
			return !native
		}
		pid = parent
	}
	return false
}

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
	case !inTree(int(root), false):
		return nil, "the asker is not inside the process tree of the step this lease was given to"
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
	// doctests itself, so it is held to the lease too.
	if strings.HasPrefix(args[0], "-") {
		if crate, compile := compileAsked(args); compile && !leased() {
			return refuseCompile(crate)
		}
		return passThrough("gate-rustc:", realTool("rustdoc"), args)
	}
	if crate, compile := compileAsked(args); compile {
		if !leased() {
			return refuseCompile(crate)
		}
		if why := offPolicy(args, str(readJSON(p("leases", os.Getenv("GATE_LEASE"))), "target")); why != "" {
			recordRefusal(why)
			fmt.Fprintf(os.Stderr, "gate: refused: %s. A script run by a step is held to the same rule as the step list.\n", why)
			return 1
		}
		if why := unaccounted(args); why != "" {
			recordRefusal(why)
			return refuseRebuild(why)
		}
	}
	return passThrough("gate-rustc:", args[0], args[1:])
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

// standinPath is the stand-in in the gate's home, or "" if it is not
// installed.
func standinPath() string { return either(isFile(standinInstalled()), standinInstalled(), "") }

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

// setLease tells the stand-in what the step about to run may rebuild, and
// what it is bound to. Its root is written when the step has started.
func setLease(name string, job M, step planStep, src string, want expectation) M {
	if name == "" {
		return nil
	}
	lease := M{"job": str(job, "id"), "workspace": str(job, "workspace"), "commit": str(job, "commit"), "stage": step.Class,
		"ops": []string{either(len(step.Signs) > 0, "sign", "compile")}}
	if want.Note == "" {
		files := make([]string, 0, len(want.Touched))
		for f := range want.Touched {
			files = append(files, f)
		}
		lease["src"], lease["touched"] = realPath(src), files
	}
	_ = writeJSON(p("leases", name), lease)
	return lease
}

// dropLeases removes the leases of one job whose runner has died.
func dropLeases(jobID string) {
	entries, _ := os.ReadDir(p("leases"))
	for _, e := range entries {
		if str(readJSON(p("leases", strings.TrimSuffix(e.Name(), ".unexpected"))), "job") == jobID {
			remove(p("leases", e.Name()))
		}
	}
}

func refusedFile(lease string) string { return p("leases", lease+".unexpected") }

func endLease(name string) {
	remove(p("leases", name))
	remove(refusedFile(name))
}

// takeRefused is the compiles the stand-in refused in the step just run, and
// the packages it judged and let through.
func takeRefused(lease string) (out []M, judged map[string]bool) {
	out, judged = []M{}, map[string]bool{}
	if lease == "" {
		return out, judged
	}
	for _, line := range splitLines(readText(refusedFile(lease))) {
		var item M
		if json.Unmarshal([]byte(line), &item) == nil && str(item, "reason") == "" {
			judged[str(item, "crate")] = true
		} else if item != nil && !judged["refused "+str(item, "crate")] {
			judged["refused "+str(item, "crate")] = true
			out = append(out, item)
		}
	}
	remove(refusedFile(lease))
	return out, judged
}

// -- the cheap stop: a rebuild nothing accounts for ---------------------------------
//
// A compile is accounted for when
//
//   - a file the gate rewrote belongs to the package, or is named in what
//     the crate read last time it was built (an include from elsewhere);
//   - something it links against was compiled after it was last built;
//   - its build script ran after it was last built.
//
// A crate that was never built here with these settings, in a package no
// rewritten file belongs to, is the usual sign of a cold cache: a changed
// toolchain or flag gives every crate a new name.

type compileLine struct {
	crate, outDir, extra string
	externs              []string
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

func readCompileLine(args []string) compileLine {
	var c compileLine
	args = expanded(args)
	for i, a := range args {
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "--crate-name":
			c.crate = next
		case a == "--out-dir":
			c.outDir = next
		case a == "-C" && strings.HasPrefix(next, "extra-filename="):
			c.extra = strings.TrimPrefix(next, "extra-filename=")
		case strings.HasPrefix(a, "-Cextra-filename="):
			c.extra = strings.TrimPrefix(a, "-Cextra-filename=")
		case a == "--extern":
			if at := strings.Index(next, "="); at >= 0 {
				c.externs = append(c.externs, next[at+1:])
			}
		}
	}
	return c
}

// depInfoFiles is the files a compiler's dependency file names, as full
// paths. The file is in make's format: names split by spaces, a space in a
// name written as backslash space.
func depInfoFiles(text, cwd string) map[string]bool {
	out := map[string]bool{}
	text = strings.ReplaceAll(text, "\\ ", "\x00")
	for _, word := range strings.Fields(text) {
		word = strings.TrimSuffix(strings.ReplaceAll(word, "\x00", " "), ":")
		if word == "" {
			continue
		}
		if !filepath.IsAbs(word) {
			word = filepath.Join(cwd, word)
		}
		out[filepath.Clean(word)] = true
	}
	return out
}

func modTime(path string) (time.Time, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// lastBuilt is when a crate this one links against was last compiled. The
// compiler leaves that crate's metadata file untouched when a recompile
// produces the same bytes (a changed comment), so the file's own time is
// not enough: the dependency file beside it is rewritten by every compile.
func lastBuilt(extern string) (time.Time, bool) {
	latest, found := modTime(extern)
	stem := strings.TrimSuffix(filepath.Base(extern), filepath.Ext(extern))
	for _, name := range []string{stem, strings.TrimPrefix(stem, "lib")} {
		if when, ok := modTime(filepath.Join(filepath.Dir(extern), name+".d")); ok && (!found || when.After(latest)) {
			latest, found = when, true
		}
	}
	return latest, found
}

// offPolicy is the release-only rule on the compiler call itself. The step
// list is read for it when it is loaded (cargoPolicy); this holds whatever
// a step's scripts go on to run to the same rule. A compile must write into
// the gate's target folder (as the lease says, not the step's environment),
// in the release profile.
func offPolicy(args []string, target string) string {
	out := readCompileLine(args).outDir
	if target == "" || out == "" {
		return ""
	}
	rel, err := filepath.Rel(realPath(target), realPath(out))
	if err != nil || strings.HasPrefix(rel, "..") {
		return "this compile writes outside the gate's target folder"
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if parts[0] == "release" || (len(parts) > 1 && parts[1] == "release") {
		return ""
	}
	return "only the release profile is built, and this compile is in the '" + parts[0] + "' profile"
}

// accountedFor returns "" when this compile is expected, and otherwise why
// it is not.
func accountedFor(args []string, manifestDir, buildOut, cwd, src string, touched []string, since time.Time) string {
	if folder, err := filepath.Rel(src, realPath(manifestDir)); err == nil && !strings.HasPrefix(folder, "..") {
		prefix := either(folder == ".", "", filepath.ToSlash(folder)+"/")
		for _, f := range touched {
			if strings.HasPrefix(f, prefix) {
				return ""
			}
		}
	}
	line := readCompileLine(args)
	for _, f := range touched { // a product of it that the gate removed (G3)
		if line.extra != "" && strings.Contains(f, line.crate+line.extra) {
			return ""
		}
	}
	depFile := filepath.Join(line.outDir, line.crate+line.extra+".d")
	last, built := modTime(depFile)
	if !built { // never built under this name: only what this step rebuilt can have renamed it
		last = since
	}
	for _, extern := range line.externs {
		if when, ok := lastBuilt(extern); ok && when.After(last) {
			return ""
		}
	}
	if buildOut != "" {
		if when, ok := modTime(filepath.Join(filepath.Dir(buildOut), "invoked.timestamp")); ok && when.After(last) {
			return ""
		}
	}
	if line.outDir == "" || !built {
		return "it was never built here with these settings, and no file of its package changed"
	}
	text := readText(depFile)
	read := depInfoFiles(text, realPath(cwd))
	for _, f := range touched {
		if read[filepath.Join(src, filepath.FromSlash(f))] || strings.Contains(text, "# env-dep:"+f+"=") {
			return ""
		}
	}
	return "no file of it changed and nothing it depends on was rebuilt"
}

func unaccounted(args []string) string {
	if os.Getenv("CARGO_MANIFEST_DIR") == "" {
		return ""
	}
	lease := readJSON(p("leases", os.Getenv("GATE_LEASE")))
	src := str(lease, "src")
	if src == "" {
		return ""
	}
	cwd, _ := os.Getwd()
	since, _ := modTime(p("leases", os.Getenv("GATE_LEASE")))
	why := accountedFor(args, os.Getenv("CARGO_MANIFEST_DIR"), os.Getenv("OUT_DIR"), cwd, src, stringsOf(lease["touched"]), since)
	if why == "" { // judged here, where what it links against is known: the audit after the step defers to this
		line, _ := json.Marshal(M{"crate": os.Getenv("CARGO_PKG_NAME") + " v" + os.Getenv("CARGO_PKG_VERSION")})
		appendLine(refusedFile(os.Getenv("GATE_LEASE")), string(line))
	}
	return why
}

func refuseRebuild(why string) int {
	crate := os.Getenv("CARGO_PKG_NAME") + " v" + os.Getenv("CARGO_PKG_VERSION")
	line, _ := json.Marshal(M{"crate": crate, "reason": why})
	appendLine(refusedFile(os.Getenv("GATE_LEASE")), string(line))
	fmt.Fprintf(os.Stderr, "gate: unexpected rebuild of %s: %s. Stopped before compiling.\n", crate, why)
	return 1
}

// clearLeases is called when no runner is alive: no lease can be valid.
func clearLeases() {
	entries, _ := os.ReadDir(p("leases"))
	for _, e := range entries {
		remove(p("leases", e.Name()))
	}
}

func lastLines(path string, last int) (int, []string) {
	lines := splitLines(strings.ToValidUTF8(readText(path), "�"))
	return len(lines), lastN(lines, last)
}

func standinRefused() (int, []string) { return lastLines(p("logs", "refused.log"), 5) }
