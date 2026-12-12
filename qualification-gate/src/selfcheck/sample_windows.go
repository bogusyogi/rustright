package main

import (
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	getSystemTimes   = kernel32.NewProc("GetSystemTimes")
	globalMemStatus  = kernel32.NewProc("GlobalMemoryStatusEx")
	getDiskFreeSpace = kernel32.NewProc("GetDiskFreeSpaceExW")
	snapshot         = kernel32.NewProc("CreateToolhelp32Snapshot")
	process32First   = kernel32.NewProc("Process32FirstW")
	process32Next    = kernel32.NewProc("Process32NextW")
	getProcessTimes  = kernel32.NewProc("GetProcessTimes")
)

// sample is the machine at one moment: CPU time counters, free memory and disk, and each process's CPU time, so
// two samples give what each process used between them (not since it started).
type sample struct {
	idle, kernel, user uint64
	freeMB, diskFreeMB float64
	procs              map[uint32]proc
}

type proc struct {
	name string
	cpu  uint64 // 100 ns units
}

func filetime(ft syscall.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func takeSample() sample {
	var s sample
	var idle, kernel, user syscall.Filetime
	getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	s.idle, s.kernel, s.user = filetime(idle), filetime(kernel), filetime(user)
	var mem struct {
		Length, MemoryLoad                                 uint32
		TotalPhys, AvailPhys, TotalPageFile, AvailPageFile uint64
		TotalVirtual, AvailVirtual, AvailExtendedVirtual   uint64
	}
	mem.Length = uint32(unsafe.Sizeof(mem))
	globalMemStatus.Call(uintptr(unsafe.Pointer(&mem)))
	s.freeMB = float64(mem.AvailPhys) / (1 << 20)
	var free uint64
	if dir, err := syscall.UTF16PtrFromString(`D:\`); err == nil {
		getDiskFreeSpace.Call(uintptr(unsafe.Pointer(dir)), uintptr(unsafe.Pointer(&free)), 0, 0)
	}
	s.diskFreeMB = float64(free) / (1 << 20)
	s.procs = map[uint32]proc{}
	h, _, _ := snapshot.Call(2, 0) // TH32CS_SNAPPROCESS
	if h == uintptr(syscall.InvalidHandle) {
		return s
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for ok, _, _ := process32First.Call(h, uintptr(unsafe.Pointer(&e))); ok != 0; ok, _, _ = process32Next.Call(h, uintptr(unsafe.Pointer(&e))) {
		ph, err := syscall.OpenProcess(0x1000, false, e.ProcessID) // PROCESS_QUERY_LIMITED_INFORMATION
		if err != nil {
			continue
		}
		var c, x, k, u syscall.Filetime
		if r, _, _ := getProcessTimes.Call(uintptr(ph), uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u))); r != 0 {
			s.procs[e.ProcessID] = proc{syscall.UTF16ToString(e.ExeFile[:]), filetime(k) + filetime(u)}
		}
		syscall.CloseHandle(ph)
	}
	return s
}

// cpuBusy is the share of all CPUs busy between two samples, in percent.
func (s sample) cpuBusy(before sample) float64 {
	total := (s.kernel - before.kernel) + (s.user - before.user) // kernel includes idle
	if total == 0 {
		return 0
	}
	return 100 * float64(total-(s.idle-before.idle)) / float64(total)
}

// describe is one sample line: CPU busy, free memory and disk, and the processes that used the most CPU since the
// last sample, as a share of one CPU.
func describe(before, now sample) string {
	type use struct {
		name string
		pct  float64
	}
	elapsed := float64(5 * 10_000_000) // five seconds in 100 ns units
	var uses []use
	for pid, p := range now.procs {
		if was, ok := before.procs[pid]; ok && was.name == p.name && p.cpu > was.cpu {
			uses = append(uses, use{p.name, 100 * float64(p.cpu-was.cpu) / elapsed})
		}
	}
	sort.Slice(uses, func(a, b int) bool { return uses[a].pct > uses[b].pct })
	var top []string
	for i := 0; i < min(6, len(uses)); i++ {
		top = append(top, fmt.Sprintf("%s %.0f%%", uses[i].name, uses[i].pct))
	}
	return fmt.Sprintf("cpu %3.0f%% free %6.0f MB disk %7.0f MB | %s", now.cpuBusy(before), now.freeMB, now.diskFreeMB, strings.Join(top, ", "))
}

// killTree ends a process and everything it started.
func killTree(pid int) {
	_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(pid)).Run()
}
