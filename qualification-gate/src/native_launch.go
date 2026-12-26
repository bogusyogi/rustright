package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gate/internal/discover"
)

type nativeLaunch struct {
	Env    map[string]map[string]string
	Paths  []string
	Runner []string
}

func (c cargoTest) singlePackageNamed(cwd string) bool {
	count := 0
	for i := 0; i < len(c.sel); i++ {
		if c.sel[i] == "--workspace" || c.sel[i] == "--all" {
			return false
		}
		if c.sel[i] == "--package" {
			if i+1 >= len(c.sel) || strings.Trim(c.sel[i+1], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
				return false
			}
			count++
			i++
		}
	}
	if count != 0 {
		return count == 1
	}
	manifestPath := filepath.Join(cwd, "Cargo.toml")
	explicitManifest := false
	for i := 0; i+1 < len(c.sel); i++ {
		if c.sel[i] == "--manifest-path" {
			manifestPath, explicitManifest = c.sel[i+1], true
			if !filepath.IsAbs(manifestPath) {
				manifestPath = filepath.Join(cwd, manifestPath)
			}
		}
	}
	manifest, err := os.ReadFile(manifestPath)
	if os.IsNotExist(err) {
		return !explicitManifest
	}
	if err != nil {
		return false
	}
	doc, err := discover.ParseTOML(string(manifest))
	if err != nil || doc["workspace"] != nil || doc["package"] == nil {
		return false
	}
	pkg, _ := doc["package"].(map[string]any)
	if pkg["workspace"] != nil {
		return false
	}
	if explicitManifest {
		return true
	}
	// An ancestor workspace can select more than the manifest's package.
	for dir := filepath.Dir(filepath.Dir(manifestPath)); ; dir = filepath.Dir(dir) {
		b, e := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
		if e == nil {
			parent, parseErr := discover.ParseTOML(string(b))
			if parseErr != nil || parent["workspace"] != nil {
				return false
			}
		} else if !os.IsNotExist(e) {
			return false
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return true
}

// Cargo accepts both name@version and the older name:version selector.
// Remove matching selectors only. An unresolved version must not broaden scope.
func takePackageSelectors(selectors map[string]bool, name, version string) bool {
	matched := false
	for spec := range selectors {
		n, v, qualified := strings.Cut(spec, "@")
		if !qualified {
			n, v, qualified = strings.Cut(spec, ":")
		}
		if n != name || qualified && (v == "" || version != v && !strings.HasPrefix(version, v+".")) {
			continue
		}
		delete(selectors, spec)
		matched = true
	}
	return matched
}

// cargo test --no-run can emit no artifact for an entire doctest-only member.
// Resolve workspace members with Cargo. Run only enabled packages from that selection.
func selectedWorkspaceDocs(c cargoTest, cwd string, env Env, left func() float64) ([]string, bool, error) {
	manifest := filepath.Join(cwd, "Cargo.toml")
	all, wanted, omitted := false, map[string]bool{}, map[string]bool{}
	args := []string{"cargo", "metadata", "--no-deps", "--locked", "--offline", "--format-version", "1"}
	for i := 0; i < len(c.sel); i++ {
		switch c.sel[i] {
		case "--workspace", "--all":
			all = true
		case "--package", "--exclude":
			if c.sel[i] == "--package" {
				wanted[c.sel[i+1]] = true
			} else {
				omitted[c.sel[i+1]] = true
			}
			i++
		case "--config", "--manifest-path":
			if c.sel[i] == "--manifest-path" {
				manifest = c.sel[i+1]
				if !filepath.IsAbs(manifest) {
					manifest = filepath.Join(cwd, manifest)
				}
			}
			args = append(args, c.sel[i], c.sel[i+1])
			i++
		}
	}
	doc, err := discover.ParseTOML(readText(manifest))
	if err != nil {
		return nil, false, err
	}
	if doc["workspace"] == nil && (!all && len(wanted) == 0 || doc["package"] == nil) {
		lib, _ := doc["lib"].(map[string]any)
		if lib["test"] == false && lib["doctest"] != false {
			return []string{""}, true, nil
		}
		return nil, false, nil
	}
	cmd := shellCommand(strings.Join(args, " "))
	cmd.Dir, cmd.Env = cwd, env.overlay(true, c.vars...).list()
	code, out, ok := capture(cmd, time.Duration(left()*float64(time.Second)))
	var meta struct {
		Members  []string `json:"workspace_members"`
		Defaults []string `json:"workspace_default_members"`
		Packages []struct {
			ID, Name, Version string
			Targets           []struct{ Doctest bool }
		}
	}
	if !ok || code != 0 || json.Unmarshal([]byte(out), &meta) != nil || len(meta.Defaults) == 0 {
		return nil, false, fmt.Errorf("could not establish default workspace doctests")
	}
	ids := meta.Defaults
	explicit := len(wanted) != 0
	if all || explicit {
		ids = meta.Members
	}
	if len(ids) == 0 {
		return nil, false, fmt.Errorf("unresolved workspace selection")
	}
	var names []string
	for _, id := range ids {
		found := false
		for _, pkg := range meta.Packages {
			if pkg.ID != id {
				continue
			}
			found = true
			selected := takePackageSelectors(wanted, pkg.Name, pkg.Version)
			if takePackageSelectors(omitted, pkg.Name, pkg.Version) || !all && explicit && !selected {
				continue
			}
			for _, target := range pkg.Targets {
				if target.Doctest {
					if pkg.Name == "" || strings.Trim(pkg.Name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
						return nil, false, fmt.Errorf("unsupported default workspace package")
					}
					names = append(names, pkg.Name)
					break
				}
			}
		}
		if !found {
			return nil, false, fmt.Errorf("unresolved default workspace member")
		}
	}
	if len(wanted) != 0 || len(omitted) != 0 {
		return nil, false, fmt.Errorf("unresolved workspace package selector")
	}
	return names, true, nil
}

func readNativeLaunch(path string) (nativeLaunch, error) {
	launch := nativeLaunch{Env: map[string]map[string]string{}}
	f, err := os.Open(path)
	if err != nil {
		return launch, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 1<<20), 1<<26)
	env, artifacts := map[string]map[string]string{}, map[string]string{}
	for s.Scan() {
		var m struct {
			Reason     string
			Package    string `json:"package_id"`
			Executable string
			Env        [][2]string
			Paths      []string `json:"linked_paths"`
		}
		if json.Unmarshal(s.Bytes(), &m) != nil {
			continue
		}
		switch m.Reason {
		case "compiler-artifact":
			if m.Executable != "" {
				artifacts[m.Executable] = m.Package
			}
		case "build-script-executed":
			values := map[string]string{}
			for _, pair := range m.Env {
				values[pair[0]] = pair[1]
			}
			env[m.Package] = values
			for _, p := range m.Paths {
				if _, path, ok := strings.Cut(p, "="); ok {
					p = path
				}
				if p != "" {
					launch.Paths = append(launch.Paths, p)
				}
			}
		}
	}
	for exe, pkg := range artifacts {
		launch.Env[exe] = env[pkg]
	}
	return launch, s.Err()
}

func cargoNativeRunner(cwd string, env Env, target, libdir, probe string, left func() float64, selection ...string) ([]string, error) {
	explicitTarget := target != ""
	if target == "" || target == "host-tuple" {
		target = filepath.Base(filepath.Dir(libdir))
	}
	layers, err := cargoConfigLayers(cwd, env, selection)
	if err != nil {
		return nil, err
	}
	targets, origins := map[string]any{}, map[string]string{}
	for _, layer := range layers {
		if build, ok := layer.doc["build"].(map[string]any); ok {
			if build["rustc"] != nil || build["target"] != nil && !explicitTarget {
				return nil, fmt.Errorf("unsupported Cargo build configuration")
			}
		}
		tables, ok := layer.doc["target"].(map[string]any)
		if !ok && layer.doc["target"] != nil {
			return nil, fmt.Errorf("unsupported Cargo target configuration")
		}
		for key, raw := range tables {
			table, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("unsupported Cargo target configuration")
			}
			if runner, ok := table["runner"]; ok {
				if old, exists := targets[key]; exists {
					switch v := old.(type) {
					case []any:
						next, ok := runner.([]any)
						if !ok || origins[key] != layer.base {
							return nil, fmt.Errorf("unsupported merged Cargo runner")
						}
						runner = append(append([]any{}, v...), next...)
					case string:
						if _, ok := runner.(string); !ok {
							return nil, fmt.Errorf("unsupported merged Cargo runner")
						}
					default:
						return nil, fmt.Errorf("unsupported Cargo runner")
					}
				}
				targets[key], origins[key] = runner, layer.base
			}
		}
	}
	envKey := "CARGO_TARGET_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(target)) + "_RUNNER"
	if runner := env[envKey]; runner != "" {
		return strings.Fields(runner), nil
	}
	resolve := func(key string) ([]string, error) {
		var args []string
		switch v := targets[key].(type) {
		case string:
			args = strings.Fields(v)
		case []any:
			for _, item := range v {
				word, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("invalid runner for %s", key)
				}
				args = append(args, word)
			}
		default:
			return nil, fmt.Errorf("invalid runner for %s", key)
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("empty runner for %s", key)
		}
		if !filepath.IsAbs(args[0]) && strings.ContainsAny(args[0], "/\\") {
			args[0] = filepath.Join(origins[key], args[0])
		}
		return args, nil
	}
	if _, ok := targets[target]; ok {
		return resolve(target)
	}
	var cfg map[string]bool
	var found []string
	for key := range targets {
		if !strings.HasPrefix(key, "cfg(") || !strings.HasSuffix(key, ")") {
			continue
		}
		if key != "cfg(all())" && key != "cfg(any())" && cfg == nil {
			seconds := min(left(), 30.0)
			if seconds <= 0 {
				return nil, fmt.Errorf("no time for target cfg")
			}
			command := shellCommand(strings.Replace(probe, "target-libdir", "cfg", 1))
			command.Dir, command.Env = cwd, env.list()
			code, out, ok := capture(command, time.Duration(seconds*float64(time.Second)))
			if !ok || code != 0 {
				return nil, fmt.Errorf("rustc target cfg unavailable")
			}
			cfg = map[string]bool{}
			for _, line := range strings.Split(out, "\n") {
				cfg[strings.TrimSpace(line)] = true
			}
		}
		matches, err := nativeCfg(strings.TrimSuffix(strings.TrimPrefix(key, "cfg("), ")"), cfg)
		if err != nil {
			return nil, err
		}
		if matches {
			if found != nil {
				return nil, fmt.Errorf("multiple matching Cargo runners")
			}
			found, err = resolve(key)
			if err != nil {
				return nil, err
			}
		}
	}
	return found, nil
}

