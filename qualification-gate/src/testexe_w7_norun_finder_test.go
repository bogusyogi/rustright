package main

import (
	"path/filepath"
	"testing"
)

func TestStageThreeDoesNotDelegateRecognizedNoRunToCargo(t *testing.T) {
	dir := t.TempDir()
	const consumer = "cargo test --release --no-run"
	code, _, _, handled := runTestExes(consumer, dir, dir, Env{}, filepath.Join(dir, "stage3.log"), 30)
	if !handled || code == 0 {
		t.Errorf("Stage 3 must refuse %q without falling back to Cargo: handled=%t exit=%d", consumer, handled, code)
	}
}
