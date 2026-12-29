package main

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveNPMPinsWithNativePnpm(t *testing.T) {
	if _, err := exec.LookPath("pnpm"); err != nil {
		t.Skip("native pnpm is unavailable")
	}
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	sum := sha512.Sum512([]byte("fixture"))
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	var registry *httptest.Server
	registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		versions := map[string][]string{"@rightkit/theme": {"0.4.0", "0.4.1"}, "other": {"1.0.0", "1.1.0"}}[name]
		if len(versions) == 0 {
			http.NotFound(w, r)
			return
		}
		rows, times := map[string]any{}, map[string]string{}
		for _, v := range versions {
			rows[v] = map[string]any{"name": name, "version": v, "dist": map[string]string{
				"integrity": integrity, "tarball": registry.URL + "/tarball/" + v + ".tgz",
			}}
			times[v] = "2020-01-01T00:00:00.000Z"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "dist-tags": map[string]string{"latest": versions[len(versions)-1]}, "versions": rows, "time": times})
	}))
	defer registry.Close()
	manifest := `{"name":"fixture","version":"1.0.0","scripts":{"postinstall":"node -e \"require('fs').writeFileSync('ran','1')\""},"dependencies":{"@rightkit/theme":"0.4.1","other":"1.0.0"}}`
	write("package.json", manifest)
	write(".npmrc", "registry="+registry.URL+"/\nstore-dir="+filepath.ToSlash(filepath.Join(dir, "store"))+"\ncache-dir="+filepath.ToSlash(filepath.Join(dir, "cache"))+"\n")
	write(".pnpmfile.cjs", "throw new Error('consumer hook executed')\n")
	lock := fmt.Sprintf(`lockfileVersion: '9.0'
settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false
importers:
  .:
    dependencies:
      '@rightkit/theme':
        specifier: 0.4.0
        version: 0.4.0
      other:
        specifier: 1.0.0
        version: 1.0.0
packages:
  '@rightkit/theme@0.4.0':
    resolution: {integrity: %s}
  other@1.0.0:
    resolution: {integrity: %s}
snapshots:
  '@rightkit/theme@0.4.0': {}
  other@1.0.0: {}
`, integrity, integrity)
	write("pnpm-lock.yaml", lock)
	if err := resolveNPMPins("pnpm-lock.yaml", dir, filepath.Join(dir, "run.log"), &Config{}, now()+60, nil); err != nil {
		t.Fatalf("native pnpm refresh: %v", err)
	}
	updated := read("pnpm-lock.yaml")
	if !strings.Contains(updated, "0.4.1") || !strings.Contains(updated, "other@1.0.0") || strings.Contains(updated, "other@1.1.0") {
		t.Fatalf("lock not refreshed narrowly:\n%s", updated)
	}
	if read("package.json") != manifest {
		t.Fatal("pnpm changed the staged manifest")
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
		t.Fatal("consumer lifecycle script ran")
	}
}

func TestResolveNPMPinsRejectsExpiredDeadline(t *testing.T) {
	if err := resolveNPMPins("pnpm-lock.yaml", t.TempDir(), filepath.Join(t.TempDir(), "run.log"), &Config{}, now()-1, nil); err == nil {
		t.Fatal("expired deadline accepted")
	}
}

func TestResolveNPMPinsDoesNotUseShellMetacharactersOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows command wrapper only")
	}
	// The installed pnpm wrapper may live under a path containing shell syntax.
	if npmWindowsPathSafe(`C:\bad%PATH%\pnpm.cmd`) || npmWindowsPathSafe(`C:\bad&name\pnpm.cmd`) {
		t.Fatal("unsafe command wrapper path accepted")
	}
}
