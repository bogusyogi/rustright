//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A probe's timeout owns its descendants too. A child that inherits stdout can
// otherwise keep Wait blocked and perform effects after the timeout.
func TestCaptureTimeoutEndsDescendants(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child-ran")
	start := time.Now()
	_, _, ok := capture(shellCommand("(sleep 1; printf escaped > "+"'"+marker+"'"+") & wait"), 100*time.Millisecond)
	if ok || time.Since(start) > 800*time.Millisecond {
		t.Errorf("probe did not time out promptly: ok=%v elapsed=%v", ok, time.Since(start))
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("probe descendant survived timeout: %v", err)
	}
}

// Input names are literal repository paths, including names Git otherwise
// interprets as pathspec magic.
func TestInputPathspecIsLiteral(t *testing.T) {
	r := newRepo(t)
	name := ":(exclude)critical"
	r.write(name, "first")
	sha := r.commit()
	for _, read := range []func(string, string, []string) ([][2]string, error){objectIDs, lsFiles} {
		got, err := read(r.dir, sha, []string{name})
		if err != nil || len(got) != 1 || got[0][0] != name || got[0][1] == "absent" {
			t.Fatalf("literal input %q: %v, %v", name, got, err)
		}
	}
}

// An extra writer has the same effect on EOF as an inherited descriptor
// held by a descendant. Keep one open after the successful Git process
// exits. The reader must still wake up even though pipe EOF never arrives.
func TestDiscoveryBatchDoesNotWaitForAnInheritedWriter(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{"a": "a"})
	b := &blobReader{repo: repo, deadline: now() + 10}
	c := exec.Command(gitProgram(), "-C", repo, "cat-file", "--batch")
	c.Env = gitEnv(nil)
	b.startBatch(c)
	if b.err != nil {
		t.Fatal(b.err)
	}
	defer b.close()
	f := c.Stdout.(*os.File)
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	held := os.NewFile(uintptr(fd), "duplicate")
	defer held.Close()
	if _, err := io.WriteString(b.in, "HEAD:a\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.out.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if line, err := b.out.ReadString('\n'); err != nil || line != "a\n" {
		t.Fatalf("real Git response %q, %v", line, err)
	}
	if err := b.in.Close(); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := b.out.ReadByte(); read <- err }()
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("unexpected output after the last response")
		}
	case <-time.After(time.Until(time.Unix(0, int64(b.deadline*1e9)))):
		held.Close()
		<-read
		t.Fatal("successful Git exit left the reader waiting for a duplicate writer")
	}
	b.close()
	if b.err != nil || c.ProcessState == nil || !c.ProcessState.Success() {
		t.Fatalf("Git did not exit cleanly: %v, %v", b.err, c.ProcessState)
	}
}
