//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// NOT YET RUN ON A REAL WINDOWS MACHINE.

var getMemory = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

type memoryStatus struct {
	Length, Load                                                                          uint32
	TotalPhys, AvailPhys, TotalPage, AvailPage, TotalVirtual, AvailVirtual, AvailExtended uint64
}

// memoryMB is (total, available) in MB.
func memoryMB() (float64, float64, bool) {
	var m memoryStatus
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := getMemory.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0, 0, false
	}
	return float64(m.TotalPhys) / 1048576.0, float64(m.AvailPhys) / 1048576.0, true
}
