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
	"sync/atomic"

	"gate/internal/discover"
)

// commitFiles is the commit's files (their paths from its root) and the blob each one is.
func commitFiles(repo, sha string) (files map[string]bool, blobs map[string]string, err error) {
	entries, err := commitEntries(repo, sha)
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
	repo  string
	blobs map[string]string
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	err   error
}

func (b *blobReader) start() {
	c := exec.Command(gitProgram(), "-C", b.repo, "cat-file", "--batch")
	c.Env = gitEnv(nil)
	quiet(c)
	noConsole(c)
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
	id := b.blobs[rel]
	if text, ok := blobTexts.Load(id); ok {
		return text.(string)
	}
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
	blobTexts.Store(id, string(body[:size]))
	return string(body[:size])
}

func (b *blobReader) close() {
	if b.cmd != nil {
		_ = b.in.Close()
		_ = b.cmd.Wait()
	}
}

// namingFiles asks Git once for the Rust files of these files that may name another one; nil when it did not answer.
func namingFiles(repo, sha string) func() map[string]bool {
	return func() map[string]bool {
		args := []string{"grep", "-lzF", "-e", "[[package]]"} // every lock has it, so Git ends well also when no source names a file
		for _, word := range discover.Naming {
			args = append(args, "-e", word)
		}
		said, err := git(repo, append(args, sha, "--", "*.rs", "*Cargo.lock")...)
		if err != nil {
			return nil
		}
		names := map[string]bool{}
		for _, name := range strings.Split(said, "\x00") {
			names[strings.TrimPrefix(name, sha+":")] = true
		}
		return names
	}
}

// planned counts the step lists made: one for each commit a command reads.
var planned atomic.Int64

type madePlan struct {
	text, source string
	found        bool
	err          error
}

var plans sync.Map // repository and commit: its plan, made once however many parts of a command ask

// discoverPlan is the step list internal/discover makes from a commit's files, as JSON, and what it came from.
func discoverPlan(repo, sha string, files map[string]bool, blobs map[string]string) (plan, source string, found bool, err error) {
	once, _ := plans.LoadOrStore(repo+"\x00"+sha, sync.OnceValue(func() (m madePlan) {
		planned.Add(1)
		reader := &blobReader{repo: repo, blobs: blobs}
		defer reader.close()
		m.text, m.source, m.found, m.err = discover.Discover(files, reader.read, namingFiles(repo, sha))
		if m.err == nil && reader.err != nil {
			m.err = fmt.Errorf("could not read the commit's files: %v", reader.err)
		}
		return m
	}))
	made := once.(func() madePlan)()
	if made.err != nil {
		plans.Delete(repo + "\x00" + sha) // Git may answer the next time
	}
	return made.text, made.source, made.found, made.err
}
