package main

// The step list a commit holds without a gate.json (OD-03): native manifests and an optional .gate.toml, read by internal/discover, the one reader gate-standard uses
// too. One `git ls-tree` names the files and one `git cat-file --batch` reads the few that discovery asks for, so a 50-crate repository costs two git processes.

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"gate/internal/discover"
)

// commitFiles is the commit's files (their paths from its root) and the blob each one is.
func deadlineOf(budget []float64) float64 {
	if len(budget) > 0 {
		return budget[0]
	}
	return 0
}

func commitFiles(repo, sha string, budget ...float64) (files map[string]bool, blobs map[string]string, err error) {
	entries, err := commitEntries(repo, sha, budget...)
	if err != nil {
		return nil, nil, err
	}
	files, blobs = map[string]bool{}, map[string]string{}
	for name, entry := range entries {
		if entry[2] == "100644" || entry[2] == "100755" {
			files[name], blobs[name] = true, entry[1]
		}
	}
	return files, blobs, nil
}

// blobTexts is every blob this process has read, by its id.
var blobTexts sync.Map

// blobReader answers file reads through one lazily started `git cat-file --batch`, and remembers the answers.
type blobReader struct {
	repo     string
	deadline float64
	blobs    map[string]string
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *bufio.Reader
	err      error
}

func (b *blobReader) start() {
	c := exec.Command(gitProgram(), "-C", b.repo, "cat-file", "--batch")
	c.Env = gitEnv(nil)
	noConsole(c)
	if b.in, b.err = c.StdinPipe(); b.err != nil {
		return
	}
	stdout, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if b.err = err; err != nil {
		_ = b.in.Close()
		b.in = nil
		return
	}
	b.cmd, b.out = c, bufio.NewReader(stdout)
}

func (b *blobReader) read(rel string) string {
	id := b.blobs[rel]
	if text, ok := blobTexts.Load(id); ok {
		return text.(string)
	}
	if id == "" || b.err != nil {
		return ""
	}
	if b.deadline != 0 {
		// Let the bounded tool runner own the entire tree & pipes.
		var data string
		data, b.err = gitRunUntil(b.repo, nil, id+"\n", b.deadline, "cat-file", "--batch")
		if b.err != nil {
			return ""
		}
		b.out = bufio.NewReader(strings.NewReader(data))
	} else {
		if b.cmd == nil {
			if b.start(); b.err != nil {
				return ""
			}
		}
		if _, b.err = io.WriteString(b.in, id+"\n"); b.err != nil {
			return ""
		}
	}
	header, err := b.out.ReadString('\n')
	fields := strings.Fields(header)
	size := -1
	if err == nil && len(fields) == 3 && fields[0] == id && fields[1] == "blob" {
		size, err = strconv.Atoi(fields[2])
	}
	if err != nil || size+1 <= 0 { // the blob and its delimiter must fit, including on smaller word sizes
		b.err = fmt.Errorf("git cat-file answered %q for %s (%v)", strings.TrimSpace(header), rel, err)
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(b.out, int64(size)+1)) // allocate only as bytes arrive
	if err != nil || len(body) != size+1 || body[size] != '\n' {
		b.err = fmt.Errorf("git cat-file did not finish the blob record for %s (%v)", rel, err)
		return ""
	}
	blobTexts.Store(id, string(body[:size]))
	return string(body[:size])
}

func (b *blobReader) close() {
	if b.cmd != nil {
		_ = b.in.Close()
		_ = b.cmd.Wait()
	}
}

// discoverPlan is the step list internal/discover makes from a commit's files, as JSON, and what it came from.
func discoverPlan(repo string, files map[string]bool, blobs map[string]string, budget ...float64) (plan, source string, found bool, err error) {
	reader := &blobReader{repo: repo, blobs: blobs, deadline: deadlineOf(budget)}
	defer reader.close()
	plan, source, found, err = discover.Discover(files, reader.read)
	if err == nil && reader.err != nil {
		err = fmt.Errorf("could not read the commit's files: %v", reader.err)
	}
	return plan, source, found, err
}
