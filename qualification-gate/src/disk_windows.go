//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

var getDiskFree = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// diskFreeMB is the space free to this user on the disk that holds path, in MB.
func diskFreeMB(path string) (float64, bool) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free uint64
	if r, _, _ := getDiskFree.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&free)), 0, 0); r == 0 {
		return 0, false
	}
	return float64(free) / 1048576.0, true
}
