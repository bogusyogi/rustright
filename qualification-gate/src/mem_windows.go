//go:build windows

package main

import (
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var getMemory = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

var getSystemTimes = syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemTimes")

var (
	cpuMu               sync.Mutex
	prevIdle, prevTotal uint64
	hasPrev             bool
)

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

// systemTimes returns cumulative (idle, total) CPU time in 100ns units.
// On Windows the kernel time already includes idle time, so total = kernel+user.
func systemTimes() (idle, total uint64, ok bool) {
	var idleFT, kernelFT, userFT syscall.Filetime
	r, _, _ := getSystemTimes.Call(
		uintptr(unsafe.Pointer(&idleFT)),
		uintptr(unsafe.Pointer(&kernelFT)),
		uintptr(unsafe.Pointer(&userFT)),
	)
	if r == 0 {
		return 0, 0, false
	}
	ft := func(f syscall.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return ft(idleFT), ft(kernelFT) + ft(userFT), true
}

// cpuLoad returns CPU utilization in percent (0..100) over the interval since
// the previous call. The first call samples twice, 50ms apart, so it is real too.
func cpuLoad() (float64, bool) {
	cpuMu.Lock()
	defer cpuMu.Unlock()
	idle, total, ok := systemTimes()
	if !ok {
		return 0, false
	}
	baseIdle, baseTotal := prevIdle, prevTotal
	if !hasPrev {
		baseIdle, baseTotal = idle, total
		time.Sleep(50 * time.Millisecond)
		idle, total, ok = systemTimes()
		if !ok {
			return 0, false
		}
	}
	prevIdle, prevTotal, hasPrev = idle, total, true
	dIdle, dTotal := idle-baseIdle, total-baseTotal
	if dTotal == 0 {
		return 0, false
	}
	return 100.0 * float64(dTotal-dIdle) / float64(dTotal), true
}
