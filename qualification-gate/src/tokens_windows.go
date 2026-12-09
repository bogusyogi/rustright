//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// The same pool as tokens_unix.go, as a named semaphore, which is the form
// cargo reads on Windows.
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
	h, _, _ := createSemaphore.Call(0, uintptr(n), uintptr(max(n, 1)), uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return ""
	}
	t.handle = syscall.Handle(h)
	return name
}

// adopt: a restarted broker does not know the old pool's name. Jobs already
// running keep it; new jobs wait until none is running and a new pool is made.
func (t *tokenPool) adopt() string { return "" }

var (
	openSemaphore    = syscall.NewLazyDLL("kernel32.dll").NewProc("OpenSemaphoreW")
	releaseSemaphore = syscall.NewLazyDLL("kernel32.dll").NewProc("ReleaseSemaphore")
)

// giveToken puts one token back into the pool named in a jobserver flag.
func giveToken(flags string) {
	_, name, _ := strings.Cut(flags, "--jobserver-auth=")
	pool, _, _ := strings.Cut(strings.TrimSpace(name), " ")
	if ptr, err := syscall.UTF16PtrFromString(pool); err == nil && pool != "" {
		if h, _, _ := openSemaphore.Call(0x00100002, 0, uintptr(unsafe.Pointer(ptr))); h != 0 {
			_, _, _ = releaseSemaphore.Call(h, 1, 0)
			_ = syscall.CloseHandle(syscall.Handle(h))
		}
	}
}

// takeToken takes one token from the pool named in a jobserver flag and
// returns what puts it back. No pool named: nothing to take.
func takeToken(flags string) (func(), error) {
	_, name, named := strings.Cut(flags, "--jobserver-auth=")
	if !named {
		return func() {}, nil
	}
	pool, _, _ := strings.Cut(strings.TrimSpace(name), " ")
	ptr, err := syscall.UTF16PtrFromString(pool)
	if err != nil {
		return nil, err
	}
	// SYNCHRONIZE | SEMAPHORE_MODIFY_STATE
	h, _, err := openSemaphore.Call(0x00100002, 0, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return nil, err
	}
	if got, _ := syscall.WaitForSingleObject(syscall.Handle(h), syscall.INFINITE); got != 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, fmt.Errorf("the pool could not be waited on")
	}
	return func() { _, _, _ = releaseSemaphore.Call(h, 1, 0); _ = syscall.CloseHandle(syscall.Handle(h)) }, nil
}
