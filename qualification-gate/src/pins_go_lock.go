package main

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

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
