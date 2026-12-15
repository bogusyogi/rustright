package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var setFileInformation = syscall.NewLazyDLL("kernel32.dll").NewProc("SetFileInformationByHandle")

// Windows Go file reads normally deny delete access. A reader of a state
// snapshot must let a concurrent writer rename the file it is reading.
func openStateFile(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// replaceFile: MoveFileEx is refused while a reader has the file open, even one sharing deletion (L214); a POSIX rename
// is not, and the reader keeps what it opened. Where it is not offered (before Windows 10 1709) it is MoveFileEx.
func replaceFile(from, to string) error {
	abs, err := filepath.Abs(to)
	src, err2 := syscall.UTF16PtrFromString(from)
	if err != nil || err2 != nil || strings.HasPrefix(abs, `\\`) {
		return os.Rename(from, to)
	}
	name, _ := syscall.UTF16FromString(`\\?\` + abs)
	const deleteAccess, renameInfoEx, replaceIfExists, posix = 0x10000, 22, 1, 2
	share := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE)
	h, err := syscall.CreateFile(src, deleteAccess|syscall.SYNCHRONIZE, share, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return os.Rename(from, to)
	}
	defer syscall.CloseHandle(h)
	word := unsafe.Sizeof(uintptr(0)) // FILE_RENAME_INFO: Flags, RootDirectory, FileNameLength in bytes, FileName
	size := 2*word + 4 + uintptr(2*len(name))
	info := unsafe.Pointer(&make([]uint64, (size+7)/8)[0])
	*(*uint32)(info) = replaceIfExists | posix
	*(*uint32)(unsafe.Add(info, 2*word)) = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice((*uint16)(unsafe.Add(info, 2*word+4)), len(name)), name)
	if ok, _, _ := setFileInformation.Call(uintptr(h), renameInfoEx, uintptr(info), size); ok == 0 {
		return os.Rename(from, to)
	}
	return nil
}
