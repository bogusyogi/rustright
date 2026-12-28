package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// pnpm 12.15+ accepts local settings includes, and pnpm's fetch guidance
// requires the staged workspace to contain every explicitly included file.
func TestPnpmFetchStagesOnlyTheSelectedCommittedLocalSettingIncludes(t *testing.T) {
	const root = "web"
	r := newRepo(t)
	r.write(root+"/pnpm-lock.yaml", "fixture lock\n")
	r.write(root+"/pnpm-workspace.yaml", "packages: []\n")
	r.write(root+"/patches/nested/example.patch", "fixture patch\n")
	r.write(root+"/config/sibling.yaml", "unrelated: true\n")
	inline := r.commit()
	r.write(root+"/pnpm-workspace.yaml", "packages: []\ninclude:\n  ./config/dependency-settings.yaml: [minimumReleaseAge]\n")
	r.write(root+"/config/dependency-settings.yaml", "minimumReleaseAge: 1440\n")
	included := r.commit()

	// A live edit must not replace the reviewed bytes in a synthetic fetch.
	r.write(root+"/config/dependency-settings.yaml", "minimumReleaseAge: 0\n")
	r.write(root+"/config/live-only.yaml", "unrelated: true\n")
	for _, tc := range []struct {
		sha         string
		wantInclude bool
	}{{inline, false}, {included, true}} {
		to := t.TempDir()
		if err := pnpmLockCopy(r.dir, tc.sha, root, to, now()+20); err != nil {
			t.Fatalf("valid committed workspace snapshot must stage: %v", err)
		}
		if got := readText(filepath.Join(to, "patches", "nested", "example.patch")); got != "fixture patch\n" {
			t.Fatalf("normal selected patch is no longer staged: %q", got)
		}
		got := readText(filepath.Join(to, "config", "dependency-settings.yaml"))
		if got != either(tc.wantInclude, "minimumReleaseAge: 1440\n", "") {
			t.Fatalf("must stage the selected settings dependency only when included and from selected Git bytes; got %q", got)
		}
		for _, name := range []string{"live-only.yaml", "sibling.yaml"} {
			if exists(filepath.Join(to, "config", name)) {
				t.Fatalf("unrelated settings were staged: %s", name)
			}
		}
	}

	r.git("rm", "-f", "--", root+"/config/dependency-settings.yaml")
	r.git("commit", "-q", "-m", "include without its required file")
	missing := r.git("rev-parse", "HEAD")
	if err := pnpmLockCopy(r.dir, missing, root, t.TempDir(), now()+20); err == nil || !strings.Contains(err.Error(), "config/dependency-settings.yaml") {
		t.Fatalf("missing commit-scoped include must be named and refused: %v", err)
	}
}
