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
	"GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GATE_TRIPWIRE GATE_JOBS GATE_LANE GATE_COMMIT GATE_WORKSPACE GATE_WORKSPACES GATE_TARGET_DIR GATE_BUILD_DIR GATE_EXECUTABLE"))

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
	env := Env{"GIT_NO_REPLACE_OBJECTS": "1"}
	if executable, err := os.Executable(); err == nil {
		env["GATE_EXECUTABLE"] = executable
	}
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if !ok || name == "" || ownEnv[upper] || !(machineEnv[upper] || keep[upper]) {
			continue
		}
		env[either(runtime.GOOS == "windows" || upper == "PATH", upper, name)] = value // Windows spells it Path; every later use says PATH
	}
	env["CARGO_HOME"] = realPath(filepath.Dir(cargoConfig())) // one spelling, or Cargo rebuilds every crate the other one built
	// No step downloads a toolchain: the gate installs what a commit pins, once, before any step (installPinned).
	if !keep["RUSTUP_AUTO_INSTALL"] {
		env["RUSTUP_AUTO_INSTALL"] = "0"
	}
	if value, ok := env["PATH"]; ok { // an earlier gate's shims (<home>/bin/native) refuse compiles: no step finds them
		env["PATH"] = strings.Join(slices.DeleteFunc(filepath.SplitList(value), gateShimPath), string(os.PathListSeparator))
	}
	return env
}

func gateShimPath(dir string) bool {
	path := "/" + filepath.ToSlash(filepath.Clean(dir))
	return strings.HasSuffix(either(runtime.GOOS == "windows", strings.ToLower(path), path), "/bin/native")
}

func (e Env) with(pairs ...string) Env { return e.overlay(false, pairs...) }

// An empty CMD SET value unsets the variable; ordinary Gate overrides may intentionally set empty.
func (e Env) overlay(cmdSet bool, pairs ...string) Env {
	out := make(Env, len(e)+len(pairs)/2)
	maps.Copy(out, e)
	for i := 0; i+1 < len(pairs); i += 2 {
		name := pairs[i]
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
			maps.DeleteFunc(out, func(k, _ string) bool { return k != name && strings.EqualFold(k, name) })
		}
		if runtime.GOOS == "windows" && cmdSet && pairs[i+1] == "" {
			delete(out, name)
		} else {
			out[name] = pairs[i+1]
		}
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

const stepCancelExit = 130

func stepCancelled(code int) bool { return code == stepCancelExit && stopping.Load() }

// For a signing step, execute the named program directly to bind its PID.
func runLogged(cmd string, direct bool, cwd string, env Env, logPath string, timeoutS float64, args ...string) (int, float64, bool) {
	if timeoutS <= 0 {
		return 124, 0, true
	}
	started := time.Now()
	deadline := started.Add(time.Duration(timeoutS * float64(time.Second)))
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	since := func() float64 { return time.Since(started).Seconds() }
	out, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 127, since(), false
	}
	defer out.Close()
	fmt.Fprintf(out, "$ %s\n", cmd)
	if direct && len(args) == 0 {
		if args = words(cmd); args == nil { // never a shell for a command that is to run without one
			fmt.Fprintln(out, "not plain words: this command is run without a shell, and is not run at all")
			return 127, since(), false
		}
	}
	c := shellCommand(cmd)
	if len(args) > 0 {
		c = exec.Command(args[0], args[1:]...)
		quiet(c)
	}
	c.Dir = cwd
	c.Env = env.list()
	c.Stdout, c.Stderr = out, out
	tree := ownTree(c)
	defer tree.close()
	tests := env["GATE_LANE"] == "test" && env["GATE_KIND"] != "go" // Go's tests may start builds, and a compile is never lowered. The others: they run beside another build's compile, and leave it the processor ("they don't fight for resources", Adrian, 23 December 2026)
	if endOnStop && stopping.Load() {
		fmt.Fprintln(out, "stopped: the gate was told to stop before launch")
		return stepCancelExit, since(), false
	}
	if !time.Now().Before(deadline) {
		return 124, since(), true
	}
	if err := tree.start(c); err != nil {
		fmt.Fprintf(out, "could not start: %v\n", err)
		return 127, since(), false
	}
	if tests {
		giveWay(c)
	}
	if stepsFile != "" {
		appendLine(stepsFile, fmt.Sprintf("%d %s", c.Process.Pid, leaderStart(c.Process.Pid, deadline)))
	}
	done, _ := detachedDone(c, nil)
	finished, cancelled := true, false
	limit := time.After(time.Until(deadline))
	asked := time.NewTicker(300 * time.Millisecond)
	defer asked.Stop()
	said, next := time.NewTimer(10*time.Second), 10*time.Second // then at 20, 40 and so on: a long run and a stuck one both looked like nothing
	defer said.Stop()
	for waiting := true; waiting; {
		select {
		case <-done:
			finished, waiting = time.Now().Before(deadline), false
		case <-limit:
			finished, waiting = false, false
		case <-said.C:
			eprint(fmt.Sprintf("still running after %.0f s: %s", since(), logPath))
			said.Reset(next)
			next *= 2
		case <-asked.C:
			if endOnStop && stopping.Load() {
				finished, waiting, cancelled = false, false, true
				fmt.Fprintf(out, "\nstopped: the gate was told to stop\n")
			}
		}
	}
	if !finished && !cancelled {
		fmt.Fprintf(out, "\nstopped: over the %d s wall-clock cap: its own limit, or what was left of the request's work time. Time in line is not counted.\n", int(timeoutS))
	}
	// End any remaining children on completion, cancellation or timeout.
	tree.endAll(c, finished)
	if !finished {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
		return either(cancelled, stepCancelExit, 124), since(), !cancelled
	}
	code := either(c.ProcessState != nil, c.ProcessState.ExitCode(), 0)
	if code < 0 {
		code = 1
		fmt.Fprintf(out, "\ngate: the program did not end by itself: %v\n", c.ProcessState) // killed: its own output says nothing of that
	}
	return code, since(), false
}

