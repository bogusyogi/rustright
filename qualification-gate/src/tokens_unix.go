//go:build !windows

package main

import (
	"bytes"
	"os"
	"syscall"
)

// jobPool is one running job's compile tokens, in the form cargo and make already understand (a
// jobserver). Cargo runs one compiler without asking; each token lets it run one more. Only the
// broker puts tokens in and takes unused ones out, and it counts what each job holds.
type jobPool struct {
	fd   int
	path string
}

// openPool opens a job's pool, empty when the job is new, and answers what cargo is told.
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
	var st syscall.Stat_t // a pool that is not a FIFO is not adopted
	if err := syscall.Fstat(fd, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		_ = syscall.Close(fd)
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

// claim keeps the next token to come back, however busy the job, and names the job on got.
func (t *jobPool) claim(id string, got chan<- string) {
	go func() {
		fd, err := syscall.Open(t.path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		for err == nil {
			n, failed := syscall.Read(fd, make([]byte, 1))
			if failed == syscall.EINTR {
				continue
			}
			if _ = syscall.Close(fd); n == 1 {
				got <- id
			}
			return
		}
	}()
}
