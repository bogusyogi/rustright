//go:build windows

package main

import (
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// Each Windows job terminates all of its processes on close.
const exeSuffix = ".exe"

var (
	k32          = syscall.NewLazyDLL("kernel32.dll")
	createJob    = k32.NewProc("CreateJobObjectW")
	setJob       = k32.NewProc("SetInformationJobObject")
	assignJob    = k32.NewProc("AssignProcessToJobObject")
	terminateJob = k32.NewProc("TerminateJobObject")
	resumeProc   = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")
)

// JobObjectExtendedLimitInformation: only LimitFlags is nonzero on Windows 64-bit.
type extendedLimit struct {
	_     [2]uint64
	Flags uint32
	_     [124]byte
}

var _ [144]byte = [unsafe.Sizeof(extendedLimit{})]byte{}
var _ [16]byte = [unsafe.Offsetof(extendedLimit{}.Flags)]byte{}
var _ [8]byte = [unsafe.Alignof(extendedLimit{})]byte{}
var _ [8]byte = [unsafe.Sizeof(uintptr(0))]byte{}

const (
	createNewProcessGroup  = 0x00000200
	createSuspended        = 0x00000004
	detachedProcess        = 0x00000008
	createNoWindow         = 0x08000000
	createBreakawayFromJob = 0x01000000
)

// /s strips the outer wrapper quotes and preserves the command's own quotes.
func shellCommand(cmd string) *exec.Cmd {
	shell := cmp.Or(os.Getenv("COMSPEC"), "cmd.exe")
	c := exec.Command(shell)
	quiet(c)
	c.SysProcAttr.CmdLine = `"` + shell + `" /d /s /c "` + cmd + `"`
	return c
}

// quiet stops helper commands (git) from flashing console windows.
func quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// noConsole is for a program that starts none of its own. Windows starts a second program, the console, beside every one that has a console,
// and the Dell starts at most 185 programs a second (measured 22 December 2026: git with a console 80 to 137, without 185).
func noConsole(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess}
}

// A variable, so that a test can take the Job Object away.
var newJob = func() (uintptr, bool) {
	h, _, _ := createJob.Call(0, 0)
	if h == 0 {
		return 0, false
	}
	var l extendedLimit
	l.Flags = 0x2000 // kill on job close
	// 9 = JobObjectExtendedLimitInformation
	ok, _, _ := setJob.Call(h, 9, uintptr(unsafe.Pointer(&l)), unsafe.Sizeof(l))
	if ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0, false
	}
	return h, true
}

type procTree struct{ job uintptr }

func ownTree(c *exec.Cmd) *procTree {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	// The runner is detached and has no console, so a console program started
	// without CREATE_NO_WINDOW opens a window of its own (every `rustc -vV` did).
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= createNoWindow | createNewProcessGroup | createSuspended // it runs once the job owns it
	job, ok := newJob()
	if !ok {
		c.Err = errors.New("the gate has no Job Object to own this command's process tree")
	}
	return &procTree{job: job}
}

