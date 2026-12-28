package main

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

type syntheticBatchInput struct{ io.Writer }

func (syntheticBatchInput) Close() error { return nil }

// Only an inert, in-memory reply: no call starts or kills Git, and no actual
// checkout or shared cache is used. The protocol's output order is checked at
// the point where read commits evidence to this process's immutable memo.
func TestDiscoveryBatchDoesNotMemoizeMismatchedRecords(t *testing.T) {
	for _, tc := range []struct {
		name, typ, body, ending, size string
		other                         bool
	}{
		{name: "wrong id", typ: "blob", body: "hello", ending: "\n", size: "5", other: true},
		{name: "wrong type", typ: "tree", body: "hello", ending: "\n", size: "5"},
		{name: "wrong terminator", typ: "blob", body: "hello", ending: "!", size: "5"},
		{name: "missing delimiter", typ: "blob", body: "hello", size: "5"},
		{name: "mid-body EOF", typ: "blob", body: "hel", size: "5"},
		{name: "extreme length with short body", typ: "blob", body: "hel", size: strconv.Itoa(int(^uint(0) >> 1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := sha256Hex([]byte(t.Name()))
			t.Cleanup(func() { blobTexts.Delete(id) })
			answer := id
			if tc.other {
				answer = sha256Hex([]byte("separate inert record"))
			}
			var requests strings.Builder
			reader := &blobReader{
				blobs: map[string]string{"fixture": id},
				cmd:   &exec.Cmd{}, in: syntheticBatchInput{&requests},
				out: bufio.NewReader(strings.NewReader(fmt.Sprintf("%s %s %s\n%s%s", answer, tc.typ, tc.size, tc.body, tc.ending))),
			}
			got := reader.read("fixture")
			_, stored := blobTexts.Load(id)
			if requests.String() != id+"\n" || got != "" || reader.err == nil || stored {
				t.Fatalf("malformed batch result must be read, rejected and never memoized: request=%q result=%q error=%v stored=%v", requests.String(), got, reader.err, stored)
			}
		})
	}
}

func TestDiscoveryBatchMemoizesCompleteRecordForRequestedBlob(t *testing.T) {
	for _, digits := range []int{40, 64} {
		t.Run(strconv.Itoa(digits), func(t *testing.T) {
			id := sha256Hex([]byte(t.Name()))[:digits]
			t.Cleanup(func() { blobTexts.Delete(id) })
			var requests strings.Builder
			reader := &blobReader{
				blobs: map[string]string{"fixture": id},
				cmd:   &exec.Cmd{}, in: syntheticBatchInput{&requests},
				out: bufio.NewReader(strings.NewReader(id + " blob 5\nhello\n")),
			}
			got, warm := reader.read("fixture"), reader.read("fixture")
			if requests.String() != id+"\n" || got != "hello" || warm != got || reader.err != nil {
				t.Fatalf("complete blob must return and be cached after one read: request=%q got=%q warm=%q error=%v", requests.String(), got, warm, reader.err)
			}
		})
	}
}

type observedBatchReads struct {
	src     io.Reader
	largest int
}

func (r *observedBatchReads) Read(dst []byte) (int, error) {
	r.largest = max(r.largest, len(dst))
	return r.src.Read(dst)
}

func TestDiscoveryBatchUsesOnlyArrivingBodyBytes(t *testing.T) {
	const claimed = 1 << 20
	id := sha256Hex([]byte(t.Name()))
	t.Cleanup(func() { blobTexts.Delete(id) })
	var requests strings.Builder
	short := &observedBatchReads{src: strings.NewReader(fmt.Sprintf("%s blob %d\nhel", id, claimed))}
	buffer := bufio.NewReader(short)
	reader := &blobReader{
		blobs: map[string]string{"fixture": id},
		cmd:   &exec.Cmd{}, in: syntheticBatchInput{&requests}, out: buffer,
	}
	got := reader.read("fixture")
	_, stored := blobTexts.Load(id)
	if requests.String() != id+"\n" || got != "" || reader.err == nil || stored || short.largest != buffer.Size() {
		t.Fatalf("short blob must fail without a declared-size buffer read: requested=%q got=%q error=%v stored=%v largest read=%d ordinary buffer=%d",
			requests.String(), got, reader.err, stored, short.largest, buffer.Size())
	}
}

func TestDiscoveryBatchPreservesTheFollowingFrameAfterAnEmptyBlob(t *testing.T) {
	for _, digits := range []int{40, 64} {
		t.Run(strconv.Itoa(digits), func(t *testing.T) {
			empty, filled := sha256Hex([]byte(t.Name() + "/empty"))[:digits], sha256Hex([]byte(t.Name() + "/filled"))[:digits]
			t.Cleanup(func() { blobTexts.Delete(empty); blobTexts.Delete(filled) })
			second, sentinel := filled+" blob 5\nbytes\n", "following input"
			input := bufio.NewReader(strings.NewReader(empty + " blob 0\n\n" + second + sentinel))
			var requests strings.Builder
			reader := &blobReader{
				blobs: map[string]string{"empty": empty, "filled": filled},
				cmd:   &exec.Cmd{}, in: syntheticBatchInput{&requests}, out: input,
			}
			if got := reader.read("empty"); got != "" || reader.err != nil {
				t.Fatalf("zero-byte frame should be a valid empty blob: got=%q error=%v", got, reader.err)
			}
			if cached, found := blobTexts.Load(empty); !found || cached != "" || requests.String() != empty+"\n" {
				t.Fatalf("empty blob must be stored as valid evidence, with one request: cached=%v found=%v requests=%q", cached, found, requests.String())
			}
			next, err := input.Peek(len(second))
			if err != nil || string(next) != second {
				t.Fatalf("reading the empty frame must preserve the whole next frame: next=%q error=%v", next, err)
			}
			if got := reader.read("filled"); got != "bytes" || reader.err != nil {
				t.Fatalf("second frame should decode with exact length: got=%q error=%v", got, reader.err)
			}
			rest, err := io.ReadAll(input)
			if err != nil || string(rest) != sentinel || requests.String() != empty+"\n"+filled+"\n" {
				t.Fatalf("second frame must not consume following input: rest=%q requests=%q error=%v", rest, requests.String(), err)
			}
			if reader.read("empty") != "" || reader.read("filled") != "bytes" || requests.String() != empty+"\n"+filled+"\n" {
				t.Fatalf("warm reads must not make a third request: %q", requests.String())
			}
		})
	}
}

// Real Git can still have a full pipe of data after discovery rejects a
// header. Closing the reader must release the writer without burning the
// rest of the lock or fetch deadline.
func TestDiscoveryBatchRejectsAnUnreadBody(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{"large": strings.Repeat("x", 4<<20)})
	id, err := gitLine(repo, "rev-parse", "HEAD:large")
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimSpace(id)
	blobTexts.Delete(id)
	b := &blobReader{repo: repo, deadline: now() + 10, blobs: map[string]string{"large": id}}
	// Omit the size and type from the header without changing the body.
	c := exec.Command(gitProgram(), "-C", repo, "cat-file", "--batch=%(objectname)")
	c.Env = gitEnv(nil)
	b.startBatch(c)
	if b.err != nil {
		t.Fatal(b.err)
	}
	text := b.read("large")
	b.close()
	if text != "" || b.err == nil || !strings.Contains(b.err.Error(), id) {
		t.Fatalf("wanted malformed header from Git, got %d bytes, %v", len(text), b.err)
	}
	if c.ProcessState == nil || now() >= b.deadline {
		t.Fatalf("unread body kept the writer open until its deadline: %v", c.ProcessState)
	}
	if _, ok := blobTexts.Load(id); ok {
		t.Fatal("malformed reply was cached")
	}
}
