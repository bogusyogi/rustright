package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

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
