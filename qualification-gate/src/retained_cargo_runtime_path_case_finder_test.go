package main

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestRetainedCargoNativeLibraryPathUsesExactEnvironmentKey(t *testing.T) {
	key := libraryVariable()
	spelling := strings.ToLower(key)
	env := Env{}.with(spelling, "supplied")
	out := withPath(env, key, "retained")
	if runtime.GOOS == "windows" {
		if want := "retained" + string(os.PathListSeparator) + "supplied"; out[key] != want {
			t.Errorf("Windows canonical key=%s value=%q want=%q", key, out[key], want)
		}
		if _, exists := out[spelling]; exists {
			t.Errorf("Windows child retained a duplicate spelling: %v", out)
		}
		return
	}
	if out[key] != "retained" || out[spelling] != "supplied" {
		t.Errorf("native loader path must be set without modifying its distinct lowercase neighbor: %v", out)
	}
	exact := withPath(Env{}.with(key, "existing"), key, "retained")
	if want := "retained" + string(os.PathListSeparator) + "existing"; exact[key] != want {
		t.Errorf("existing native loader path lost: %v", exact)
	}
}
