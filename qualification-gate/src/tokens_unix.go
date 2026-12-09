//go:build !windows

package main

import (
	"bytes"
	"os"
	"syscall"
)

// jobPool is one running job's compile tokens, in the form cargo and make
// already understand (a jobserver). Cargo runs one compiler without asking;
// each token lets it run one more. Only the broker puts tokens in and takes
// unused ones out, and it counts what each job holds.
type jobPool struct {
	fd   int
	path string
}

// openPool opens a job's pool, making it empty first when the job is new.
// It answers the pool and what cargo is told (--jobserver-auth).
func openPool(job string, fresh bool) (*jobPool, string) {
	path := p("state", "tokens-"+job)
	if fresh {
		_ = os.Remove(path)
		if syscall.Mkfifo(path, 0o600) != nil {
			return nil, ""
		}
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ""
	}
	return &jobPool{fd, path}, "fifo:" + path
}

func (t *jobPool) give(n int) { _, _ = syscall.Write(t.fd, bytes.Repeat([]byte{'|'}, n)) }

// idle takes back up to n tokens no compiler is using, and says how many.
func (t *jobPool) idle(n int) int {
	if n <= 0 {
		return 0
	}
	got, _ := syscall.Read(t.fd, make([]byte, n))
	return max(got, 0)
}

func (t *jobPool) close() {
	_ = syscall.Close(t.fd)
	_ = os.Remove(t.path)
}
