package main

// The step list a commit holds without a gate.json (OD-03): native manifests and an optional .gate.toml, read by internal/discover, the one reader gate-standard uses
// too. One `git ls-tree` names the files and one `git cat-file --batch` reads the few that discovery asks for, so a 50-crate repository costs two git processes.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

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
	finish   func() error
	in       io.WriteCloser
	out      *bufio.Reader
	err      error
}

func (b *blobReader) start() {
	c := exec.Command(gitProgram(), "-C", b.repo, "cat-file", "--batch")
	c.Env = gitEnv(nil)
	if b.deadline != 0 {
		b.startBatch(c)
		return
	}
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

// A fetch or lock has one deadline for all its reads. Files connect the
// pipes directly to Git, so no copy goroutine can delay Wait. Keep the
// parent ends separate from Cmd.Wait and close them on every exit path.
func (b *blobReader) startBatch(c *exec.Cmd) {
	deadline := time.Now().Add(time.Duration((b.deadline - now()) * float64(time.Second)))
	input, requests, err := os.Pipe()
	if err != nil {
		b.err = err
		return
	}
	responses, output, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		_ = requests.Close()
		b.err = err
		return
	}
	b.in, b.out, b.cmd = requests, bufio.NewReader(responses), c
	c.Stdin, c.Stdout = input, output
	done := make(chan error, 1)
	go func() {
		code, ok := runQuery(c, deadline)
		_ = input.Close()
		_ = output.Close()
		var failed error
		if !ok || code != 0 {
			failed = fmt.Errorf("Git did not finish cat-file successfully")
		}
		// A successful batch lasts until we close its input. If it
		// exits sooner, a writer inherited by a helper must not keep a
		// pending read alive after the supervisor has stopped watching.
		_ = responses.Close()
		_ = requests.Close()
		done <- failed
	}()
	b.finish = func() error {
		_ = requests.Close()
		// A rejected frame can leave Git blocked writing a large body.
		// Drop the read end before waiting for it to finish.
		_ = responses.Close()
		return <-done
	}
}

func (b *blobReader) read(rel string) string {
	id := b.blobs[rel]
	if text, ok := blobTexts.Load(id); ok {
		return text.(string)
	}
	if id == "" || b.err != nil {
		return ""
	}
	if b.deadline != 0 && now() >= b.deadline {
		b.err = fmt.Errorf("Git deadline reached")
		return ""
	}
	if b.cmd == nil {
		b.start()
		if b.err != nil {
			return ""
		}
	}
	if _, b.err = io.WriteString(b.in, id+"\n"); b.err != nil {
		return ""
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
	if b.finish != nil {
		if err := b.finish(); b.err == nil {
			b.err = err
		}
		b.finish, b.cmd = nil, nil
		return
	}
	if b.cmd != nil {
		_ = b.in.Close()
		_ = b.cmd.Wait()
	}
}

// discoverPlan is the step list internal/discover makes from a commit's files, as JSON, and what it came from.
func discoverPlan(repo string, files map[string]bool, blobs map[string]string, budget ...float64) (plan, source string, found bool, err error) {
	_, _, rsCache := loadRSCache(true)
	reader := &blobReader{repo: repo, blobs: blobs, deadline: deadlineOf(budget)}
	plan, source, found, err = discover.Discover(files, func(rel string) string {
		if s, ok := rsCache.Blobs[blobs[rel]]; ok && cacheableRS(rel) {
			return s.Stub
		}
		return reader.read(rel)
	})
	reader.close()
	if err == nil && reader.err != nil {
		err = fmt.Errorf("could not read the commit's files: %v", reader.err)
	}
	return plan, source, found, err
}
