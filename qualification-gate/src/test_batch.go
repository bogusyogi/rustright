package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// splitBatchTests extracts one selected workspace package's artifacts from a
// successful Cargo transcript. Keep build-script messages for native library
// search paths and environment, which can come from transitive dependencies.
// The caller must retain the resulting executables before releasing the Cargo
// compile lane and must separately prove matching features and doctests.
func splitBatchTests(logPath, cwd, dest, name string, graph map[string]string) error {
	if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		return fmt.Errorf("invalid package name")
	}
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	var out strings.Builder
	var selected string
	finished := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var m cargoMessage
		if err := json.Unmarshal(line, &m); err != nil || m.Reason == "" {
			return fmt.Errorf("malformed Cargo batch message")
		}
		keep := false
		switch m.Reason {
		case "build-finished":
			finished++
			if !m.Success || finished != 1 {
				return fmt.Errorf("Cargo batch did not finish successfully once")
			}
			keep = true
		case "build-script-executed", "compiler-message":
			pkg, version := packageOf(m.PackageID, m.ManifestPath)
			keep = pkg == name
			if !keep && pkg != "" && version != "" {
				prefix := "normal,build,dev:" + pkg + " v" + version
				for id := range graph {
					if id == prefix || strings.HasPrefix(id, prefix+" (") {
						keep = true
						break
					}
				}
			}
		case "compiler-artifact":
			pkg, _ := packageOf(m.PackageID, m.ManifestPath)
			if pkg != name {
				continue
			}
			if err := validateBatchManifest(cwd, m); err != nil {
				return err
			}
			if selected != "" && selected != m.PackageID {
				return fmt.Errorf("ambiguous selected package %q", name)
			}
			selected, keep = m.PackageID, true
			if m.Profile.Test && m.Executable != "" {
				exe, err := retainBatchExecutable(m.Executable)
				if err != nil {
					return err
				}
				var record map[string]json.RawMessage
				if err := json.Unmarshal(line, &record); err != nil {
					return err
				}
				record["executable"], err = json.Marshal(exe)
				if err != nil {
					return err
				}
				line, err = json.Marshal(record)
				if err != nil {
					return err
				}
			}
		}
		if keep {
			out.Write(line)
			out.WriteByte('\n')
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if finished != 1 || selected == "" {
		return fmt.Errorf("missing successful Cargo batch or selected package %q", name)
	}
	return os.WriteFile(dest, []byte(out.String()), 0o644)
}

// Cargo may replace the original executable during a later cohort. Retain a
// content-addressed copy beside it so native loader paths remain unchanged.
func retainBatchExecutable(src string) (string, error) {
	hash := fileDigest(src)
	if hash == "" {
		return "", fmt.Errorf("cannot hash Cargo test executable %q", src)
	}
	// A suffix would give an extensionless test a different ending from its sibling fixtures.
	dest := filepath.Join(filepath.Dir(src), "gate-"+hash+"-"+filepath.Base(src))
	if fileDigest(dest) == hash {
		return dest, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(src), ".gate-test-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(name)
	if err := copyFile(src, name); err != nil {
		return "", err
	}
	if err := os.Chmod(name, 0755); err != nil {
		return "", err
	}
	if fileDigest(name) != hash {
		return "", fmt.Errorf("Cargo test executable changed while being retained")
	}
	if err := os.Rename(name, dest); err != nil && fileDigest(dest) != hash {
		return "", err
	}
	if fileDigest(dest) != hash {
		return "", fmt.Errorf("retained Cargo test executable could not be verified")
	}
	return dest, nil
}

func validateBatchManifest(cwd string, m cargoMessage) error {
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	manifest, err := filepath.EvalSymlinks(m.ManifestPath)
	if err != nil {
		return fmt.Errorf("cannot resolve selected package manifest: %w", err)
	}
	manifest, err = filepath.Abs(manifest)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, manifest)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Base(manifest) != "Cargo.toml" {
		return fmt.Errorf("selected package is not a local workspace manifest")
	}
	// Cargo's path package ID must identify that same manifest directory.
	id, ok := strings.CutPrefix(m.PackageID, "path+")
	u, parseErr := url.Parse(id)
	if !ok || parseErr != nil || u.Scheme != "file" || u.Host != "" {
		return fmt.Errorf("selected package does not have a local path ID")
	}
	dir := u.Path
	if runtime.GOOS == "windows" && len(dir) >= 3 && dir[0] == '/' && dir[2] == ':' {
		dir = dir[1:]
	}
	dir, err = filepath.EvalSymlinks(filepath.FromSlash(dir))
	if err != nil {
		return fmt.Errorf("cannot resolve selected package ID: %w", err)
	}
	a, err := os.Stat(dir)
	b, other := os.Stat(filepath.Dir(manifest))
	if err != nil || other != nil || !os.SameFile(a, b) {
		return fmt.Errorf("selected package ID does not match its manifest")
	}
	return nil
}
