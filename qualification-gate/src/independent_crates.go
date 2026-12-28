package main

import (
	"regexp"
	"slices"
)

var libraryBuild = regexp.MustCompile(`^cargo build -p ([a-zA-Z0-9_][a-zA-Z0-9_-]*) --locked --release$`)

// Only the native library recipe uses no shared checkout outputs or setup.
// Keep custom scripts, app builds & packages behind the repository lock.
func libraryName(ws *Workspace) string {
	if ws.Kind != "" && ws.Kind != "cargo" || cleanOrDot(ws.Dir) != "." || ws.OnePass || len(ws.Inputs)+len(ws.Setup)+len(ws.Package) != 0 ||
		len(ws.Build) != 1 || len(ws.Build[0].Outputs) != 0 {
		return ""
	}
	match := libraryBuild.FindStringSubmatch(ws.Build[0].Cmd)
	if match == nil || ws.ID != match[1] {
		return ""
	}
	if len(ws.B) > 2 || len(ws.Tests) > 1 {
		return ""
	}
	for i, step := range ws.B {
		if len(step.Outputs) != 0 || i == 0 && step.Cmd != "cargo clippy -p "+ws.ID+" --all-targets --no-deps --locked --release -- -D warnings" ||
			i == 1 && step.Cmd != "cargo test -p "+ws.ID+" --locked --release --no-run --lib --bins --tests" && step.Cmd != "cargo test -p "+ws.ID+" --locked --release --doc" {
			return ""
		}
	}
	for _, step := range ws.Tests {
		if len(step.Outputs) != 0 || step.Cmd != "cargo test -p "+ws.ID+" --locked --release --no-fail-fast --lib --bins --tests" {
			return ""
		}
	}
	return ws.ID
}

func (r *stageRun) buildLockPaths(selected []*Workspace) []string {
	var paths []string
	shared := false
	for _, ws := range selected {
		switch {
		case ws.Kind == "go":
			paths = append(paths, p("builds", r.rkey, "go-"+ws.ID+".lock"))
		default:
			// Keep the workspace lock even when another request has a revision
			// with different recipes or parallelism disabled.
			paths = append(paths, p("builds", r.rkey, "part-"+ws.ID+".lock"))
			shared = shared || r.cfg == nil || !r.cfg.Parallel || libraryName(ws) == ""
		}
	}
	slices.Sort(paths)
	if shared {
		paths = append([]string{p("builds", r.rkey, "stage.lock")}, paths...)
	}
	return slices.Compact(paths)
}
