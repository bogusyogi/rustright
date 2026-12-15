// Running a command we own, and the environment it gets.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// What a step gets from whoever started the gate: where programs and the user's folders are, and
// nothing else. A shell, a login service and a CI runner differ beyond that, and a build must not.
// A variable a build needs is named under "env" in the step list; its value is then part of every key.
var machineEnv = setOf(strings.Fields("PATH HOME USER LOGNAME USERNAME SHELL LANG LC_ALL LC_CTYPE TZ TMPDIR TMP TEMP " +
	"CARGO_HOME RUSTUP_HOME XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME XDG_RUNTIME_DIR SSH_AUTH_SOCK " +
	"HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY SSL_CERT_FILE SSL_CERT_DIR " +
	"SYSTEMROOT SYSTEMDRIVE WINDIR COMSPEC PATHEXT USERPROFILE HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA ALLUSERSPROFILE PUBLIC " +
	"PROGRAMFILES PROGRAMFILES(X86) PROGRAMW6432 COMMONPROGRAMFILES COMMONPROGRAMFILES(X86) COMMONPROGRAMW6432 " +
	"COMPUTERNAME OS NUMBER_OF_PROCESSORS PROCESSOR_ARCHITECTURE"))

// Variables the gate sets itself: never taken from the caller, whatever the step list declares.
var ownEnv = setOf(strings.Fields("CARGO_TARGET_DIR CARGO_BUILD_TARGET_DIR CARGO_BUILD_BUILD_DIR CARGO_BUILD_JOBS CARGO_TERM_VERBOSE CARGO_TERM_COLOR " +
	"CARGO_MAKEFLAGS RUSTC_WRAPPER RUSTC_WORKSPACE_WRAPPER RUSTDOC RUSTC_BOOTSTRAP " +
	"GOCACHE GOMODCACHE GOFLAGS GOTOOLCHAIN GOENV " +
	"GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GATE_LEASE GATE_JOBS GATE_LANE GATE_COMMIT GATE_WORKSPACE GATE_TARGET_DIR GATE_BUILD_DIR GATE_REFUSAL_WITNESS GATE_EXECUTABLE"))

// Env is a step's environment. Names are matched as the platform does.
type Env map[string]string

// diagnosticTail retains the last bytes of a subprocess's diagnostic stream.
// Installer progress may be long; failure still needs the underlying error.
type diagnosticTail struct{ bytes []byte }

func (b *diagnosticTail) Write(p []byte) (int, error) {
	const limit = 16 * 1024
	n := len(p)
	if len(p) >= limit {
		b.bytes = append(b.bytes[:0], p[len(p)-limit:]...)
	} else {
		if excess := len(b.bytes) + len(p) - limit; excess > 0 {
			b.bytes = b.bytes[excess:]
		}
		b.bytes = append(b.bytes, p...)
	}
	return n, nil
}

func (b *diagnosticTail) String() string { return strings.TrimSpace(string(b.bytes)) }

// stepEnv is what a step is given of this process's environment: the
// machine's own variables and the ones the step list declares.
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
		env[name] = value
	}
	// No step downloads a toolchain: the gate installs what a commit pins, once, before any step (installPinned).
	if !keep["RUSTUP_AUTO_INSTALL"] {
		env["RUSTUP_AUTO_INSTALL"] = "0"
	}
	for name, value := range env {
		if strings.EqualFold(name, "PATH") && isDir(nativeDir()) {
			env[name] = nativeDir() + string(os.PathListSeparator) + value // the native stand-ins come first
		}
	}
	return env
}

func (e Env) with(pairs ...string) Env {
	out := make(Env, len(e)+len(pairs)/2)
	for k, v := range e {
		out[k] = v
	}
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

// refusalWitness binds refusals to this command, not to a shared log. The
// file starts empty and is checked only after the owned process tree ends.
func refusalWitness(env Env) (Env, string, error) {
	dir := p("state", "refusals")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	f, err := os.CreateTemp(dir, "step-")
	if err != nil {
		return nil, "", err
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		remove(path)
		return nil, "", err
	}
	return env.with("GATE_REFUSAL_WITNESS", path), path, nil
}

func refusalProblem(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "compiler refusal witness unavailable: " + err.Error()
	}
	if len(b) != 0 {
		return "compiler admission refused during this step: " + strings.TrimSpace(string(b))
	}
	return ""
}

