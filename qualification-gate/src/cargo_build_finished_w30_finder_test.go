package main

import (
	"strings"
	"testing"
)

func TestRetainedCargoCaptureRequiresSuccessfulBuildTerminal(t *testing.T) {
	for _, fixture := range []struct {
		name, raw string
		ok        bool
	}{
		{"actual empty successful build", "{\"reason\":\"build-finished\",\"success\":true}\n    Finished release profile\n", true},
		{"human text is not Cargo JSON evidence", "    Finished release profile\n", false},
		{"truncated terminal is not success", "{\"reason\":\"build-finished\",\"success\":tr", false},
		{"explicit failed build is not success", "{\"reason\":\"build-finished\",\"success\":false}\n", false},
		{"another terminal is not one coherent transcript", "{\"reason\":\"build-finished\",\"success\":true}\n{\"reason\":\"build-finished\",\"success\":true}\n", false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			exes, lib, err := readNoRunLog(writeLog(t, fixture.raw), t.TempDir())
			if fixture.ok {
				if err != nil || len(exes) != 0 || lib {
					t.Fatalf("complete zero-target evidence refused: %v %v %v", exes, lib, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "build-finished") {
				t.Fatalf("invalid producer transcript was accepted as the empty retained set: %v %v %v", exes, lib, err)
			}
		})
	}
}
