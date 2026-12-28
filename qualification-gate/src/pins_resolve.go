package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Native lock tools must not be able to leave a partial update in the app.
// Stage resolver inputs only, as Gate fetch does. Nothing builds in this folder.
func (u *pinPlan) resolve(fetch bool) error {
	if len(u.locks) == 0 {
		return nil
	}
	r := u.run
	id := "rightkit-" + newID()
	work := p("state", id)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	stage := func(file string) error {
		text, ok := u.after[file]
		if !ok {
			var err error
			text, err = u.disk(file)
			if err != nil {
				return err
			}
		}
		dest := filepath.Join(work, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		return os.WriteFile(dest, []byte(text), 0600)
	}
	cargo, node := false, false
	for file := range u.locks {
		switch path.Base(file) {
		case "Cargo.lock":
			cargo = true
			for dir := path.Dir(file); ; dir = path.Dir(dir) {
				for _, name := range []string{".cargo/config", ".cargo/config.toml"} {
					if cfg := path.Join(dir, name); u.files[cfg] {
						if err := stage(cfg); err != nil {
							return err
						}
					}
				}
				if dir == "." {
					break
				}
			}
		case "pnpm-lock.yaml":
			node = true
			at := path.Dir(file)
			for name := range u.files {
				if name == path.Join(at, ".npmrc") || strings.HasPrefix(name, path.Join(at, "patches")+"/") {
					if err := stage(name); err != nil {
						return err
					}
				}
			}
		case "go.mod":
			if err := stage(file); err != nil {
				return err
			}
			if sum := path.Join(path.Dir(file), "go.sum"); u.files[sum] {
				if err := stage(sum); err != nil {
					return err
				}
			}
		}
	}
	for f := range u.files {
		base := path.Base(f)
		// Cargo discovers workspace members and default targets from these
		// files. A lock update reads manifests, never compiles the targets.
		if cargo && (base == "Cargo.toml" || base == "Cargo.lock" || base == "rust-toolchain" || base == "rust-toolchain.toml" || base == "build.rs" || base == "lib.rs" || base == "main.rs" || strings.Contains("/"+f, "/src/bin/") && strings.HasSuffix(f, ".rs")) {
			if err := stage(f); err != nil {
				return err
			}
		}
		if node && (base == "package.json" || base == "pnpm-lock.yaml" || base == "pnpm-workspace.yaml") {
			if err := stage(f); err != nil {
				return err
			}
			if base == "pnpm-workspace.yaml" {
				includes, err := pnpmLocalIncludes(readText(filepath.Join(work, filepath.FromSlash(f))))
				if err != nil {
					return fmt.Errorf("%s: %w", f, err)
				}
				for _, rel := range includes {
					name := path.Join(path.Dir(f), rel)
					if !u.files[name] {
						return fmt.Errorf("missing pnpm workspace input: %s", name)
					}
					if err := stage(name); err != nil {
						return err
					}
				}
			}
		}
	}
	for index, file := range slices.Sorted(maps.Keys(u.locks)) {
		root := filepath.Join(work, filepath.FromSlash(path.Dir(file)))
		log := p("logs", "lock", r.rkey, id, fmt.Sprintf("%02d-%s.log", index+1, path.Base(file)))
		if now() >= u.deadline || stopping.Load() {
			return fmt.Errorf("stopped before resolving %s", file)
		}
		outputs := []string{file}
		var err error
		switch path.Base(file) {
		case "Cargo.lock":
			err = resolveCargoPins(root, log, r.cfg, u.deadline, u.rows[file], fetch)
		case "pnpm-lock.yaml":
			err = resolveNPMPins(file, root, log, r.cfg, u.deadline, u.rows[file])
		case "go.mod":
			err = resolveGoPins(r.repo, file, root, log, r.cfg, u.deadline)
			outputs = append(outputs, path.Join(path.Dir(file), "go.sum"))
		}
		if err != nil {
			return fmt.Errorf("%s: %w (log %s)", file, err, log)
		}
		for _, name := range outputs {
			loc := filepath.Join(work, filepath.FromSlash(name))
			info, e := os.Lstat(loc)
			if !u.files[name] && os.IsNotExist(e) && path.Base(name) == "go.sum" {
				continue
			}
			if e != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("resolver left no regular %s", name)
			}
			raw, e := os.ReadFile(loc)
			if e != nil {
				return e
			}
			before, e := u.disk(name)
			if e != nil {
				return e
			}
			text := string(raw)
			if strings.Contains(before, "\r\n") {
				text = strings.ReplaceAll(normalLF(text), "\n", "\r\n")
			}
			if text != before {
				u.after[name] = text
			} else {
				delete(u.after, name)
			}
		}
	}
	return nil
}

