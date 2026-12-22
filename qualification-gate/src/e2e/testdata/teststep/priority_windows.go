package main

import "syscall"

func priority() int {
	self, _ := syscall.GetCurrentProcess()
	class, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetPriorityClass").Call(uintptr(self))
	return int(class)
}
