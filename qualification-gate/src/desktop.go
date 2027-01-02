package main

import (
	"runtime"
	"slices"
	"strings"
)

func desktopPackage(w *Workspace) bool {
	return slices.ContainsFunc(w.Package, func(step Step) bool {
		return slices.ContainsFunc(step.Outputs, func(p string) bool { return p == "app" || strings.HasPrefix(p, "app/") })
	})
}

// Resolve only build requests. Keep the caller's selectors for diagnostics and
// resolve again on a changed tree. CI, preflight and stored name exact targets.
func (r *stageRun) selectedBuild(a *parsed) ([]*Workspace, error) {
	ids, err := r.cfg.buildIDs(a.val["workspace"], a.flag["release"], a.one("to", "build") == "package", runtime.GOOS)
	if err != nil {
		return nil, err
	}
	if !a.flag["release"] {
		ids, err = r.cfg.withTesters(ids)
		if err != nil {
			return nil, err
		}
	}
	selected, err := r.selected(ids, false)
	if err != nil {
		return nil, err
	}
	for _, ws := range selected {
		if err := r.cfg.admitWorkspaceTests(ws, a.one("to", "build"), false); err != nil {
			return nil, err
		}
	}
	return selected, nil
}

func (c *Config) buildIDs(request []string, release, packaging bool, host string) ([]string, error) {
	if len(setOf(request)) != len(request) {
		return nil, refusal{"duplicate workspace selector"}
	}
	desktop := host == "darwin" || host == "windows"
	var apps, owners []string
	for i := range c.Workspaces {
		w := &c.Workspaces[i]
		if w.DevEntry != "" {
			apps = append(apps, w.ID)
		}
		if desktopPackage(w) {
			owners = append(owners, w.ID)
		}
	}
	if len(request) == 0 && desktop && len(apps) == 1 {
		request = apps
		if packaging && len(owners) > 1 {
			return nil, refusal{"name the desktop package workspace with --workspace"}
		}
		if packaging && len(owners) == 1 {
			request = owners
		}
	}
	var ids []string
	for _, id := range request {
		w := c.workspace(id)
		if w == nil {
			return nil, refusal{"unknown workspace: " + id}
		}
		if packaging && !release && (w.DevEntry != "" || desktopPackage(w) && len(apps) > 0) {
			return nil, refusal{"desktop packaging requires --release --to package"}
		}
		if packaging && w.DevEntry != "" && len(w.Package) == 0 {
			return nil, refusal{"name the workspace with the desktop package recipe"}
		}
		if desktop && !release && w.DevEntry != "" {
			id = w.DevEntry
			w = c.workspace(id)
			if w == nil || !w.PrivateDesktop {
				return nil, refusal{"private desktop entry unavailable on this host: " + id}
			}
		}
		if release || packaging {
			if c.privateEntry(w) {
				return nil, refusal{"private workspace cannot be released or packaged: " + id}
			}
			for _, input := range w.Inputs {
				if src := c.workspace(input.Workspace); src != nil && c.privateEntry(src) {
					return nil, refusal{"private desktop input cannot be released: " + input.Workspace}
				}
			}
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Include explicit variants such as the offscreen entry, without treating
// unrelated component names containing "-dev-" as desktop applications.
func (c *Config) privateEntry(w *Workspace) bool {
	if w.PrivateDesktop {
		return true
	}
	for _, app := range c.Workspaces {
		if app.DevEntry != "" && strings.HasPrefix(w.ID, app.DevEntry+"-") {
			return true
		}
	}
	return false
}