// runLogged runs one shell command, with its output in a log file, as the
// owner of its whole process tree.
//
// Returns (exit code, seconds, timed out). Nothing ends the command early
// except the wall-clock cap. When it has exited, anything it left running
// is ended too, so no stray process outlives its step.
// cancelFile is set only in a job's runner: the file `gate cancel <job>`
// leaves for a job that has started. Nothing else stops a running step
// before its cap: no guard, no measurement, no idle timer.
var cancelFile string

// endOnStop is set by `gate ci`, which runs Class A in the process a person
// may interrupt: a command it has running is then ended with its tree, not
// left behind in a session of its own (the review of 9c854ca, 1.9).
var endOnStop bool

func cancelAsked() bool { return cancelFile != "" && exists(cancelFile) }

// direct runs cmd's words without a shell, so that the process started is
// the program named (a step that signs; see words).
func runLogged(cmd string, direct bool, cwd string, env Env, logPath string, timeoutS float64, onStart func(pid int), args ...string) (int, float64, bool) {
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	started := time.Now()
	since := func() float64 { return time.Since(started).Seconds() }
	out, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 127, since(), false
	}
	defer out.Close()
	fmt.Fprintf(out, "$ %s\n", cmd)
	guarded, witness, err := refusalWitness(env)
	if err != nil {
		fmt.Fprintln(out, err)
		return 127, since(), false
	}
	defer remove(witness)
	c := shellCommand(cmd)
	if len(args) > 0 {
		c = exec.Command(args[0], args[1:]...)
		quiet(c)
	} else if w := words(cmd); direct && w == nil { // never a shell for a command that is to run without one
		fmt.Fprintln(out, "not plain words: this command is run without a shell, and is not run at all")
		return 127, since(), false
	} else if direct {
		c = exec.Command(w[0], w[1:]...)
		quiet(c)
	}
	c.Dir = cwd
	c.Env = guarded.list()
	c.Stdout, c.Stderr = out, out
	tree := ownTree(c)
	if err := c.Start(); err != nil {
		fmt.Fprintf(out, "could not start: %v\n", err)
		tree.close()
		return 127, since(), false
	}
	if !tree.adopt(c) {
		_ = c.Wait()
		fmt.Fprintln(out, "stopped at once: the gate could not own this command's process tree")
		return 127, since(), false
	}
	if onStart != nil {
		onStart(c.Process.Pid)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	finished, cancelled := true, false
	limit := time.After(time.Duration(timeoutS * float64(time.Second)))
	asked := time.NewTicker(300 * time.Millisecond)
	defer asked.Stop()
	for waiting := true; waiting; {
		select {
		case <-done:
			waiting = false
		case <-limit:
			finished, waiting = false, false
			fmt.Fprintf(out, "\nstopped: over the %d s wall-clock cap\n", int(timeoutS))
		case <-asked.C:
			if cancelAsked() {
				finished, cancelled, waiting = false, true, false
				fmt.Fprintf(out, "\nstopped: this job was cancelled by name (gate cancel)\n")
			} else if endOnStop && stopping.Load() {
				finished, waiting = false, false
				fmt.Fprintf(out, "\nstopped: the gate was told to stop\n")
			}
		}
	}
	// The command has exited, hit the cap or been cancelled. End what is
	// left of its tree.
	tree.endAll(c, finished)
	if !finished {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}
	tree.close()
	if cancelled {
		return 130, since(), false
	}
	if !finished {
		return 124, since(), true
	}
	code := 0
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	if code < 0 {
		code = 1 // ended by a signal
	}
	if why := refusalProblem(witness); why != "" {
		fmt.Fprintln(out, why)
		return 1, since(), false
	}
	return code, since(), false
}

// capture runs a short question to a tool, not a step: a version command, a
// query to Blueprint. It is the one place such a question is cut off. It
// answers with the exit code and what was printed; ok is false when the
// question could not be started or took too long.
func capture(c *exec.Cmd, timeout time.Duration) (int, string, bool) {
	var out strings.Builder
	c.Stdout = &out
	tree := ownTree(c)
	defer tree.close()
	if err := c.Start(); err != nil {
		return 0, "", false
	}
	if !tree.adopt(c) {
		_ = c.Wait()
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
			if cancelAsked() || endOnStop && stopping.Load() {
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
