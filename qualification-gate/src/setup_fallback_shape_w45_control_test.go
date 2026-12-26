package main

import (
	"path/filepath"
	"testing"
)

func TestSetupFallbackProofRequiresTheCompleteDecodedPathList(t *testing.T) {
	dir := t.TempDir()
	// Whitespace is an exact filename byte, not an empty path. Avoid the
	// Win32-specific normalization for ASCII trailing spaces.
	file := "\u2003"
	if err := writeBytes(filepath.Join(dir, file), []byte("original output")); err != nil {
		t.Fatal(err)
	}
	evidence := setupOutputs(dir, []string{file})
	if len(evidence) != 1 {
		t.Fatalf("expected exact output evidence for %q: %v", file, evidence)
	}
	for _, tc := range []struct {
		name string
		list any
		want bool
	}{
		{"legal whitespace filename", []any{file}, true},
		{"mixed item types", []any{file, false}, false},
		{"blank string", []any{file, ""}, false},
		{"duplicate path", []any{file, file}, false},
		{"missing value", nil, false},
		{"empty array", []any{}, false},
		{"scalar", file, false},
		{"wrong in-memory representation", []string{file}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mark := M{"key": "proof", "produced": tc.list, "made": evidence, "outputs": evidence}
			if got := markValid(mark, "proof", dir, nil); got != tc.want {
				t.Fatalf("fallback accepted=%v, want %v for %#v", got, tc.want, tc.list)
			}
			if !markValid(mark, "proof", dir, []string{file}) {
				t.Fatal("explicit outputs must not depend on fallback mark shape")
			}
		})
	}
}
