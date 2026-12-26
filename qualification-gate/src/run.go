// Running a command we own, and the environment it gets.
package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Keep tool and user paths across shells, services and CI. Other inputs must be declared in env and enter the key.
var machineEnv = setOf(strings.Fields("PATH HOME USER LOGNAME USERNAME SHELL LANG LC_ALL LC_CTYPE TZ TMPDIR TMP TEMP " +
	"CARGO_HOME RUSTUP_HOME XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME XDG_RUNTIME_DIR SSH_AUTH_SOCK " +
	"HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY SSL_CERT_FILE SSL_CERT_DIR " +
	"SYSTEMROOT SYSTEMDRIVE WINDIR COMSPEC PATHEXT USERPROFILE HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA ALLUSERSPROFILE PUBLIC " +
	"PROGRAMFILES PROGRAMFILES(X86) PROGRAMW6432 COMMONPROGRAMFILES COMMONPROGRAMFILES(X86) COMMONPROGRAMW6432 " +
	"COMPUTERNAME OS NUMBER_OF_PROCESSORS PROCESSOR_ARCHITECTURE"))

// Variables the gate sets itself: never taken from the caller, whatever the step list declares.
var ownEnv = setOf(strings.Fields("CARGO_TARGET_DIR CARGO_BUILD_TARGET CARGO_BUILD_TARGET_DIR CARGO_BUILD_BUILD_DIR CARGO_BUILD_JOBS CARGO_TERM_VERBOSE CARGO_TERM_COLOR " +
	"CARGO_MAKEFLAGS RUSTC_WRAPPER RUSTC_WORKSPACE_WRAPPER RUSTDOC RUSTC_BOOTSTRAP " +
	"GOCACHE GOMODCACHE GOFLAGS GOTOOLCHAIN GOENV " +
	"GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GATE_TRIPWIRE GATE_JOBS GATE_LANE GATE_COMMIT GATE_WORKSPACE GATE_WORKSPACES GATE_TARGET_DIR GATE_BUILD_DIR GATE_EXECUTABLE"))

// Env is a step's environment. Names are matched as the platform does.
type Env map[string]string

// Keep the last diagnostics even after a long install log.
type diagnosticTail struct{ bytes []byte }

func (b *diagnosticTail) Write(p []byte) (int, error) {
	const limit = 16 * 1024
	b.bytes = lastN(append(b.bytes, lastN(p, limit)...), limit)
	return len(p), nil
}

func (b *diagnosticTail) String() string { return strings.TrimSpace(string(b.bytes)) }

// stepEnv filters the environment to machine paths and declared inputs.
func stepEnv(declared []string) Env {
	keep := setOf(nil)
	for _, name := range declared {
		keep[strings.ToUpper(name)] = true
	}
	env := Env{}
	if executable, err := os.Executable(); err == nil {
		env["GATE_EXECUTABLE"] = executable
	}
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if !ok || name == "" || ownEnv[upper] || !(machineEnv[upper] || keep[upper]) {
			continue
		}
		env[either(upper == "PATH", upper, name)] = value // Windows spells it Path; every later use says PATH
	}
	env["CARGO_HOME"] = realPath(filepath.Dir(cargoConfig())) // one spelling, or Cargo rebuilds every crate the other one built
	// No step downloads a toolchain: the gate installs what a commit pins, once, before any step (installPinned).
	if !keep["RUSTUP_AUTO_INSTALL"] {
		env["RUSTUP_AUTO_INSTALL"] = "0"
	}
	for name, value := range env { // an earlier gate's shims (<home>/bin/native) refuse compiles: no step finds them
		if strings.EqualFold(name, "PATH") {
			env[name] = strings.Join(slices.DeleteFunc(filepath.SplitList(value), func(dir string) bool { return strings.HasSuffix(filepath.ToSlash(dir), "/bin/native") }), string(os.PathListSeparator))
		}
	}
	return env
}