func nativeCfg(expr string, cfg map[string]bool) (bool, error) {
	expr = strings.TrimSpace(expr)
	if op, rest, ok := strings.Cut(expr, "("); ok && strings.HasSuffix(rest, ")") {
		rest = strings.TrimSuffix(rest, ")")
		var parts []string
		start, depth := 0, 0
		for i, ch := range rest {
			switch ch {
			case '(':
				depth++
			case ')':
				depth--
			case ',':
				if depth == 0 {
					parts = append(parts, rest[start:i])
					start = i + 1
				}
			}
		}
		if strings.TrimSpace(rest[start:]) != "" {
			parts = append(parts, rest[start:])
		}
		if op != "all" && op != "any" && op != "not" || op == "not" && len(parts) != 1 {
			return false, fmt.Errorf("unsupported cfg expression %s", expr)
		}
		result := op == "all"
		for _, part := range parts {
			match, err := nativeCfg(part, cfg)
			if err != nil {
				return false, err
			}
			switch op {
			case "all":
				result = result && match
			case "any":
				result = result || match
			case "not":
				result = !match
			}
		}
		return result, nil
	}
	if expr == "" {
		return false, fmt.Errorf("empty cfg expression")
	}
	key, value, has := strings.Cut(expr, "=")
	if has {
		expr = strings.TrimSpace(key) + "=" + strings.TrimSpace(value)
	}
	return cfg[expr], nil
}

