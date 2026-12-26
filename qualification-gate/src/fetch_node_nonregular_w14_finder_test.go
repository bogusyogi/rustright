package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Node fetch must not turn recorded link bytes into a regular lock, registry
// configuration, workspace manifest or dependency patch. Construct the Git
// link entry directly so the same selected tree is testable on Windows.
func TestPnpmFetchRefusesNonRegularSelectedInputs(t *testing.T) {
	for name, contents := range map[string]string{
		".npmrc":                   "registry=https://fixture.invalid/",
		"pnpm-workspace.yaml":      "packages: []",
		"package.json":             "{}",
		"pnpm-lock.yaml":           "lockfileVersion: '9.0'",
		"patches/dependency.patch": "synthetic patch bytes",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			r.write("nested/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
			r.write("nested/"+name, contents+"\n")
			r.write("link-pointer.txt", filepath.ToSlash(filepath.Join("..", "other-registry-settings")))
			r.write("other-registry-settings", contents+"\n")
			regular := r.commit()
			pointer := r.git("rev-parse", regular+":link-pointer.txt")
			r.git("update-index", "--cacheinfo", "120000,"+pointer+",nested/"+name)
			r.git("commit", "-q", "-m", "same input as a symlink")
			linked := r.git("rev-parse", "HEAD")

			// Both selected commits are read from the same checkout.
			// In the linked commit the input records pointer bytes.
			to := t.TempDir()
			if err := pnpmLockCopy(r.dir, regular, "nested", to, now()+15); err != nil {
				t.Fatalf("regular selected input rejected: %v", err)
			}
			if got := readText(filepath.Join(to, filepath.FromSlash(name))); got != contents+"\n" {
				t.Fatalf("regular selected input copied as %q", got)
			}
			if err := pnpmLockCopy(r.dir, linked, "nested", t.TempDir(), now()+15); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("link entry %s must be explicitly refused, never copied as its link text: %v", name, err)
			}
		})
	}
}

func TestPnpmFetchRefusesLinkedPatchDirectory(t *testing.T) {
	r := newRepo(t)
	r.write("nested/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	r.write("nested/patches/version/change.patch", "committed patch\n")
	r.write("pointer", "../alternative-patches")
	regular := r.commit()
	pointer := r.git("rev-parse", regular+":pointer")
	r.git("rm", "-r", "--cached", "--", "nested/patches")
	r.git("update-index", "--add", "--cacheinfo", "120000,"+pointer+",nested/patches")
	r.git("commit", "-q", "-m", "replace patch directory with a link")
	linked := r.git("rev-parse", "HEAD")
	to := t.TempDir()
	if err := pnpmLockCopy(r.dir, regular, "nested", to, now()+15); err != nil {
		t.Fatalf("regular nested patch directory rejected: %v", err)
	}
	if got := readText(filepath.Join(to, "patches", "version", "change.patch")); got != "committed patch\n" {
		t.Fatalf("regular nested patch copied as %q", got)
	}
	if err := pnpmLockCopy(r.dir, linked, "nested", t.TempDir(), now()+15); err == nil || !strings.Contains(err.Error(), "nested/patches") {
		t.Fatalf("linked patch directory must be explicitly refused: %v", err)
	}
}