// Assign the still-suspended step to its job before any child can start.
func (t *procTree) start(c *exec.Cmd) error {
	if err := c.Start(); err != nil {
		return err
	}
	// PROCESS_SET_QUOTA | PROCESS_TERMINATE | PROCESS_SUSPEND_RESUME
	h, err := syscall.OpenProcess(0x0100|0x0001|0x0800, false, uint32(c.Process.Pid))
	if err == nil {
		ok, _, _ := assignJob.Call(t.job, uintptr(h))
		status := uintptr(1)
		if ok != 0 {
			status, _, _ = resumeProc.Call(uintptr(h))
		}
		_ = syscall.CloseHandle(h)
		if status == 0 {
			return nil
		}
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	quiet(k)
	_ = k.Run()
	t.close()
	_ = c.Process.Kill()
	_ = c.Wait()
	return either[error](err != nil, err, errors.New("the gate could not own this command's process tree"))
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) { _, _, _ = terminateJob.Call(t.job, 1) }

func (t *procTree) close() {
	if t.job != 0 {
		_ = syscall.CloseHandle(syscall.Handle(t.job))
		t.job = 0
	}
}

func ownsTrees() bool {
	h, ok := newJob()
	_ = syscall.CloseHandle(syscall.Handle(h))
	return ok
}

func endGroup(pid int) {}

// giveWay does nothing here. Windows gives a lower priority no time at all while a compile wants every core: on the busy Dell a test step of
// a few milliseconds was stopped at its limit of 15 s (24 December 2026), as a compile had been two days before.
func giveWay(*exec.Cmd) {}

// The Job owns termination. Recovery waits for the recorded process to
// exit before reporting cancellation, even when its runner died abruptly.
// Never identify a step by its reusable process number alone.
func leaderStart(pid int, limits ...time.Time) string {
	h, err := syscall.OpenProcess(0x101000, false, uint32(pid)) // SYNCHRONIZE | PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	var created, exited, kernel, user syscall.Filetime
	if status, err := syscall.WaitForSingleObject(h, 0); err != nil || status != syscall.WAIT_TIMEOUT {
		return ""
	}
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil || created == (syscall.Filetime{}) {
		return ""
	}
	return "win:" + strconv.FormatInt(created.Nanoseconds(), 10)
}

// stopRun and killRun end a detached run's whole tree: a detached process has no console to be interrupted on.
// stopRun asks, as SIGTERM does: Windows has no signal for a process without a console, so the request is a file its run looks for. The run was
// killed instead, and one that lived a moment longer than its step stored a failure over the pass it had (the Dell, 23 December 2026).
func stopRun(pid int) { _ = writeBytes(p("stops", strconv.Itoa(pid)), nil) }

func onStopRequest(stop func()) {
	request := p("stops", strconv.Itoa(os.Getpid()))
	remove(request) // of an earlier process with this number
	go func() {
		for ; !isFile(request); time.Sleep(200 * time.Millisecond) {
		}
		remove(request)
		stop()
	}()
}

func killRun(pid int) {
	c := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	quiet(c)
	_, _, _ = capture(c, 30*time.Second)
}

func spawnDetached(argv []string, env []string) (<-chan struct{}, error) {
	start := func(flags uint32) (*exec.Cmd, error) {
		c := exec.Command(argv[0], argv[1:]...)
		c.Env = env
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		return c, c.Start()
	}
	flags := uint32(detachedProcess | createNewProcessGroup)
	c, err := start(flags | createBreakawayFromJob)
	if err != nil {
		c, err = start(flags)
	}
	return detachedDone(c, err)
}

type lockHandle = syscall.Handle

func (l *OsLock) acquire() bool {
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	name, err := syscall.UTF16PtrFromString(l.path)
	if err != nil {
		return false
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	const sharingViolation = syscall.Errno(32) // another run holds it
	if err != nil && err != sharingViolation {
		l.note(&os.PathError{Op: "open", Path: l.path, Err: err})
	} else {
		l.note(nil)
	}
	if err != nil {
		return false
	}
	l.handle = h
	return true
}

func closeLock(h lockHandle) { _ = syscall.CloseHandle(h) }

// A no-sharing Windows ticket must be closed before deletion.
func (l *OsLock) discardTicket() {
	l.release()
	_ = os.Remove(l.path)
}

func stopSignals() []os.Signal { return []os.Signal{os.Interrupt} }

func raiseFileLimit() uint64 { return 0 }

// Read executable names from one snapshot. Do not launch a shell or request command lines.
func launchers() map[int]launcherInfo {
	table := map[int]launcherInfo{}
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return table
	}
	defer syscall.CloseHandle(snap)
	entry := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snap, &entry); err == nil; err = syscall.Process32Next(snap, &entry) {
		table[int(entry.ProcessID)] = launcherInfo{int(entry.ParentProcessID), syscall.UTF16ToString(entry.ExeFile[:])}
	}
	// A Windows parent PID can outlive its process and be reassigned.
	// Keep only ancestors whose process existed when the child started.
	child := os.Getpid()
	born := launcherBirth(child)
	for n := 0; n < 5; n++ {
		parent := table[child].parent
		if parent <= 1 {
			break
		}
		when := launcherBirth(parent)
		if when == 0 || when > born {
			delete(table, parent)
			break
		}
		child, born = parent, when
	}
	return table
}

func launcherBirth(pid int) int64 {
	h, err := syscall.OpenProcess(0x1000, false, uint32(pid)) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return created.Nanoseconds()
}
