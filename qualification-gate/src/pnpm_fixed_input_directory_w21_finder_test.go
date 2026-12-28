package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// git ls-tree -r lists the ordinary files under a directory, not the
// directory's own mode. A directory under a fixed file name must therefore
// never be silently staged as a pnpm input.
func TestPnpmFetchRejectsDirectoriesAtFixedInputPaths(t *testing.T) {
	for _, name := range []string{"pnpm-lock.yaml", ".npmrc", "pnpm-workspace.yaml", "package.json"} {
		t.Run(name, func(t *testing.T) {
			const dir = "nested/app"
			r := newRepo(t)
			r.write(dir+"/pnpm-lock.yaml", "committed lock\n")
			r.write(dir+"/"+name, "regular selected input\n")
			r.write(dir+"/patches/nested/patch.diff", "committed patch\n")
			regular := r.commit()
			r.git("rm", "--", dir+"/"+name)
			r.write(dir+"/"+name+"/not-the-input", "an ordinary blob in the wrong tree position\n")
			bad := r.commit()

			to := t.TempDir()
			if err := pnpmLockCopy(r.dir, regular, dir, to, now()+15); err != nil {
				t.Fatalf("regular %s and nested patch must remain supported: %v", name, err)
			}
			for path, want := range map[string]string{name: "regular selected input\n", "patches/nested/patch.diff": "committed patch\n"} {
				if got := readText(filepath.Join(to, filepath.FromSlash(path))); got != want {
					t.Fatalf("staged %s = %q; want %q", path, got, want)
				}
			}

			if err := pnpmLockCopy(r.dir, bad, dir, t.TempDir(), now()+15); err == nil || !strings.Contains(err.Error(), dir+"/"+name) {
				t.Fatalf("directory at fixed input %s must be explicitly refused: %v", name, err)
			}
		})
	}
}
