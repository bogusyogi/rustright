package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRetainedCargoDiagnosticBytesPreserveBlankLines(t *testing.T) {
	var input, want strings.Builder
	for _, test := range []struct{ rendered, log string }{
		{"", "\n"},
		{"no newline", "no newline\n"},
		{"one newline\n", "one newline\n"},
		{"blank line follows\n\n", "blank line follows\n\n"},
		{"Windows\r\n", "Windows\r\n"},
	} {
		var m cargoMessage
		m.Reason, m.Message.Rendered = "compiler-message", test.rendered
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		input.Write(b)
		input.WriteByte('\n')
		want.WriteString(test.log)
	}
	log := writeLog(t, input.String()+cargoFinishedFixture)
	if exes, lib, err := readNoRunLog(log, t.TempDir()); err != nil || len(exes) != 0 || lib {
		t.Fatalf("diagnostic record extraction: %v, %t, %v", exes, lib, err)
	}
	if got := readText(log); got != want.String() {
		t.Errorf("diagnostic bytes changed:\ngot  %q\nwant %q", got, want.String())
	}
}
