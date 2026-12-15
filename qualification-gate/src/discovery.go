package main

// The step list a commit holds without a gate.json (OD-03): native manifests and an optional .gate.toml, read by
// internal/discover, the one reader gate-standard uses too. One `git ls-tree` names the files and one
// `git cat-file --batch` reads the few that discovery asks for, so a 50-crate repository costs two git processes.

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"gate/internal/discover"
)

// commitFiles is the commit's files (their paths from its root) and the blob each one is.
func commitFiles(repo, sha string) (files map[string]bool, blobs map[string]string, err error) {
	listing, err := gitRun(repo, nil, "", "ls-tree", "-r", "-z", "--full-tree", sha)
	if err != nil {
		return nil, nil, err
	}
	files, blobs = map[string]bool{}, map[string]string{}
	for _, item := range strings.Split(listing, "\x00") {
		meta, name, ok := strings.Cut(item, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 && (f[0] == "100644" || f[0] == "100755") {
			files[name], blobs[name] = true, f[2]
		}
	}
	return files, blobs, nil
}

// blobReader answers file reads through one lazily started `git cat-file --batch`, and remembers the answers.
type blobReader struct {
	repo  string
	blobs map[string]string
	cache map[string]string
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	err   error
}

func (b *blobReader) start() {
	c := exec.Command("git", "-C", b.repo, "cat-file", "--batch")
	c.Env = gitEnv(nil)
	quiet(c)
	if b.in, b.err = c.StdinPipe(); b.err != nil {
		return
	}
	stdout, err := c.StdoutPipe()
	if b.err = err; err != nil {
		_ = b.in.Close()
		b.in = nil
		return
	}
	if b.err = c.Start(); b.err == nil {
		b.cmd, b.out = c, bufio.NewReader(stdout)
	} else {
		_ = b.in.Close()
		b.in = nil
	}
}

func (b *blobReader) read(rel string) string {
	if text, ok := b.cache[rel]; ok {
		return text
	}
	id := b.blobs[rel]
	if id == "" || b.err != nil {
		return ""
	}
	if b.cmd == nil {
		if b.start(); b.err != nil {
			return ""
		}
	}
	if _, b.err = io.WriteString(b.in, id+"\n"); b.err != nil {
		return ""
	}
	header, err := b.out.ReadString('\n')
	fields := strings.Fields(header)
	size := -1
	if err == nil && len(fields) == 3 {
		size, err = strconv.Atoi(fields[2])
	}
	if err != nil || size < 0 {
		b.err = fmt.Errorf("git cat-file answered %q for %s (%v)", strings.TrimSpace(header), rel, err)
		return ""
	}
	body := make([]byte, size+1) // the blob, and the newline that ends it
	if _, b.err = io.ReadFull(b.out, body); b.err != nil {
		return ""
	}
	b.cache[rel] = string(body[:size])
	return b.cache[rel]
}

func (b *blobReader) close() {
	if b.cmd != nil {
		_ = b.in.Close()
		_ = b.cmd.Wait()
	}
}

// discoverPlan is the step list internal/discover makes from a commit's files, as JSON, and what it came from.
func discoverPlan(repo string, files map[string]bool, blobs map[string]string) (plan, source string, found bool, err error) {
	reader := &blobReader{repo: repo, blobs: blobs, cache: map[string]string{}}
	defer reader.close()
	plan, source, found, err = discover.Discover(files, reader.read)
	if err == nil && reader.err != nil {
		err = fmt.Errorf("could not read the commit's files: %v", reader.err)
	}
	return plan, source, found, err
}
