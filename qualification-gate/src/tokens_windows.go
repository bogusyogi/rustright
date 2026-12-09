//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// The same pool as tokens_unix.go, as a named semaphore, which is the form
// cargo reads on Windows. The name is the job's, so a broker that starts
// again finds the pools of the jobs still running.
type jobPool struct{ handle syscall.Handle }

var (
	createSemaphore  = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateSemaphoreW")
	releaseSemaphore = syscall.NewLazyDLL("kernel32.dll").NewProc("ReleaseSemaphore")
)

// openPool opens a job's pool, empty when the job is new. CreateSemaphore
// opens the one of that name when it is already there.
func openPool(job string, fresh bool) (*jobPool, string) {
	name := "simple-gate-tokens-" + job
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, ""
	}
	h, _, _ := createSemaphore.Call(0, 0, 4096, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return nil, ""
	}
	return &jobPool{syscall.Handle(h)}, name
}

func (t *jobPool) give(n int) {
	if n > 0 {
		_, _, _ = releaseSemaphore.Call(uintptr(t.handle), uintptr(n), 0)
	}
}

// idle takes back up to n tokens no compiler is using, and says how many.
func (t *jobPool) idle(n int) (got int) {
	for got < n {
		if event, _ := syscall.WaitForSingleObject(t.handle, 0); event != 0 {
			break
		}
		got++
	}
	return got
}

func (t *jobPool) close() { _ = syscall.CloseHandle(t.handle) }
