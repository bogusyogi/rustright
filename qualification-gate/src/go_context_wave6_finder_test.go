package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGoWorkspaceContextDoesNotRepeatPinProbe(t *testing.T) {
	cfg, ws, trace := goContextFixture(t, now()+30)
	ctx := cfg.workspaceContext(&ws)
	if len(ctx.Go) != 3 || !strings.HasPrefix(ctx.Go[1], "0:"+ws.Toolchain) || !strings.HasPrefix(ctx.Go[2], "0:go version") {
		t.Fatalf("working Go fixture did not produce a usable fingerprint: %v", ctx.Go)
	}
	got := strings.Split(strings.TrimSpace(readText(trace)), "\n")
	count := 0
	for _, line := range got {
		if strings.TrimSpace(line) == "env GOVERSION" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("one Go context must ask the same pin question once: saw %d in %q", count, got)
	}
}

func TestExpiredGoWorkspaceContextStartsNoToolProbe(t *testing.T) {
	control, ws, positive := goContextFixture(t, now()+30)
	if got := control.workspaceContext(&ws).Go; len(got) != 3 || !strings.Contains(readText(positive), "env GOVERSION") {
		t.Fatalf("positive control must really run Go: context=%v witness=%q", got, readText(positive))
	}

	expired, ws, trace := goContextFixture(t, now()-1)
	_ = expired.workspaceContext(&ws)
	if got := readText(trace); got != "" {
		t.Fatalf("an already expired request must not start Go to ask its pin or fingerprint: %q", got)
	}
}

func goContextFixture(t *testing.T, deadline float64) (*Config, Workspace, string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	slowTool(t, "go") // the native test executable, never a real Go invocation
	trace := filepath.Join(t.TempDir(), "go-queries")
	t.Setenv("FINDER_GO_CONTEXT_TRACE", trace)
	ws := Workspace{ID: "tool", Dir: "tool", Kind: "go", Toolchain: "go1.27.5"}
	cfg := Config{Env: []string{"FINDER_GO_CONTEXT_TRACE"}, Workspaces: []Workspace{ws}, deadline: deadline}
	return &cfg, ws, trace
}
