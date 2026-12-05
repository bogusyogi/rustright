//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// NOT YET RUN on Windows. The same pool as tokens_unix.go, as a named
// semaphore, which is the form cargo reads on Windows.
type tokenPool struct {
	handle syscall.Handle
	count  int
}

var createSemaphore = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateSemaphoreW")

func newTokenPool() *tokenPool { return &tokenPool{} }

func (t *tokenPool) fresh(n int) string {
	if t.handle != 0 {
		_ = syscall.CloseHandle(t.handle)
		t.handle = 0
	}
	t.count++
	name := fmt.Sprintf("simple-gate-tokens-%d-%d", os.Getpid(), t.count)
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	most := n
	if most < 1 {
		most = 1
	}
	h, _, _ := createSemaphore.Call(0, uintptr(n), uintptr(most), uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return ""
	}
	t.handle = syscall.Handle(h)
	return name
}

// adopt: a restarted broker does not know the old pool's name. Jobs already
// running keep it; new jobs wait until none is running and a new pool is made.
func (t *tokenPool) adopt() string { return "" }
