//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Each Windows job terminates all of its processes on close.
const exeSuffix = ".exe"

// One snapshot per stand-in invocation. Check the parent birth time live.
func procOf(pid int) (int, string) {
	row, ok := processTable()[pid]
	if !ok {
		return 0, ""
	}
	return olderParent(row.parent, pid), row.name
}

type processRow struct {
	parent int
	name   string
}

var processTable = sync.OnceValue(func() map[int]processRow {
	table := map[int]processRow{}
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return table
	}
	defer syscall.CloseHandle(snap)
	entry := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snap, &entry); err == nil; err = syscall.Process32Next(snap, &entry) {
		table[int(entry.ProcessID)] = processRow{int(entry.ParentProcessID), syscall.UTF16ToString(entry.ExeFile[:])}
	}
	return table
})

// Discard a reused parent PID.
func olderParent(parent, pid int) int {
	if born := started(parent); born == 0 || born > started(pid) {
		return 0
	}
	return parent
}

func started(pid int) int64 {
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

var (
	k32          = syscall.NewLazyDLL("kernel32.dll")
	createJob    = k32.NewProc("CreateJobObjectW")
	setJob       = k32.NewProc("SetInformationJobObject")
	assignJob    = k32.NewProc("AssignProcessToJobObject")
	terminateJob = k32.NewProc("TerminateJobObject")
	resumeProc   = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")
)

type basicLimit struct {
	PerProcessTime, PerJobTime int64
	Flags                      uint32
	MinWS, MaxWS               uintptr
	Active                     uint32
	Affinity                   uintptr
	Priority, Scheduling       uint32
}
type ioCounters struct{ Read, Write, Other, ReadBytes, WriteBytes, OtherBytes uint64 }
type extendedLimit struct {
	Basic                                          basicLimit
	IO                                             ioCounters
	ProcessMemory, JobMemory, PeakProcess, PeakJob uintptr
}

// Compile-time layout check: the build fails if the struct is not 144 bytes.
var _ [144 - int(unsafe.Sizeof(extendedLimit{}))]byte
var _ [int(unsafe.Sizeof(extendedLimit{})) - 144]byte

const (
	createNewProcessGroup  = 0x00000200
	createSuspended        = 0x00000004
	detachedProcess        = 0x00000008
	createNoWindow         = 0x08000000
	createBreakawayFromJob = 0x01000000
)

func comspec() string {
	if c := os.Getenv("COMSPEC"); c != "" {
		return c
	}
	return "cmd.exe"
}

// /s strips the outer wrapper quotes and preserves the command's own quotes.
func shellCommand(cmd string) *exec.Cmd {
	c := exec.Command(comspec())
	c.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `"` + comspec() + `" /d /s /c "` + cmd + `"`,
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
	return c
}

// quiet stops helper commands (git) from flashing console windows.
func quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// noConsole is for a program that starts none of its own. Windows starts a second program, the console, beside every one that has a console,
// and the Dell starts at most 185 programs a second (measured 22 December 2026: git with a console 80 to 137, without 185).
func noConsole(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008} } // DETACHED_PROCESS

// A variable, so that a test can take the Job Object away.
var newJob = func() (uintptr, bool) {
	h, _, _ := createJob.Call(0, 0)
	if h == 0 {
		return 0, false
	}
	var l extendedLimit
	l.Basic.Flags = 0x2000 // kill on job close
	// 9 = JobObjectExtendedLimitInformation
	ok, _, _ := setJob.Call(h, 9, uintptr(unsafe.Pointer(&l)), unsafe.Sizeof(l))
	if ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0, false
	}
	return h, true
}

type procTree struct {
	job uintptr
	has bool
}

func ownTree(c *exec.Cmd) *procTree {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	// The runner is detached and has no console, so a console program started
	// without CREATE_NO_WINDOW opens a window of its own (every `rustc -vV` did).
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= createNoWindow | createNewProcessGroup | createSuspended // it runs once the job owns it
	t := &procTree{}
	if t.job, t.has = newJob(); !t.has {
		c.Err = errors.New("the gate has no Job Object to own this command's process tree")
	}
	return t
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
	if err != nil {
		return err
	}
	return errors.New("the gate could not own this command's process tree")
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) { _, _, _ = terminateJob.Call(t.job, 1) }

func (t *procTree) close() {
	if t.has {
		_ = syscall.CloseHandle(syscall.Handle(t.job))
		t.has = false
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

func leaderStart(pid int) string { return "" }

// processGoneB on Windows is false: the system gives no word that a process is gone, since Windows reads no start for one. A run's lock says it
// instead, in liveRuns, and identityReadableB says so (six2, look).
func processGoneB(pid int) bool { return false }

// identityReadableB is whether a process's start can be read, so that an empty start is an unanswered question (Unix) or none at all (Windows).
func identityReadableB() bool { return false }

// stopRun and killRun end a detached run's whole tree: a detached process has no console to be interrupted on.
// stopRun asks, as SIGTERM does: Windows has no signal for a process without a console, so the request is a file its run looks for. The run was
// killed instead, and one that lived a moment longer than its step stored a failure over the pass it had (the Dell, 23 December 2026).
func stopRun(pid int) error { // an error means nothing will ask the run to stop (P050, 26 December 2026)
	if pid <= 1 { // no run's process (attack 22, 4)
		return os.ErrInvalid
	}
	return writeBytes(p("stops", strconv.Itoa(pid)), nil)
}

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
	if pid <= 1 { // no run's process (attack 22, 4)
		return
	}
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
	if err != nil {
		return nil, err
	}
	gone := make(chan struct{})
	go func() { _ = c.Wait(); close(gone) }()
	return gone, nil
}

// OsLock opens the file with no sharing; Windows releases it if we die.
type OsLock struct {
	path string
	last bool // it goes behind everyone who waits, whenever its run came
	h    syscall.Handle
	held bool
	lockFault
}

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
	l.h, l.held = h, true
	return true
}

func (l *OsLock) release() {
	if l.held {
		_ = syscall.CloseHandle(l.h)
		l.held = false
	}
}

func stopSignals() []os.Signal { return []os.Signal{os.Interrupt} }

func raiseFileLimit() uint64 { return 0 }