func (e Env) with(pairs ...string) Env {
	out := make(Env, len(e)+len(pairs)/2)
	maps.Copy(out, e)
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

func (e Env) list() []string {
	out := make([]string, 0, len(e))
	for k, v := range e {
		out = append(out, k+"="+v)
	}
	return out
}

// A run told to stop (an interrupt, or `gate cancel`) ends the owned process tree, as do timeouts and normal command completion.
var endOnStop bool

// stepsFile lists the steps this run started (pid and start time) for endOrphans.
var stepsFile string

// endedBySignal starts the line a log ends with when a program was ended by a signal, not by its own exit: such a step is infrastructure (P188, 26 December 2026).
const endedBySignal = "gate: the program did not end by itself"

// recordLine adds one line to the steps file, and says when it could not (P040, 26 December 2026).
func recordLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// For a signing step, execute the named program directly to bind its PID.
func runLogged(cmd string, direct bool, cwd string, env Env, logPath string, timeoutS float64, args ...string) (int, float64, bool) {
	code, seconds, timedOut, _ := runLoggedEnded(cmd, direct, cwd, env, logPath, timeoutS, args...)
	return code, seconds, timedOut
}

// runLoggedEnded is runLogged, and also says whether the program was ended by a signal, from how it ended (P188, 26 December 2026).
func runLoggedEnded(cmd string, direct bool, cwd string, env Env, logPath string, timeoutS float64, args ...string) (int, float64, bool, bool) {
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	started := time.Now()
	since := func() float64 { return time.Since(started).Seconds() }
	out, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil { // a log that cannot be written is no missing tool: 127 would blame the machine's programs (P051, 26 December 2026)
		eprint("gate: the step's log cannot be opened: " + logPath + ": " + err.Error())
		return machineFaultB, since(), false, false
	}
	defer out.Close()
	if detachedID != "" && cancelAsked(detachedID) { // a stop asked for while the run was between steps ends it before this one (attack 20, 2)
		fmt.Fprintf(out, "stopped: a stop was asked for before this step started\n")
		return exitFailed, since(), false, true // not a verdict on the code
	}
	fmt.Fprintf(out, "$ %s\n", cmd)
	c := shellCommand(cmd)
	if len(args) > 0 {
		c = exec.Command(args[0], args[1:]...)
		quiet(c)
	} else if w := words(cmd); direct && w == nil { // never a shell for a command that is to run without one
		fmt.Fprintln(out, "not plain words: this command is run without a shell, and is not run at all")
		return 127, since(), false, false
	} else if direct {
		c = exec.Command(w[0], w[1:]...)
		quiet(c)
	}
	c.Dir = cwd
	c.Env = env.list()
	c.Stdout, c.Stderr = out, out
	tree := ownTree(c)
	tests := env["GATE_LANE"] == "test" && env["GATE_KIND"] != "go" // Go's tests may start builds, and a compile is never lowered. The others: they run beside another build's compile, and leave it the processor ("they don't fight for resources", Adrian, 23 December 2026)
	// The owner record is written before the step starts: a step whose record cannot be written does not start (P040, 26 December 2026).
	if stepsFile != "" {
		if err := recordLine(stepsFile, "pending"); err != nil {
			fmt.Fprintf(out, "could not start: the step's owner record could not be written: %v\n", err)
			tree.close()
			return machineFaultB, since(), false, false // not a missing tool, and not the code's fault: the machine's disk (six1, 2; six2, 3)
		}
	}
	if err := tree.start(c); err != nil {
		fmt.Fprintf(out, "could not start: %v\n", err)
		tree.close()
		return 127, since(), false, false
	}
	if tests {
		giveWay(c)
	}
	if stepsFile != "" {
		if err := recordPidB(stepsFile, fmt.Sprintf("%d %s", c.Process.Pid, leaderStart(c.Process.Pid))); err != nil { // the step runs on; a kill of its run cannot find it (six2, 4)
			fmt.Fprintf(out, "gate: the step's pid could not be recorded, so a kill of its run does not reach it: %v\n", err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	finished := true
	limit := time.After(time.Duration(timeoutS * float64(time.Second)))
	asked := time.NewTicker(300 * time.Millisecond)
	defer asked.Stop()
	said, next := time.NewTimer(10*time.Second), 10*time.Second // then at 20, 40 and so on: a long run and a stuck one both looked like nothing
	defer said.Stop()
	for waiting := true; waiting; {
		select {
		case <-done:
			waiting = false
		case <-limit:
			finished, waiting = false, false
			fmt.Fprintf(out, "\nstopped: over the %d s wall-clock cap: its own limit, or what was left of the request's %d s of work. Time in line is not counted.\n", int(timeoutS), stepTimeoutS)
		case <-said.C:
			eprint(fmt.Sprintf("still running after %.0f s: %s", since(), logPath))
			said.Reset(next)
			next *= 2
		case <-asked.C:
			if endOnStop && stopping.Load() {
				finished, waiting = false, false
				fmt.Fprintf(out, "\nstopped: the gate was told to stop\n")
			}
		}
	}
	// End any remaining children on completion, cancellation or timeout.
	tree.endAll(c, finished)
	if !finished {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}
	tree.close()
	if !finished {
		return 124, since(), true, false
	}
	code, killed := 0, false
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	if code < 0 { // the wait status says it was ended by a signal: -1 from Go, whatever the program printed
		code, killed = 1, true
		fmt.Fprintf(out, "\n%s: %v\n", endedBySignal, c.ProcessState) // killed: its own output says nothing of that
	}
	return code, since(), false, killed
}

// machineFaultB is the exit code of a step that could not start for want of its log or its owner record: a disk fault, which outcomeOf calls
// infrastructure. No program's exit is -2 (six2, 3).
const machineFaultB = -2

// recordPidB writes a step's pid to its owner record; a seam for the tests (six2, 4).
var recordPidB = func(path, line string) error { return recordLine(path, line) }

// toolMissing says a command ended because this machine has no such program, or could not start it: the machine is at fault and not the code.
func toolMissing(code int, tail string) bool {
	return code == 127 || code == 9009 || runtime.GOOS == "windows" && code != 0 && strings.Contains(tail, "is not recognized as an internal or external command")
}

// Bound a short tool query. The last result indicates whether it ran to completion.
func capture(c *exec.Cmd, timeout time.Duration) (int, string, bool) {
	var out strings.Builder
	c.Stdout = &out
	c.WaitDelay = 2 * time.Second // a grandchild that left the group and holds stdout does not keep Wait waiting (attack 21, 1)
	tree := ownTree(c)
	defer tree.close()
	if err := tree.start(c); err != nil {
		return 0, "", false
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	finished := false
	timer, poll := time.NewTimer(timeout), time.NewTicker(100*time.Millisecond)
	defer timer.Stop()
	defer poll.Stop()
wait:
	for {
		select {
		case <-done:
			finished = true
			break wait
		case <-timer.C:
			break wait
		case <-poll.C:
			if endOnStop && stopping.Load() {
				break wait
			}
		}
	}
	tree.endAll(c, finished)
	if !finished {
		<-done
		return 0, "", false
	}
	return c.ProcessState.ExitCode(), out.String(), true
}
