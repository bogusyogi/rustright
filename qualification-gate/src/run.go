// Running a command we own, and the environment it gets.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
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

type cargoTimingWriter struct {
	built, fresh, compiles, reuses int
	mu                             sync.Mutex
	buf                            []byte
	started                        time.Time
	last                           time.Time
	crates                         map[string]float64
}

func (w *cargoTimingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		at := slices.Index(w.buf, '\n')
		if at < 0 {
			break
		}
		line := strings.TrimSpace(string(w.buf[:at]))
		w.buf = w.buf[at+1:]
		w.observe(line, time.Now())
	}
	return len(p), nil
}

func (w *cargoTimingWriter) flush() map[string]float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if line := strings.TrimSpace(string(w.buf)); line != "" {
		w.observe(line, time.Now())
	}
	w.buf = nil
	return maps.Clone(w.crates)
}

func (w *cargoTimingWriter) observe(line string, at time.Time) {
	if !strings.HasPrefix(line, "{") {
		if strings.HasPrefix(line, "Fresh ") {
			w.reuses++
		}
		if rest, ok := strings.CutPrefix(line, "Compiling "); ok {
			w.compiles++
			if name, _, _ := strings.Cut(strings.TrimSpace(rest), " "); name != "" {
				w.record(name, at)
			}
		} else if rest, ok := strings.CutPrefix(line, "Checking "); ok {
			if name, _, _ := strings.Cut(strings.TrimSpace(rest), " "); name != "" {
				w.record(name, at)
			}
		}
		return
	}
	var artifact struct {
		Reason       string `json:"reason"`
		Fresh        *bool  `json:"fresh"`
		PackageID    string `json:"package_id"`
		ManifestPath string `json:"manifest_path"`
	}
	if json.Unmarshal([]byte(line), &artifact) == nil && artifact.Reason == "compiler-artifact" && artifact.Fresh != nil {
		if *artifact.Fresh {
			w.fresh++
			return
		}
		w.built++
		if name, _ := packageOf(artifact.PackageID, artifact.ManifestPath); name != "" {
			w.record(name, at)
		}
	}
}

func (w *cargoTimingWriter) record(name string, at time.Time) {
	if w.crates == nil {
		w.crates = map[string]float64{}
	}
	prev := w.last
	if prev.IsZero() {
		prev = w.started
	}
	if d := at.Sub(prev).Seconds(); d > w.crates[name] {
		w.crates[name] = round3(d)
	}
	w.last = at
}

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
	// A synthesized command has no independent owner decision. Fail closed
	// even if the planner never saw its final form.
	if rustTestCmd.MatchString(cleanRustCmd.Replace(cmd)) {
		fmt.Fprintln(out, "gate: Rust test command has no execution approval")
		return 1, since(), false
	}
	if direct && len(args) == 0 {
		if args = words(cmd); len(args) == 0 {
			fmt.Fprintln(out, "not plain words: this command is run without a shell, and is not run at all")
			return 127, since(), false
		}
	}
	c := shellCommand(cmd)
	if len(args) > 0 {
		c = exec.Command(args[0], args[1:]...)
		quiet(c)
	}
	c.Dir, c.Env = cwd, env.list()
	// A cargo step's output is also read for its crates' times. The child still gets a file, our own pipe, never one
	// that Wait holds open: what it leaves running must not keep a finished step waiting.
	var timing *cargoTimingWriter
	sink, copied := out, make(chan struct{})
	if namesCargo.MatchString(cmd) {
		if r, w, err := os.Pipe(); err == nil {
			timing, sink = &cargoTimingWriter{started: started}, w
			go func() {
				_, _ = io.Copy(io.MultiWriter(out, timing), r)
				close(copied)
			}()
			defer r.Close()
			defer w.Close()
		}
	}
	c.Stdout, c.Stderr = sink, sink
	tree := ownTree(c)
	defer tree.close()
	if env["GATE_LANE"] == "test" && env["GATE_KIND"] != "go" && c.Err == nil {
		giveWay(c) // Go tests can start compiles. A compile is never lowered.
	}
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
	finishCommand := observeCommand(logPath, cmd, time.Now())
	if stepsFile != "" {
		appendLine(stepsFile, fmt.Sprintf("%d %s", c.Process.Pid, leaderStart(c.Process.Pid, deadline)))
	}
	done, _, finished, cancelled := waitStep(c, deadline, started, logPath)
	ended := time.Now()
	if cancelled {
		fmt.Fprintln(out, "\nstopped: the gate was told to stop")
	} else if !finished {
		fmt.Fprintf(out, "\nstopped: over the %d s wall-clock cap: its own limit, or what was left of the request's work time. Time in line is not counted.\n", int(timeoutS))
	}
	tree.endAll(c, finished)
	if timing != nil {
		_ = sink.Close()
		select {
		case <-copied:
		case <-time.After(2 * time.Second): // something outside the tree still holds it
		}
	}
	if !finished {
		waitForExit(done)
		select {
		case <-done:
			finishCommand(time.Now(), either(cancelled, stepCancelExit, 124), !cancelled, cancelled, timing)
		default:
		}
		return either(cancelled, stepCancelExit, 124), since(), !cancelled
	}
	code := c.ProcessState.ExitCode()
	if code < 0 {
		code = 1
		fmt.Fprintf(out, "\ngate: the program did not end by itself: %v\n", c.ProcessState) // killed: its own output says nothing of that
	}
	if timing != nil {
		noteCrateTimings(timing.flush())
	}
	finishCommand(ended, code, false, false, timing)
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
	return observeExit(c, new(error)), nil
}

// Publish the wait result before the only notification, a close visible to every observer.
func observeExit(c *exec.Cmd, result *error) <-chan struct{} {
	gone := make(chan struct{})
	go func() { *result = c.Wait(); close(gone) }()
	return gone
}

// A late exit stays observable to cleanup after the caller ends its process tree.
func waitStep(c *exec.Cmd, deadline, started time.Time, log string) (<-chan struct{}, error, bool, bool) {
	var err error
	done := observeExit(c, &err)
	limit := time.After(time.Until(deadline))
	poll := time.NewTicker(either(log == "", 100*time.Millisecond, 300*time.Millisecond))
	defer poll.Stop()
	say, next := time.After(10*time.Second), 10*time.Second
	for {
		select {
		case <-done:
			return done, err, log == "" || time.Now().Before(deadline), false
		case <-limit:
			return done, nil, false, false
		case <-poll.C:
			if endOnStop && stopping.Load() {
				return done, nil, false, true
			}
		case <-say:
			if log != "" {
				eprint(fmt.Sprintf("still running after %.0f s: %s", time.Since(started).Seconds(), log))
				say, next = time.After(next), next*2
			}
		}
	}
}

func waitForExit(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
}

// Bound a short tool query. The last result indicates whether it ran to completion.
func capture(c *exec.Cmd, timeout time.Duration) (int, string, bool) {
	var out strings.Builder
	c.Stdout = &out
	code, ok := runQuery(c, time.Now().Add(timeout))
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
	if endOnStop && stopping.Load() || !time.Now().Before(deadline) || tree.start(c) != nil {
		return 0, false
	}
	done, waitErr, finished, _ := waitStep(c, deadline, time.Time{}, "")
	tree.endAll(c, finished)
	if !finished {
		waitForExit(done)
		return 0, false
	}
	if _, exited := waitErr.(*exec.ExitError); !time.Now().Before(deadline) || waitErr != nil && !exited {
		return 0, false
	}
	return c.ProcessState.ExitCode(), true
}
