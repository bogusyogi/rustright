//go:build windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

// Process ownership on Windows: a Job Object set to end its processes when
// it is closed. Everything the command starts joins the job, so the tree can
// be ended as one, and it ends by itself if the runner dies.
// NOT YET RUN ON A REAL WINDOWS MACHINE.

const exeSuffix = ".exe"

var (
	k32          = syscall.NewLazyDLL("kernel32.dll")
	createJob    = k32.NewProc("CreateJobObjectW")
	setJob       = k32.NewProc("SetInformationJobObject")
	assignJob    = k32.NewProc("AssignProcessToJobObject")
	terminateJob = k32.NewProc("TerminateJobObject")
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
// stopService ends a service this process started. NOT YET RUN on Windows.
func stopService(c *exec.Cmd) {
	_ = c.Process.Kill()
	_ = c.Wait()
}

func quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

func newJob() (uintptr, bool) {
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
	c.SysProcAttr.CreationFlags |= createNewProcessGroup
	t := &procTree{}
	t.job, t.has = newJob()
	return t
}

func (t *procTree) adopt(c *exec.Cmd) {
	if !t.has {
		return
	}
	// PROCESS_SET_QUOTA | PROCESS_TERMINATE
	h, err := syscall.OpenProcess(0x0100|0x0001, false, uint32(c.Process.Pid))
	if err == nil {
		ok, _, _ := assignJob.Call(t.job, uintptr(h))
		_ = syscall.CloseHandle(h)
		if ok != 0 {
			return
		}
	}
	t.close()
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) {
	if t.has {
		_, _, _ = terminateJob.Call(t.job, 1)
		return
	}
	if !finished {
		k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
		quiet(k)
		_ = k.Run()
	}
}

func (t *procTree) close() {
	if t.has {
		_ = syscall.CloseHandle(syscall.Handle(t.job))
		t.has = false
	}
}

func ownershipMode() string {
	if h, ok := newJob(); ok {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return "job object"
	}
	return "taskkill fallback (job object unavailable)"
}

// On Windows the Job Object ends every child when the runner dies, so there
// is no group left to find or end.
func groupAlive(pid int) bool { return false }
func endGroup(pid int)        {}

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
	_ = os.MkdirAll(dirOf(l.path), 0o755)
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

func stopSignals() []os.Signal { return []os.Signal{os.Interrupt} }
