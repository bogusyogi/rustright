// Running a command we own, and the environment it gets.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// The variables a step gets from the gate's own environment: what finding a
// program, a home, a temporary folder and the system needs. Every other
// variable is removed, unless the step list names it under "env". All of
// them, these and the named, are in every cache key (Config.context).
var passEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE",
	"TZ", "TMPDIR", "TMP", "TEMP", "CARGO_HOME", "RUSTUP_HOME", "USERPROFILE", "USERNAME",
	"HOMEDRIVE", "HOMEPATH", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "SYSTEMDRIVE", "OS",
	"PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "COMMONPROGRAMFILES",
	"COMMONPROGRAMFILES(X86)", "COMMONPROGRAMW6432", "APPDATA", "LOCALAPPDATA",
	"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE"}

// Variables the gate sets itself. They are always removed first, whatever
// the step list declares.
var ownEnv = map[string]bool{
	"CARGO_TARGET_DIR": true, "CARGO_BUILD_TARGET_DIR": true,
	"CARGO_BUILD_JOBS": true, "CARGO_TERM_VERBOSE": true,
	"CARGO_TERM_COLOR": true, "GIT_DIR": true, "GIT_WORK_TREE": true,
	"GIT_INDEX_FILE": true, "GATE_LEASE": true, "GATE_JOBS": true,
	"GATE_LANE": true, "GATE_COMMIT": true, "GATE_WORKSPACE": true,
	"GATE_TARGET_DIR": true, "GATE_TOKENS": true, "GATE_REFUSAL_WITNESS": true,
	"CARGO_PKG_NAME": true, // a native tool started under cargo takes no token
}

// Env is a step's environment. Names are matched as the platform does.
type Env map[string]string

// environ is the environment steps start from: the broker's, which its
// runners inherit. The service keys with what the broker recorded, so a
// broker started with other values is not answered from the service's.
var environ = os.Environ

func lookupEnv(name string) (string, bool) {
	for _, kv := range environ() {
		if n, v, ok := strings.Cut(kv, "="); ok && (n == name || (runtime.GOOS == "windows" && strings.EqualFold(n, name))) {
			return v, true
		}
	}
	return "", false
}

// stepEnv is this process's environment, cut to passEnv and the names in
// declared (the step list's "env"), less the gate's own.
func stepEnv(declared []string) Env {
	keep := map[string]bool{}
	for _, name := range append(declared, passEnv...) {
		keep[strings.ToUpper(name)] = true
	}
	env := Env{}
	for _, kv := range environ() {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		upper := strings.ToUpper(name)
		if ownEnv[upper] || !keep[upper] {
			continue
		}
		env[name] = value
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
	sort.Strings(out) // in order: it is part of a fingerprint's identity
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

func cancelAsked() bool { return cancelFile != "" && exists(cancelFile) }

// direct runs cmd's words without a shell, so that the process started is
// the program named (a step that signs; see words).
func runLogged(cmd string, direct bool, cwd string, env Env, logPath string, timeoutS float64, onStart func(pid int)) (int, float64, bool) {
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
	if w := words(cmd); direct && w != nil {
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
	if err := c.Start(); err != nil {
		return 0, "", false
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(timeout):
		_ = c.Process.Kill()
		<-done
		return 0, "", false
	}
	return c.ProcessState.ExitCode(), out.String(), true
}
