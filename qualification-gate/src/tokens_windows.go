//go:build windows

package main

import (
	"sync/atomic"
	"syscall"
	"unsafe"
)

// The same pool as tokens_unix.go, as a named semaphore, which is the form
// cargo reads on Windows. The name is the job's, so a broker that starts
// again finds the pools of the jobs still running.
type jobPool struct {
	handle syscall.Handle
	gone   atomic.Bool
}

var (
	createSemaphore  = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateSemaphoreW")
	releaseSemaphore = syscall.NewLazyDLL("kernel32.dll").NewProc("ReleaseSemaphore")
)

// openPool opens a job's pool: CreateSemaphore opens the one of that name when it is there.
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
	return &jobPool{handle: syscall.Handle(h)}, name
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

func (t *jobPool) close() {
	t.gone.Store(true)
	_ = syscall.CloseHandle(t.handle)
}

// claim keeps the next token to come back, however busy the job, and names the
// job on got. It waits on a handle of its own, until the job has ended.
func (t *jobPool) claim(id string, got chan<- string) {
	if own, _ := openPool(id, false); own != nil {
		go func() {
			defer own.close()
			for !t.gone.Load() {
				if event, _ := syscall.WaitForSingleObject(own.handle, 500); event == 0 {
					got <- id
					return
				}
			}
		}()
	}
}
