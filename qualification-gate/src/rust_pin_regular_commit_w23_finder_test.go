package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolchainPinRejectsSelectedSymlinkInsteadOfStagingItsTargetName(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("RUSTUP_HOME", t.TempDir())
	r := newRepo(t)
	const rootPin, desired = "1.99.0\n", "1.100.1\n"
	r.write("rust-toolchain", rootPin)
	r.write("crate/rust-toolchain", desired)
	r.write("crate/pinned-channel.txt", desired)
	r.write("link-pointer", "pinned-channel.txt")
	regular := r.commit()
	pointer := r.git("rev-parse", regular+":link-pointer")
	r.git("update-index", "--cacheinfo", "120000,"+pointer+",crate/rust-toolchain")
	r.git("commit", "-q", "-m", "same local pin via a source link")
	linked := r.git("rev-parse", "HEAD")

	c := &Config{repo: r.dir, sha: regular}
	where, pin, err := c.toolchainDir("crate")
	if err != nil || pin != "rust-toolchain\x00"+desired {
		t.Fatalf("nearest regular pin must be admitted unchanged: %q %q %v", where, pin, err)
	}
	if got, err := os.ReadFile(filepath.Join(where, "rust-toolchain")); err != nil || string(got) != desired {
		t.Fatalf("regular pin must stage committed bytes: %q %v", got, err)
	}
	c.sha = linked
	where, pin, err = c.toolchainDir("crate")
	if err == nil || !strings.Contains(err.Error(), "crate/rust-toolchain") || where != "" || pin != "" {
		t.Fatalf("linked pin must refuse without staging link bytes or falling back to root: %q %q %v", where, pin, err)
	}
}
