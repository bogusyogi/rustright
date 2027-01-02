package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// An advisory never feeds the resolver, registry deadlines or admission.
// Only inspect public registry cache entries. A miss says nothing about freshness.
var externalName = regexp.MustCompile(`^(@[a-z0-9_-]+/)?[a-z0-9][a-z0-9._-]{0,149}$`)

func localLatest(kind, name string) string {
	if !externalName.MatchString(name) || len(name) > 200 {
		return ""
	}
	var file string
	if kind == "crate" {
		if strings.Contains(name, "/") {
			return ""
		}
		root := os.Getenv("CARGO_HOME")
		if root == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			root = filepath.Join(home, ".cargo")
		}
		var prefix string
		switch len(name) {
		case 1, 2:
			prefix = fmt.Sprint(len(name))
		case 3:
			prefix = "3/" + name[:1]
		default:
			prefix = name[:2] + "/" + name[2:4]
		}
		file = filepath.Join(root, "registry/index/index.crates.io-1949cf8c6b5b557f/.cache", prefix, name)
	} else {
		root, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(root, "pnpm/v12/metadata/https%3A+registry.npmjs.org", name+".jsonl")
	}
	if !filepath.IsAbs(file) {
		return ""
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	if kind == "npm" {
		r := bufio.NewReader(io.LimitReader(f, 65536))
		var skip, size int
		if _, err := fmt.Fscanf(r, "pnpm-meta-v1 %d %d\n", &skip, &size); err != nil || skip < 0 || skip > 16384 || size < 1 || size > 48000 {
			return ""
		}
		if _, err := r.Discard(skip); err != nil {
			return ""
		}
		var row struct {
			Name     string
			DistTags struct{ Latest string }
		}
		if json.NewDecoder(io.LimitReader(r, int64(size))).Decode(&row) == nil && row.Name == name {
			return row.DistTags.Latest
		}
		return ""
	}
	// Sparse cache stores NUL-separated version and JSON pairs. Read only the tail.
	if info.Size() > 65536 {
		if _, err = f.Seek(-65536, io.SeekEnd); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, 65536))
	if err != nil {
		return ""
	}
	fields := strings.Split(string(b), "\x00")
	for i := len(fields) - 1; i >= 0; i-- {
		if !strings.HasPrefix(fields[i], "{") {
			continue
		}
		var v struct {
			Name, Vers string
			Yanked     bool
		}
		if json.Unmarshal([]byte(fields[i]), &v) == nil && v.Name == name && !v.Yanked && stableAdvisory(v.Vers) {
			return v.Vers
		}
	}
	return ""
}

func stableAdvisory(s string) bool {
	return len(s) < 64 && wholeVer.MatchString(s) && !strings.ContainsAny(s, "+-")
}

func externalWarnings(locks map[string]string) {
	end := time.Now().Add(25 * time.Millisecond)
	checked, misses, warnings := 0, 0, 0
	defer func() {
		if warnings > 3 {
			eprint(fmt.Sprintf("%d more external version warnings in telemetry (unchanged)", warnings-3))
		}
		history.emit("gate.input.observed", time.Now(), M{"input_kind": "external_sample", "role": "external", "status": "sampled", "completed": checked, "unrun": misses, "reason": "cached_metadata"}, "")
	}()
	for file, text := range locks {
		kind := "crate"
		if strings.HasSuffix(file, "pnpm-lock.yaml") {
			kind = "npm"
		}
		var name, old string
		packages := false
		for line := range strings.SplitSeq(text, "\n") {
			if checked+misses >= 32 || time.Now().After(end) {
				return
			}
			line = strings.TrimSuffix(line, "\r")
			if kind == "crate" {
				if line == "[[package]]" {
					name, old = "", ""
					continue
				}
				if m := cargoLine.FindStringSubmatch(line); m != nil {
					switch m[1] {
					case "name":
						name = m[2]
						continue
					case "version":
						old = m[2]
						continue
					case "source":
						if m[2] != "registry+https://github.com/rust-lang/crates.io-index" && m[2] != "sparse+https://index.crates.io/" {
							continue
						}
					}
				} else {
					continue
				}
				if rightKitCrate(name) {
					continue
				}
			} else {
				if !strings.HasPrefix(line, " ") && line != "" {
					packages = line == "packages:"
					continue
				}
				if !packages || !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") || !strings.HasSuffix(line, ":") {
					continue
				}
				key := strings.TrimPrefix(yamlKey(strings.TrimSpace(line)), "/")
				at := strings.LastIndexByte(key, '@')
				if at < 1 || strings.HasPrefix(key, "@rightkit/") {
					continue
				}
				name, old = key[:at], key[at+1:]
			}
			if !stableAdvisory(old) {
				continue
			}
			latest := localLatest(kind, name)
			if !stableAdvisory(latest) {
				misses++
				continue
			}
			checked++
			if verOrder(latest, old) <= 0 {
				continue
			}
			warnings++
			if warnings <= 3 {
				eprint(fmt.Sprintf("Warning: external %s %s %s -> %s in cached metadata (unchanged)", kind, name, old, latest))
			}
			history.emit("gate.input.observed", time.Now(), M{"input_kind": "external_" + kind, "role": "external", "status": "warning", "reason": "cached_newer", "path_id": digestOf(file), "input_sha256": digestOf(name), "basis": old, "step": latest}, "")
		}
	}
}
