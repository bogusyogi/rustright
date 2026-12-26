package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
			count++
			i++
		}
	}
	if count != 0 {
		return count == 1
	}
	manifest, err := os.ReadFile(filepath.Join(cwd, "Cargo.toml"))
	if os.IsNotExist(err) {
		return true
	} // stand-alone artifact with no workspace
	if err != nil {
		return false
	}
	doc, err := discover.ParseTOML(string(manifest))
	return err == nil && doc["workspace"] == nil && doc["package"] != nil
}

func doctestOnlyLibrary(cwd string) bool {
	doc, err := discover.ParseTOML(readText(filepath.Join(cwd, "Cargo.toml")))
	lib, _ := doc["lib"].(map[string]any)
	return err == nil && lib["test"] == false && lib["doctest"] != false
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

func cargoNativeRunner(cwd string, env Env, target, libdir, probe string, left func() float64) ([]string, error) {
	if target == "" || target == "host-tuple" {
		target = filepath.Base(filepath.Dir(libdir))
	}
	dirs := []string{}
	if home := env["CARGO_HOME"]; home != "" {
		dirs = append(dirs, home)
	}
	var ancestors []string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		ancestors = append(ancestors, filepath.Join(dir, ".cargo"))
		if filepath.Dir(dir) == dir {
			break
		}
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dirs = append(dirs, ancestors[i])
	}
	targets, origins := map[string]any{}, map[string]string{}
	for _, dir := range dirs {
		path := filepath.Join(dir, "config")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			path += ".toml"
		}
		raw, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		doc, err := discover.ParseTOML(string(raw))
		if err != nil {
			return nil, err
		}
		tables, _ := doc["target"].(map[string]any)
		for key, raw := range tables {
			table, _ := raw.(map[string]any)
			if runner, ok := table["runner"]; ok {
				targets[key], origins[key] = runner, filepath.Dir(dir)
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
