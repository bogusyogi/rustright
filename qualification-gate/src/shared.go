package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The compile lane, intermediate files and their ownership records have the
// same account-wide scope. Changing GATE_HOME cannot choose a second copy.
func sharedPath(parts ...string) string {
	dir, err := sharedCacheRoot()
	if err != nil {
		// Shared operations refuse before using this value. An omitted check
		// still cannot turn missing account identity into a shared /tmp store.
		dir = os.DevNull
	}
	return filepath.Join(append([]string{dir, "RustRight"}, parts...)...)
}

func sharedCacheRoot() (string, error) {
	dir, err := os.UserCacheDir()
	if err == nil && filepath.IsAbs(dir) {
		return dir, nil
	}
	if user, homeErr := os.UserHomeDir(); homeErr == nil && filepath.IsAbs(user) {
		return filepath.Join(user, ".cache"), nil
	}
	return "", fmt.Errorf("the account has no absolute cache or home directory; cannot choose its shared compiler directory")
}

func sharedRetentionLock() string { return sharedPath("maintenance.lock") }
func sharedUseDir() string        { return sharedPath("active-users") }

// A job keeps its usage pin through its tests, which run outside the compile
// lane and can still read shared units. A short maintenance lock makes pin
// creation atomic with trim's idle check. It never serializes the jobs' work.
// The OS releases the pin if the runner dies; trim removes abandoned files.
func pinSharedBuild(job M) (*OsLock, string) {
	if _, err := sharedCacheRoot(); err != nil {
		return nil, err.Error()
	}
	maintenance := &OsLock{path: sharedRetentionLock()}
	if why := takeJobLock(maintenance, job, "the shared build retention lock", 100*time.Millisecond); why != "" {
		return nil, why
	}
	defer maintenance.release()
	key := digestOf([]string{home(), str(job, "id")})
	pin := &OsLock{path: filepath.Join(sharedUseDir(), key+".lock")}
	if !pin.acquire() {
		return nil, "could not own the shared build usage pin; another runner owns this job or its account cache is not writable"
	}
	return pin, ""
}

// Call with sharedRetentionLock held. An unreadable pin is busy, never evidence
// of idleness. No PID is trusted and no stale numeric PID is killed.
func sharedBuildIdle() string {
	entries, err := os.ReadDir(sharedUseDir())
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		return "cannot read shared build users: " + err.Error()
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".lock") {
			return "the shared build usage directory contains an unrecognized entry"
		}
		pin := &OsLock{path: filepath.Join(sharedUseDir(), entry.Name())}
		if !pin.acquire() {
			return "another gate home has a job building or testing with the shared compiler directory"
		}
		pin.release()
		if err := os.Remove(pin.path); err != nil && !os.IsNotExist(err) {
			return "cannot retire an unused shared build pin: " + err.Error()
		}
	}
	return ""
}

// paths is an operational query, not a product stage. Cache integrations ask
// the engine for its paths instead of copying platform-specific formulas.
func cmdPaths(args []string) int {
	if len(args) != 0 && (len(args) != 1 || args[0] != "--json") {
		eprint("usage: gate paths [--json]")
		return exitUsage
	}
	if _, err := sharedCacheRoot(); err != nil {
		eprint("gate: " + err.Error())
		return exitFailed
	}
	paths := M{
		"home": home(), "build_dir": buildDir(), "shared_root": sharedPath(),
		"cache_dir": p("cache"), "artifacts_dir": p("artifacts"), "builds_dir": p("builds"),
		"local_identities_file": identitiesFile(), "unit_use_dir": sharedPath("unit-use"),
		"compile_lane_lock": laneLock().path, "shared_retention_lock": sharedRetentionLock(),
		"shared_usage_dir":       sharedUseDir(),
		"toolchain_requests_dir": sharedPath("toolchains"),
	}
	if root, err := rustupLocation(stepEnv(nil).list()); err == nil {
		paths["rustup_home"], paths["rustup_install_lock"] = root, filepath.Join(root, ".rustright-install.lock")
	}
	if len(args) == 1 {
		printJSON(paths)
	} else {
		for _, key := range []string{"home", "build_dir", "cache_dir", "artifacts_dir", "builds_dir", "local_identities_file", "unit_use_dir", "compile_lane_lock"} {
			fmt.Printf("%s: %s\n", key, paths[key])
		}
	}
	return exitOK
}
