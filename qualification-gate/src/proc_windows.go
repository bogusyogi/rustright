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
	"unsafe"
)

// Process ownership on Windows: a Job Object set to end its processes when
// it is closed. Everything the command starts joins the job, so the tree can
// be ended as one, and it ends by itself if the runner dies. Where the system
// gives no Job Object, nothing is started: jobs are refused.

const exeSuffix = ".exe"

// procOf is the process that started pid (or 0) and pid's program name, from
// one snapshot of the system's processes taken the first time it is asked, as
// macOS reads ps once. The processes that ask (the stand-ins) live for one
// compile; a snapshot of every process for each step up the tree cost more.
// Whether the parent still runs, and is older, is asked live (olderParent).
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

// inSession: Windows has no sessions of this kind; the walk up the tree answers.
func inSession(int) bool { return false }

// olderParent is parent if it still runs and was started before pid, else 0.
// Windows gives the id of a process that has ended to a new one, so a process
// started later under the parent's old id is not pid's parent.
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
	lockFileEx   = k32.NewProc("LockFileEx")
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

// adopt puts the started, still suspended command in the job and lets it
// run, so nothing it starts is outside the job (the review of 9c854ca, 1.3:
// it was started running and put in the job a moment later). If that fails
// the command is ended at once and false returned: it is not run where
// nothing owns its tree.
func (t *procTree) adopt(c *exec.Cmd) bool {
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
			return true
		}
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	quiet(k)
	_ = k.Run()
	t.close()
	return false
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

func ownershipMode() string {
	return either(ownsTrees(), "job object", "none: no job object, so jobs are refused")
}

// On Windows the Job Object ends every child when the runner dies, so there
// is no group left to find or end.
func groupAlive(pid int) bool    { return false }
func endGroup(pid int)           {}
func bootID() string             { return "" } // nothing is ended by number here
func leaderStart(pid int) string { return "" }

// spawnDetached starts a process that keeps running if its parent dies.
// The returned channel is closed when it exits.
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
	h    syscall.Handle
	held bool
}

func (l *OsLock) acquire() bool {
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	name, err := syscall.UTF16PtrFromString(l.path)
	if err != nil {
		return false
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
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

// lockAsCargo takes one of Cargo's locks as Cargo takes it (LockFileEx, every kind of sharing allowed),
// so a Cargo that starts meanwhile waits for it instead of failing to open the file. false: Cargo holds it now.
func lockAsCargo(path string) (func(), bool) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, false
	}
	var over syscall.Overlapped // shared (two copies may read at once; Cargo, which writes, waits), and fail at once rather than wait
	if r, _, _ := lockFileEx.Call(uintptr(h), 1, 0, ^uintptr(0), ^uintptr(0), uintptr(unsafe.Pointer(&over))); r == 0 {
		_ = syscall.CloseHandle(h)
		return nil, false
	}
	return func() { _ = syscall.CloseHandle(h) }, true
}

func stopSignals() []os.Signal { return []os.Signal{os.Interrupt} }

// raiseFileLimit: Windows has no per-process limit of this kind to raise.
func raiseFileLimit() uint64 { return 0 }
