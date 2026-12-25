//go:build windows

package e2e_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// freeze stops a process where it is: it answers nothing, and holds what it holds.
func freeze(pid int) error {
	const suspendResume = 0x0800
	process, err := syscall.OpenProcess(suspendResume, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(process)
	if status, _, _ := syscall.NewLazyDLL("ntdll.dll").NewProc("NtSuspendProcess").Call(uintptr(process)); status != 0 {
		return fmt.Errorf("NtSuspendProcess: %#x", status)
	}
	return nil
}

func killGroup(int) error { return errors.New("Windows has no process groups to kill") }

// holdLane takes the machine's one compile line, as another project's build would: a file opened for nobody else, as the gate's own lock is.
func holdLane(t *testing.T, b *envBox) (release func()) {
	t.Helper()
	path := b.sharedDir("compile-lane.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	var lane *os.File
	until(t, "the compile line is free", func() bool {
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			lane = os.NewFile(uintptr(h), path)
		}
		return err == nil
	})
	return func() { _ = lane.Close() }
}

// The real refusal behind letGo: a file that is open for nobody else, closed only after Windows has refused one delete of it.
func TestAFileWindowsHoldsIsRemovedOnceItIsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hold")
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, nil, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := removeShared(path, 0, os.Remove); !errors.Is(err, syscall.Errno(32)) {
		t.Errorf("a held file: %v, want a sharing violation", err)
	}
	tries := 0
	err = removeShared(path, time.Minute, func(path string) error {
		err := os.Remove(path)
		if tries++; tries == 1 {
			_ = syscall.CloseHandle(file)
		}
		return err
	})
	if _, there := os.Stat(path); err != nil || tries < 2 || !os.IsNotExist(there) {
		t.Errorf("%d tries, %v, and then %v", tries, err, there)
	}
}