// cargoConfigLayers follows Cargo's search order. CLI configuration is last.
// Errors deliberately omit configuration contents, which can contain secrets.
type cargoConfigLayer struct {
	doc  map[string]any
	base string
}

func cargoConfigLayers(cwd string, env Env, selection []string) ([]cargoConfigLayer, error) {
	var dirs []string
	if home := env["CARGO_HOME"]; home != "" {
		dirs = append(dirs, home)
	}
	var parents []string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		parents = append(parents, filepath.Join(dir, ".cargo"))
		if filepath.Dir(dir) == dir {
			break
		}
	}
	for i := len(parents) - 1; i >= 0; i-- {
		dirs = append(dirs, parents[i])
	}
	var layers []cargoConfigLayer
	add := func(path, base string) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		doc, err := discover.ParseTOML(string(raw))
		if err != nil || doc["include"] != nil {
			return fmt.Errorf("unsupported Cargo configuration")
		}
		layers = append(layers, cargoConfigLayer{doc, base})
		return nil
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, "config")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			path += ".toml"
		}
		if err := add(path, filepath.Dir(dir)); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("cannot read Cargo configuration")
		}
	}
	for i := 0; i+1 < len(selection); i++ {
		if selection[i] != "--config" {
			continue
		}
		i++
		value := selection[i]
		if strings.Contains(value, "=") {
			doc, err := discover.ParseTOML(value)
			if err != nil || doc["include"] != nil {
				return nil, fmt.Errorf("unsupported Cargo configuration override")
			}
			layers = append(layers, cargoConfigLayer{doc, cwd})
		} else {
			path := value
			if !filepath.IsAbs(path) {
				path = filepath.Join(cwd, path)
			}
			if err := add(path, filepath.Dir(filepath.Dir(path))); err != nil {
				return nil, fmt.Errorf("cannot read Cargo configuration override")
			}
		}
	}
	return layers, nil
}

