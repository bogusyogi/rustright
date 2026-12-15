//go:build windows

package e2e_test

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ssot2NativeBShortPath is the 8.3 spelling of a folder that exists: what a Windows runner's temporary folder is
// often reached by (C:\Users\RUNNER~1\...), and the other spelling of one place that macOS's /var is on Apple hosts.
func ssot2NativeBShortPath(t *testing.T, dir string) string {
	t.Helper()
	long, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := syscall.GetShortPathName(long, nil, 0)
	if err != nil || n == 0 {
		t.Fatalf("no 8.3 spelling of %s: %v", dir, err)
	}
	buf := make([]uint16, n)
	if _, err := syscall.GetShortPathName(long, &buf[0], n); err != nil {
		t.Fatal(err)
	}
	return syscall.UTF16ToString(buf)
}

// L194 on Windows: the gate's home and the machine's cache are reached by their 8.3 short names, and a compile
// writes into a folder that is not made yet. The same accepted path, and the escaping ones, must be judged as they
// are by the long name: a path not made yet resolves through the folders above it, which Windows spells twice.
func TestL194APathBelowAShortNameNotMadeYetIsJudgedAsItIs(t *testing.T) {
	b := newBox(t)
	short := ssot2NativeBShortPath(t, b.tmp)
	if strings.EqualFold(short, b.tmp) {
		t.Fatalf("this volume has no 8.3 spelling of %s, so no second spelling of one place can be made here", b.tmp)
	}
	b.home = filepath.Join(short, "home")
	b.env["GATE_HOME"] = b.home
	b.pinFloor("pass")
	cache := filepath.Join(short, "cache")
	b.env["XDG_CACHE_HOME"], b.env["LOCALAPPDATA"] = cache, cache
	ssotNativeBInstall(t, b)
	doc := func(out string) string {
		return ssotNativeBRustdoc() + ` --crate-name small --edition 2021 --crate-type lib small.rs --out-dir ` + out
	}
	ssotNativeBConfig(b, stepCmd("pass"))
	b.commit("a first step, to learn the gate's target folder")
	b.startServices()
	code, first := ssotNativeBAttempt(t, b)
	target, _ := first["target"].(string)
	if code != 0 || first["status"] != "pass" || target == "" {
		t.Fatalf("the first job: %d %v", code, first)
	}

	// Accepted: documentation into a folder of the release profile's that does not exist yet, named by whichever spelling the gate gave.
	made := filepath.Join(target, "doc", "not", "made", "yet")
	ssotNativeBConfig(b, doc(`"`+made+`"`))
	b.commit("documentation into a folder not made yet")
	if code, ok := ssotNativeBAttempt(t, b); code != 0 || ok["status"] != "pass" || !exists(filepath.Join(made, "small", "index.html")) {
		t.Fatalf("a path not made yet below a short name: %d %v\n%s", code, ok["status"], ssotNativeBLastTail(ok))
	}
	// The same folder named by its other spelling is the same folder.
	other := filepath.Join(ssot2NativeBShortPath(t, target), "doc", "not", "made", "again")
	ssotNativeBConfig(b, doc(`"`+other+`"`))
	b.commit("documentation into a folder not made yet, by its short name")
	if code, ok := ssotNativeBAttempt(t, b); code != 0 || ok["status"] != "pass" || !exists(filepath.Join(other, "small", "index.html")) {
		t.Fatalf("a path not made yet named by the short name of its target: %d %v\n%s", code, ok["status"], ssotNativeBLastTail(ok))
	}

	// Escaping: up out of the target folder, and into another profile, each into a folder that is not made yet.
	for _, arm := range []struct{ name, out, said string }{
		{"up out of the target", filepath.Join(target, "doc", "..", "..", "escaped", "child"), "this documentation is written outside the gate's target and build folders"},
		{"another profile", filepath.Join(target, "debug", "not", "made"), "only the release profile is built, and this compile is in the 'debug' profile"},
	} {
		ssotNativeBConfig(b, doc(`"`+arm.out+`"`))
		b.commit("documentation " + arm.name)
		code, bad := ssotNativeBAttempt(t, b)
		if code != 1 || bad["status"] != "fail" || !strings.Contains(ssotNativeBLastTail(bad), "gate: refused: "+arm.said) {
			t.Fatalf("%s: %d %v\n%s", arm.name, code, bad["status"], ssotNativeBLastTail(bad))
		}
		if exists(filepath.Clean(arm.out)) {
			t.Fatalf("%s: written to %s", arm.name, arm.out)
		}
	}
}
