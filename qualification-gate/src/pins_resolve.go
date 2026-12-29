package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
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

// resolveGoPins lets Go resolve the staged module & sum against the real
// package sources. The checkout's own go.mod and go.sum are never writable
// targets. The caller verifies the result before installing either file.
func resolveGoPins(repo, file, work, log string, cfg *Config, deadline float64) error {
	if !filepath.IsAbs(repo) || !filepath.IsAbs(work) || !filepath.IsAbs(log) ||
		badPath(file) || strings.Contains(file, "\\") || path.Clean(file) != file || path.Base(file) != "go.mod" {
		return fmt.Errorf("invalid Go pin resolution paths")
	}
	for _, dir := range []string{repo, work} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Go pin resolution requires a real directory: %s", dir)
		}
	}
	if info, err := os.Lstat(log); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("invalid Go pin log: %s", log)
	}
	repo, work, log = realPath(repo), realPath(work), realPath(log)
	inside := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
	}
	if inside(repo, work) || inside(work, repo) || inside(repo, log) {
		return fmt.Errorf("Go pin staging & log must be outside the checkout")
	}
	live := filepath.Join(repo, filepath.FromSlash(file))
	resolved, relErr := filepath.Rel(live, realPath(live))
	if !inside(repo, live) || relErr != nil || resolved != "." {
		return fmt.Errorf("Go module path follows a link: %s", file)
	}
	liveInfo, err := os.Lstat(live)
	if err != nil || !liveInfo.Mode().IsRegular() {
		return fmt.Errorf("Go module is not a regular file: %s", file)
	}
	stagedMod, stagedSum := filepath.Join(work, "go.mod"), filepath.Join(work, "go.sum")
	logInfo, _ := os.Stat(log)
	var modInfo os.FileInfo
	for _, staged := range []string{stagedMod, stagedSum} {
		info, err := os.Lstat(staged)
		if os.IsNotExist(err) && staged == stagedSum {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || os.SameFile(info, liveInfo) {
			return fmt.Errorf("invalid staged Go file: %s", staged)
		}
		if logInfo != nil && os.SameFile(info, logInfo) || modInfo != nil && os.SameFile(info, modInfo) {
			return fmt.Errorf("staged Go files or log alias each other: %s", staged)
		}
		modInfo = info
		if liveSum, err := os.Stat(filepath.Join(filepath.Dir(live), "go.sum")); err == nil && os.SameFile(info, liveSum) {
			return fmt.Errorf("staged Go file aliases the checkout's sum: %s", staged)
		}
	}
	if logInfo != nil {
		liveSum, _ := os.Stat(filepath.Join(filepath.Dir(live), "go.sum"))
		if os.SameFile(logInfo, liveInfo) || liveSum != nil && os.SameFile(logInfo, liveSum) {
			return fmt.Errorf("Go pin log aliases the checkout: %s", log)
		}
	}

	var declared []string
	toolchain := ""
	if cfg != nil {
		declared = cfg.Env
		for _, ws := range cfg.Workspaces {
			if ws.Kind == "go" && path.Clean(ws.Dir) == path.Dir(file) && ws.Toolchain != "" {
				if !goPin.MatchString(ws.Toolchain) || toolchain != "" && toolchain != ws.Toolchain {
					return fmt.Errorf("invalid or conflicting Go toolchain for %s", file)
				}
				toolchain = ws.Toolchain
			}
		}
	}
	env := stepEnv(declared).with("GOCACHE", p("go-build"), "GOMODCACHE", p("go-mod"))
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB", "GONOSUMDB", "GOPRIVATE"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	env = env.with("GOTOOLCHAIN", "local", "GOWORK", "off", "GOFLAGS", "")
	goBin, why := fetchGoBin(toolchain, env, deadline)
	if why != "" {
		return fmt.Errorf("Go pin resolution: %s", why)
	}
	code, _, timedOut := runLogged("go mod tidy", true, filepath.Dir(live), env, log, deadline-now(),
		goBin, "mod", "tidy", "-modfile="+stagedMod)
	if timedOut {
		return fmt.Errorf("Go pin resolution timed out (log: %s)", log)
	}
	if code != 0 {
		return fmt.Errorf("Go pin resolution exited %d (log: %s)", code, log)
	}
	return nil
}

// Windows package managers are often .cmd wrappers. Reject characters that
// cmd.exe can expand when it invokes the installed wrapper.
func npmWindowsPathSafe(path string) bool {
	return !strings.ContainsAny(path, "%!^&|<>()\"\r\n")
}

// Resolve only in the Gate-owned staging directory. Lifecycle scripts and
// pnpmfile hooks must never execute while preparing a consumer's lock.
func resolveNPMPins(file, work, log string, cfg *Config, deadline float64, rows []M) error {
	left := deadline - now()
	if left <= 0 {
		return fmt.Errorf("pnpm lock refresh deadline reached")
	}
	if filepath.Base(filepath.FromSlash(file)) != "pnpm-lock.yaml" {
		return fmt.Errorf("not a pnpm lockfile: %s", file)
	}
	for _, name := range []string{"package.json", "pnpm-lock.yaml"} {
		st, err := os.Lstat(filepath.Join(work, name))
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("staged %s is not a regular file", name)
		}
	}
	pnpm, err := exec.LookPath("pnpm")
	if err != nil {
		return fmt.Errorf("pnpm is not installed")
	}
	pnpm, err = filepath.Abs(pnpm)
	if err != nil {
		return fmt.Errorf("cannot resolve installed pnpm")
	}
	args := []string{pnpm}
	if runtime.GOOS == "windows" && (strings.EqualFold(filepath.Ext(pnpm), ".cmd") || strings.EqualFold(filepath.Ext(pnpm), ".bat")) {
		if !npmWindowsPathSafe(pnpm) {
			return fmt.Errorf("installed pnpm wrapper path contains shell syntax")
		}
		cmd, err := exec.LookPath("cmd.exe")
		if err != nil {
			return fmt.Errorf("cmd.exe is required to run the installed pnpm wrapper")
		}
		args = append([]string{cmd, "/d", "/c", "call"}, args...)
	}
	var declared []string
	if cfg != nil {
		declared = cfg.Env
	}
	env := stepEnv(declared).with("CI", "true", "NO_UPDATE_NOTIFIER", "1")
	install := []string{"install", "--lockfile-only", "--no-frozen-lockfile", "--ignore-scripts", "--ignore-pnpmfile"}
	code, _, timeout := runLogged("pnpm "+strings.Join(install, " "), true, work, env, log, left, append(args, install...)...)
	if timeout {
		return fmt.Errorf("pnpm lock refresh exceeded its deadline; see %s", log)
	}
	if code != 0 {
		return fmt.Errorf("pnpm lock refresh failed (exit %d); see %s", code, log)
	}
	if pending := remainingPins(filepath.Join(work, "pnpm-lock.yaml"), rows); len(pending) > 0 {
		update := append([]string{"update", "--depth", "Infinity", "--lockfile-only", "--no-save", "--ignore-scripts", "--ignore-pnpmfile"}, pending...)
		if now() >= deadline || stopping.Load() {
			return fmt.Errorf("pnpm lock refresh stopped")
		}
		code, _, timeout = runLogged("pnpm "+strings.Join(update, " "), true, work, env, log, deadline-now(), append(args, update...)...)
		if timeout || code != 0 {
			return fmt.Errorf("pnpm could not refresh indirect RightKit dependencies (exit %d)", code)
		}
	}
	return nil
}
