//go:build windows

package e2e_test

import (
	"os/exec"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The windows the desktop shows, read with EnumWindows: the visible ones and their window class.
var (
	ssot2NativeAUser32   = syscall.NewLazyDLL("user32.dll")
	ssot2NativeAEnum     = ssot2NativeAUser32.NewProc("EnumWindows")
	ssot2NativeAVisible  = ssot2NativeAUser32.NewProc("IsWindowVisible")
	ssot2NativeAClassOf  = ssot2NativeAUser32.NewProc("GetClassNameW")
	ssot2NativeAEnumMu   sync.Mutex
	ssot2NativeAEnumInto map[uintptr]string
	ssot2NativeAEnumFunc = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if shown, _, _ := ssot2NativeAVisible.Call(hwnd); shown != 0 {
			buf := make([]uint16, 256)
			n, _, _ := ssot2NativeAClassOf.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			ssot2NativeAEnumInto[hwnd] = syscall.UTF16ToString(buf[:n])
		}
		return 1
	})
)

func ssot2NativeAVisibleWindows() map[uintptr]string {
	ssot2NativeAEnumMu.Lock()
	defer ssot2NativeAEnumMu.Unlock()
	ssot2NativeAEnumInto = map[uintptr]string{}
	_, _, _ = ssot2NativeAEnum.Call(ssot2NativeAEnumFunc, 0)
	return ssot2NativeAEnumInto
}

func ssot2NativeAIsConsole(class string) bool {
	return class == "ConsoleWindowClass" || class == "CASCADIA_HOSTING_WINDOW_CLASS"
}

// ssot2NativeAWatch polls the desktop until stop is closed and returns every console window that was not there
// before it began (by window handle and class).
func ssot2NativeAWatch(stop <-chan struct{}) <-chan []string {
	before := ssot2NativeAVisibleWindows()
	out := make(chan []string, 1)
	go func() {
		seen := map[string]bool{}
		scan := func() {
			for hwnd, class := range ssot2NativeAVisibleWindows() {
				if _, old := before[hwnd]; !old && ssot2NativeAIsConsole(class) {
					seen[class+"@"+strconv.FormatUint(uint64(hwnd), 10)] = true
				}
			}
		}
		for {
			select {
			case <-stop:
				scan()
				var list []string
				for k := range seen {
					list = append(list, k)
				}
				sort.Strings(list)
				out <- list
				return
			case <-time.After(5 * time.Millisecond):
				scan()
			}
		}
	}()
	return out
}

// L85: no visible console window opens on the desktop while the gate runs a workspace whose steps start child
// programs (git, a toolchain, cmd). The control proves the watcher sees a console window on this desktop when one is
// opened (a program started without the gate's no-window flags); the gate's own run is then watched for the same.
func TestL85NoConsoleWindowOpensWhileTheGateRunsStepsThatStartChildPrograms(t *testing.T) {
	// good control: the watcher sees a console window that a visible program opens
	stop := make(chan struct{})
	seen := ssot2NativeAWatch(stop)
	visible := exec.Command("cmd.exe", "/d", "/c", "ping -n 4 127.0.0.1 >nul")
	visible.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x10} // CREATE_NEW_CONSOLE: the window the gate must never open
	if err := visible.Run(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	if windows := <-seen; len(windows) == 0 {
		t.Fatal("this desktop showed no console window for a visible console program: the machine has no interactive desktop, so a gate run here could not be watched")
	}
	// the gate's run, watched from before its services start until its job has ended
	b := newBox(t)
	b.write("src.txt", "ok\n")
	child := func(label string, args ...string) map[string]any {
		return map[string]any{"cmd": stepCmd(append([]string{"run"}, args...)...)}
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("run", "git", "--version")}},
		"workspaces": []any{map[string]any{"id": "w", "dir": ".", "reads": []string{"src.txt"},
			"b":     []any{child("git", "git", "--version"), child("go", "go", "version"), child("cmd", "cmd.exe", "/d", "/c", "ver")},
			"tests": []any{child("cmd", "cmd.exe", "/d", "/c", "echo", "tested")}}},
	})
	b.commit("steps that start children")
	stop = make(chan struct{})
	seen = ssot2NativeAWatch(stop)
	b.startServices()
	_, reply := b.runJSON("build")
	if reply["status"] != "queued" {
		close(stop)
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	close(stop)
	opened := <-seen
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the run: %d %v", code, results)
	}
	if len(opened) != 0 {
		t.Fatalf("console windows opened while the gate ran: %v", opened)
	}
}
