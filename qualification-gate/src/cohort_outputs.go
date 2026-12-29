package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Cargo writes the final products of every selected package into one target.
// Move only unambiguous, local products into their owners' output folders.
// Intermediate metadata stays in the machine's shared build directory.
func distributeBuild(log, cwd, staging, parent string, names []string) map[string]string {
	products := map[string][]string{}
	owners := map[string]string{}
	ids := map[string]string{}
	finished := false
	for _, line := range splitLines(readText(log)) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m cargoMessage
		if finished || json.Unmarshal([]byte(line), &m) != nil {
			return nil
		}
		if m.Reason == "build-finished" {
			if !m.Success {
				return nil
			}
			finished = true
			continue
		}
		if m.Reason != "compiler-artifact" {
			continue
		}
		pkg, _ := packageOf(m.PackageID, m.ManifestPath)
		if !slices.Contains(names, pkg) {
			continue
		}
		if validateBatchManifest(cwd, m) != nil || ids[pkg] != "" && ids[pkg] != m.PackageID {
			return nil
		}
		ids[pkg] = m.PackageID
		for _, src := range m.Filenames {
			rel, err := filepath.Rel(staging, src)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if !(len(parts) >= 2 && parts[0] == "release" || len(parts) >= 3 && parts[1] == "release") || owners[rel] != "" {
				return nil
			}
			owners[rel] = pkg
			products[pkg] = append(products[pkg], rel)
		}
	}
	if !finished {
		return nil
	}
	out := map[string]string{}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil
	}
	defer root.Close()
next:
	for pkg, files := range products {
		for _, rel := range files {
			src := filepath.Join(filepath.Base(staging), rel)
			dst := filepath.Join(pkg, rel)
			st, err := root.Lstat(src)
			if err != nil || !st.Mode().IsRegular() || root.MkdirAll(filepath.Dir(dst), 0755) != nil || root.Rename(src, dst) != nil {
				continue next
			}
		}
		out[pkg] = log
	}
	return out
}
