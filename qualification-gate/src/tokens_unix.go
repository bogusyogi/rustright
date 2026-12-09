//go:build !windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// tokenPool is the one pool of compile tokens every running job shares, in
// the form cargo and make already understand (a jobserver). Each compiler
// process takes a token while it works and puts it back. A job that needs
// one crate built takes one; the rest stay free for the other jobs.
type tokenPool struct {
	path string
	fd   int
	open bool
}

func newTokenPool() *tokenPool { return &tokenPool{path: p("state", "tokens")} }

// fresh makes the pool anew with n tokens. Called only when no job is
// running, so a token lost with a killed compiler never stays lost.
func (t *tokenPool) fresh(n int) string {
	if t.open {
		_ = syscall.Close(t.fd)
		t.open = false
	}
	_ = os.Remove(t.path)
	if err := syscall.Mkfifo(t.path, 0o600); err != nil {
		return ""
	}
	return t.hold(bytes.Repeat([]byte{'|'}, n))
}

// adopt keeps the pool that jobs already running are using, after a broker
// restart.
func (t *tokenPool) adopt() string {
	if !exists(t.path) {
		return ""
	}
	return t.hold(nil)
}

func (t *tokenPool) hold(tokens []byte) string {
	fd, err := syscall.Open(t.path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	if len(tokens) > 0 {
		if _, err := syscall.Write(fd, tokens); err != nil {
			_ = syscall.Close(fd)
			return ""
		}
	}
	t.fd, t.open = fd, true
	return "fifo:" + t.path
}

// giveToken puts one token back into the pool named in a jobserver flag.
func giveToken(flags string) {
	_, auth, _ := strings.Cut(flags, "--jobserver-auth=fifo:")
	pool, _, _ := strings.Cut(strings.TrimSpace(auth), " ")
	if fd, err := syscall.Open(pool, syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0); err == nil && pool != "" {
		_, _ = syscall.Write(fd, []byte{'|'})
		_ = syscall.Close(fd)
	}
}

// takeToken takes one token from the pool named in a jobserver flag and
// returns what puts it back. No pool named: nothing to take.
func takeToken(flags string) (func(), error) {
	_, auth, named := strings.Cut(flags, "--jobserver-auth=fifo:")
	if !named {
		return func() {}, nil
	}
	pool, _, _ := strings.Cut(strings.TrimSpace(auth), " ")
	fd, err := syscall.Open(pool, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	token := make([]byte, 1)
	for {
		n, err := syscall.Read(fd, token)
		if n == 1 {
			return func() { _, _ = syscall.Write(fd, token); _ = syscall.Close(fd) }, nil
		}
		if err != syscall.EINTR {
			_ = syscall.Close(fd)
			return nil, fmt.Errorf("the pool could not be read: %v", err)
		}
	}
}
