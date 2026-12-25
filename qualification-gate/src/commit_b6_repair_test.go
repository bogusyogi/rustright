package main

import (
	"strings"
	"testing"
)

// TestP209 proves the gate's git calls do not inherit the caller's git configuration or alternate object stores: a GIT_CONFIG_* setting
// and GIT_ALTERNATE_OBJECT_DIRECTORIES are left out, and the rest of the environment is kept.
func TestP209(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.worktree")
	t.Setenv("GIT_CONFIG_VALUE_0", "/nowhere")
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", "/nowhere")
	env := gitEnv(nil)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "GIT_CONFIG_") || strings.EqualFold(name, "GIT_ALTERNATE_OBJECT_DIRECTORIES") {
			t.Errorf("the gate's git call inherits %s", name)
		}
	}
	found := false
	for _, kv := range env {
		found = found || strings.HasPrefix(strings.ToUpper(kv), "PATH=")
	}
	if !found {
		t.Fatal("setup: the environment lost PATH, so this proves nothing")
	}
}
