package main

import (
	"strings"
	"testing"
)

func TestRetainedCargoRejectsMalformedArtifactBeforeSuccessfulTerminal(t *testing.T) {
	for _, artifact := range []string{
		`{"reason":"compiler-artifact","executable":"unfinished"`,
		`{"reason":"compiler-artifact","profile":{"test":"true"},"executable":"bad"}`,
	} {
		log := writeLog(t, artifact+"\n"+cargoFinishedFixture)
		if exes, lib, err := readNoRunLog(log, t.TempDir()); err == nil || len(exes) != 0 || lib || !strings.Contains(err.Error(), "build-finished") {
			t.Errorf("malformed artifact accepted: exes=%v lib=%v err=%v", exes, lib, err)
		}
	}
}

func TestRetainedCargoKeepsValidDiagnosticsAroundArtifacts(t *testing.T) {
	const diagnostic = `{"reason":"compiler-message","message":{"rendered":"warning text\n\n"}}` + "\n"
	const artifact = `{"reason":"compiler-artifact","package_id":"fixture 0.1.0 (path)","manifest_path":"Cargo.toml","executable":"fixture-exe","target":{"name":"fixture","kind":["test"],"test":true},"profile":{"test":true}}` + "\n"
	log := writeLog(t, "human output\n"+diagnostic+artifact+cargoFinishedFixture)
	exes, _, err := readNoRunLog(log, t.TempDir())
	if err != nil || len(exes) != 1 || readText(log) != "human output\nwarning text\n\n" {
		t.Fatalf("valid transcript changed: exes=%v err=%v", exes, err)
	}
}
