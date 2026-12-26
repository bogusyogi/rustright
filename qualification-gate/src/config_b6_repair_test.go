package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestP049 proves a toolchain whose marker stays after the toolchain is removed is installed again, not taken as installed.
// The marker counts only while the toolchain's own rustc is on the machine: the stand-in prints that folder as its sysroot.
func TestP049(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	home, bin, calls := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "calls")
	t.Setenv("RUSTUP_HOME", home)
	sysroot := filepath.Join(home, "toolchains", "1.100.1-test-host") // the folder rustup keeps the pinned channel in, for the host -vV names
	if err := os.MkdirAll(filepath.Join(sysroot, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysroot, "bin", "rustc"+exeSuffix), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeTool(t, bin, "rustc", "echo rustc $1 >> "+calls+"\necho rustc 1.100.1\necho host: test-host\n",
		"@echo rustc %1>> \""+calls+"\"\r\n@echo rustc 1.100.1\r\n@echo host: test-host\r\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := []string{"PATH=" + os.Getenv("PATH"), "RUSTUP_AUTO_INSTALL=0", "RUSTUP_HOME=" + home}
	where := t.TempDir()
	if err := os.WriteFile(filepath.Join(where, "rust-toolchain.toml"), []byte("[toolchain]\nchannel = \"1.100.1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installPinned(where, env, now()+30); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		got, _ := os.ReadFile(calls)
		return strings.Count(string(got), "\n")
	}
	before := count()
	if err := os.RemoveAll(filepath.Join(home, "toolchains")); err != nil { // what rustup uninstall removes
		t.Fatal(err)
	}
	if !exists(filepath.Join(where, ".installed")) {
		t.Fatal("setup: the marker was not written")
	}
	if err := installPinned(where, env, now()+30); err != nil {
		t.Fatal(err)
	}
	if after := count(); after <= before {
		t.Fatalf("a removed toolchain with its marker was taken as installed: the compiler ran %d times before and %d after", before, after)
	}
}

// TestP049OldMarker proves a marker written before the sysroot rule, with its toolchain still on the machine, is taken as installed:
// nothing is installed (no -vV run): a marker with no known sysroot counts as before.
func TestP049OldMarker(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	home, bin, calls := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "calls")
	t.Setenv("RUSTUP_HOME", home)
	sysroot := filepath.Join(home, "toolchains", "1.100.1-test-host") // the folder rustup keeps the pinned channel in, for the host -vV names
	if err := os.MkdirAll(filepath.Join(sysroot, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysroot, "bin", "rustc"+exeSuffix), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeTool(t, bin, "rustc", "echo rustc $1 >> "+calls+"\necho rustc 1.100.1\necho host: test-host\n",
		"@echo rustc %1>> \""+calls+"\"\r\n@echo rustc 1.100.1\r\n@echo host: test-host\r\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := []string{"PATH=" + os.Getenv("PATH"), "RUSTUP_AUTO_INSTALL=0", "RUSTUP_HOME=" + home}
	where := t.TempDir()
	if err := os.WriteFile(filepath.Join(where, "rust-toolchain.toml"), []byte("[toolchain]\nchannel = \"1.100.1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := rustupLocation(env)
	if err != nil {
		t.Fatal(err)
	}
	pin := digestOf([]string{readText(filepath.Join(where, "rust-toolchain")), readText(filepath.Join(where, "rust-toolchain.toml"))})
	if err := writeJSON(filepath.Join(where, ".installed"), M{"rustup_home": root, "pin": pin, "at": now()}); err != nil {
		t.Fatal(err)
	}
	if err := installPinned(where, env, now()+30); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(calls)
	if strings.Contains(string(got), "-vV") {
		t.Fatalf("a toolchain that is on the machine was installed again for an old marker: calls %q", got)
	}
}