// toolMissing says a command ended because this machine has no such program, or could not start it: the machine is at fault and not the code.
func toolMissing(code int, tail string) bool {
	return code == 127 || code == 9009 || runtime.GOOS == "windows" && code != 0 && strings.Contains(tail, "is not recognized as an internal or external command")
}

// Wait for an already-started detached run independently of its launcher.
func detachedDone(c *exec.Cmd, err error) (<-chan struct{}, error) {
	if err != nil {
		return nil, err
	}
	gone := make(chan struct{})
	go func() { _ = c.Wait(); close(gone) }()
	return gone, nil
}

// Bound a short tool query. The last result indicates whether it ran to completion.
func capture(c *exec.Cmd, timeout time.Duration) (int, string, bool) {
	deadline := time.Now().Add(timeout)
	var out strings.Builder
	c.Stdout = &out
	code, ok := runQuery(c, deadline)
	if !ok {
		return 0, "", false
	}
	return code, out.String(), true
}

// Both short queries and streaming discovery own the process tree through
// exit, cancellation or deadline. The caller owns any explicit pipes.
func runQuery(c *exec.Cmd, deadline time.Time) (int, bool) {
	c.WaitDelay = 3 * time.Second
	tree := ownTree(c)
	defer tree.close()
	if endOnStop && stopping.Load() || !time.Now().Before(deadline) {
		return 0, false
	}
	if err := tree.start(c); err != nil {
		return 0, false
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	timer, poll := time.NewTimer(time.Until(deadline)), time.NewTicker(100*time.Millisecond)
	defer timer.Stop()
	defer poll.Stop()
	var waitErr error
	finished := false
wait:
	for {
		select {
		case waitErr = <-done:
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
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
		return 0, false
	}
	if !time.Now().Before(deadline) {
		return 0, false
	}
	// An exit status is a completed command. A pipe wait failure leaves output incomplete.
	if _, exited := waitErr.(*exec.ExitError); waitErr != nil && !exited {
		return 0, false
	}
	return c.ProcessState.ExitCode(), true
}
