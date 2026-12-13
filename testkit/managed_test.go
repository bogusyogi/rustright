package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// G20 invokes this package directly in a verified commit copy. Prepare only
// disposable test programs here. The standalone runner supplies its own.
func prepareManaged() error {
	sha := os.Getenv("GATE_COMMIT")
	if len(sha) != 40 || os.Getenv("GATE_WORKSPACE") != "gate-journeys" {
		return fmt.Errorf("use go run ./cmd/qualify -repo .. -lanes process or the managed gate-journeys workspace")
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != sha {
		return fmt.Errorf("managed copy does not match GATE_COMMIT")
	}
	var caches map[string]string
	raw, err := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE").Output()
	if err != nil || json.Unmarshal(raw, &caches) != nil {
		return fmt.Errorf("cannot determine Go cache paths")
	}
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		if !filepath.IsAbs(caches[key]) {
			return fmt.Errorf("invalid %s", key)
		}
		if err := os.Setenv(key, caches[key]); err != nil {
			return err
		}
	}
	root, err := os.MkdirTemp("", "rr-journeys-")
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "managed process journeys:", root)
	for key, v := range map[string]string{"RR_RUN_DIR": root, "RR_LANES": "process"} {
		if err := os.Setenv(key, v); err != nil {
			return err
		}
	}
	for _, p := range []struct{ key, dir, ld string }{
		{"RR_GATE_BIN", "../qualification-gate/src", "-X main.commit=" + sha},
		{"RR_GATE_ALT_BIN", "../qualification-gate/src", "-X main.commit=" + sha + " -X main.version=9.9.9"},
		{"RR_PROBE_BIN", "cmd/probe", ""},
	} {
		path := filepath.Join(root, p.key)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", p.ld, "-o", path, ".")
		cmd.Dir, cmd.Stdout, cmd.Stderr = p.dir, os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("prepare %s: %w", p.key, err)
		}
		if err := os.Setenv(p.key, path); err != nil {
			return err
		}
	}
	return nil
}