type cargoEnvValue struct {
	value                     string
	hasValue, relative, force bool
	base                      string
}

// Apply Cargo's [env] settings to the child environment. Keep values in memory.
func cargoRuntimeEnv(cwd string, env Env, selection []string) (Env, error) {
	layers, err := cargoConfigLayers(cwd, env, selection)
	if err != nil {
		return nil, err
	}
	values := map[string]cargoEnvValue{}
	for _, layer := range layers {
		table, ok := layer.doc["env"].(map[string]any)
		if !ok {
			if layer.doc["env"] != nil {
				return nil, fmt.Errorf("unsupported Cargo environment configuration")
			}
			continue
		}
		for key, raw := range table {
			entry := values[key]
			switch v := raw.(type) {
			case string:
				entry = cargoEnvValue{value: v, hasValue: true, base: layer.base}
			case map[string]any:
				for field, value := range v {
					switch field {
					case "value":
						s, ok := value.(string)
						if !ok {
							return nil, fmt.Errorf("invalid Cargo environment value")
						}
						entry.value, entry.hasValue, entry.base = s, true, layer.base
					case "relative", "force":
						b, ok := value.(bool)
						if !ok {
							return nil, fmt.Errorf("invalid Cargo environment option")
						}
						if field == "relative" {
							entry.relative = b
						} else {
							entry.force = b
						}
					default:
						return nil, fmt.Errorf("unsupported Cargo environment option")
					}
				}
			default:
				return nil, fmt.Errorf("invalid Cargo environment value")
			}
			values[key] = entry
		}
	}
	out := env.with()
	for key, entry := range values {
		if !entry.hasValue || key == "" || strings.ContainsAny(key, "=\x00") {
			return nil, fmt.Errorf("invalid Cargo environment entry")
		}
		name := key
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if _, present := out[name]; present && !entry.force {
			continue
		}
		value := entry.value
		if entry.relative && !filepath.IsAbs(value) {
			value = filepath.Join(entry.base, value)
		}
		out[name] = value
	}
	return out, nil
}
