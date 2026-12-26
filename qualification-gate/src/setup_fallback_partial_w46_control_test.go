package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifiedSetupFallbackDoesNotReusePartiallyPresentFiles(t *testing.T) {
	dir := t.TempDir()
	names := []string{"kept", "vanished"}
	for _, name := range names {
		if err := writeBytes(filepath.Join(dir, name), []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	proof := setupOutputs(dir, names)
	mark := M{"key": "fixture", "produced": []any{names[0], names[1]}, "made": proof, "outputs": proof}
	for _, declaration := range [][]string{nil, names} {
		if !markValid(mark, "fixture", dir, declaration) {
			t.Fatalf("complete live setup must verify, declared=%v", declaration)
		}
	}
	if err := os.Remove(filepath.Join(dir, "vanished")); err != nil {
		t.Fatal(err)
	}
	if got := setupOutputs(dir, names); len(got) != 1 || got["kept"] != proof["kept"] {
		t.Fatalf("fixture must contain one retained member and no other defect: %v", got)
	}
	for _, declaration := range [][]string{nil, names} {
		if markValid(mark, "fixture", dir, declaration) {
			t.Fatalf("partial setup evidence must not hit, declared=%v", declaration)
		}
	}
}