// Keep native locks stable outside RightKit. The first solve may preserve old
// transitive versions even though newer ones satisfy every dependency.
func remainingPins(lock string, rows []M) []string {
	want := map[string]string{}
	for _, row := range rows {
		want[str(row, "name")] = str(row, "latest")
	}
	found := map[string]bool{}
	for _, p := range lockedPins(filepath.Base(lock), normalLF(readText(lock))) {
		if want[p.name] == "" || p.source != "" || !wholeVer.MatchString(p.version) || verOrder(p.version, want[p.name]) >= 0 {
			continue
		}
		switch {
		case p.kind == "crate" && publicCrate.MatchString(p.name):
			found[p.name+"@"+p.version] = true
		case p.kind == "npm" && publicNPM.MatchString(p.name):
			found[p.name] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func resolveCargoPins(root, log string, cfg *Config, deadline float64, rows []M, fetch bool) error {
	manifest := filepath.Join(root, "Cargo.toml")
	if !isFile(manifest) {
		return fmt.Errorf("no adjacent Cargo.toml for this lock")
	}
	cargo := realTool("cargo")
	if cargo == "" {
		return fmt.Errorf("Cargo is not installed")
	}
	left := deadline - now()
	if left <= 0 {
		return fmt.Errorf("Cargo lock deadline reached")
	}
	env := stepEnv(cfg.Env).with("GATE_LANE", "lock", "CARGO_TERM_COLOR", "never", "RUSTC_WRAPPER", "", "CARGO_NET_GIT_FETCH_WITH_CLI", "true")
	code, _, timeout := runLogged("cargo update --workspace", true, root, env, log, left, cargo, "update", "--workspace", "--manifest-path", manifest)
	if timeout || code != 0 {
		return fmt.Errorf("Cargo could not resolve the published versions together (exit %d)", code)
	}
	if pending := remainingPins(filepath.Join(root, "Cargo.lock"), rows); len(pending) > 0 {
		args := []string{cargo, "update", "--manifest-path", manifest}
		for _, name := range pending {
			args = append(args, "--package", name)
		}
		if now() >= deadline || stopping.Load() {
			return fmt.Errorf("Cargo lock refresh stopped")
		}
		code, _, timeout = runLogged("cargo update --package "+strings.Join(pending, " --package "), true, root, env, log, deadline-now(), args...)
		if timeout || code != 0 {
			return fmt.Errorf("Cargo could not refresh indirect RightKit dependencies (exit %d)", code)
		}
	}
	// The next preflight runs Cargo metadata offline. Resolve and fetch
	// against the same staged lock before touching any working file.
	if fetch {
		if now() >= deadline || stopping.Load() {
			return fmt.Errorf("Cargo pin fetch stopped")
		}
		code, _, timeout = runLogged("cargo fetch --locked", true, root, env.with("GATE_LANE", "fetch"), log, deadline-now(), cargo, "fetch", "--locked", "--manifest-path", manifest)
		if timeout || code != 0 {
			return fmt.Errorf("Cargo could not fetch the refreshed lock for offline preflight (exit %d)", code)
		}
	}
	return nil
}
