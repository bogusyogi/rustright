package main

import (
	"strings"
	"testing"
)

func TestRetainedCargoRejectsArtifactFromAfterTerminal(t *testing.T) {
	const artifact = `{"reason":"compiler-artifact","package_id":"fixture 0.1.0 (path)","manifest_path":"Cargo.toml","executable":"fixture-exe","target":{"name":"fixture","kind":["test"],"test":true},"profile":{"test":true}}` + "\n"
	const stderr = "    Finished release profile\n"

	t.Run("complete generation followed by human stderr", func(t *testing.T) {
		exes, _, err := readNoRunLog(writeLog(t, artifact+cargoFinishedFixture+stderr), t.TempDir())
		if err != nil || len(exes) != 1 || exes[0].Name != "fixture" {
			t.Fatalf("complete Cargo transcript refused or target lost: %v %v", exes, err)
		}
	})
	t.Run("a second incomplete generation must not extend the first", func(t *testing.T) {
		exes, _, err := readNoRunLog(writeLog(t, cargoFinishedFixture+artifact+stderr), t.TempDir())
		if err == nil || len(exes) != 0 || !strings.Contains(err.Error(), "build-finished") {
			t.Fatalf("artifact after producer terminal admitted: %v %v", exes, err)
		}
	})
}
