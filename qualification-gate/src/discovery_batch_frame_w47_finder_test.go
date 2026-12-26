package main

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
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
		name, typ, ending string
		other             bool
	}{
		{name: "wrong id", typ: "blob", ending: "\n", other: true},
		{name: "wrong type", typ: "tree", ending: "\n"},
		{name: "wrong terminator", typ: "blob", ending: "!"},
		{name: "partial body", typ: "blob", ending: ""},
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
				out: bufio.NewReader(strings.NewReader(fmt.Sprintf("%s %s 5\nhello%s", answer, tc.typ, tc.ending))),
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
	id := sha256Hex([]byte(t.Name()))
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
}
