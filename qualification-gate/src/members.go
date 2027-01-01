// The machine-wide registry tracks the checkout that supplied each local Cargo package.
package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gate/internal/discover"
)

func membersFile() string { return sharedPath("members.json") }

// packageMembers is the package name of each Cargo.toml the commit has inside the workspace's folder, with the folder it is in, relative to the repository; not to be changed. A name two
// manifests give is left out: Cargo refuses it in one workspace, and a fixture's copy of a crate would otherwise move the real one back and forth.
func packageMembers(repo, sha string, ws *Workspace) map[string]string {
	tree, err := treeOf(repo, sha)
	if err != nil {
		tree = ""
	}
	return membersAt(repo, sha, tree, ws, false)
}

func warmMembers(repo, sha, tree, expected string, ws *Workspace) bool {
	if !historySHA.MatchString(sha) || !historySHA.MatchString(tree) || tree != expected || len(sha) != len(tree) {
		return false
	}
	return membersAt(repo, tree, tree, ws, true) != nil
}

// Only immutable manifest reads may run early. The normal locked lookup resolves
// the commit again and consumes the result only under the exact same tree key.
func membersAt(repo, sha, tree string, ws *Workspace, warming bool) map[string]string {
	found := map[string]string{}
	dir, key := cleanOrDot(ws.Dir), ""
	if tree != "" { // the same files give the same names: a build asked before every step, 2 s each in RightKit
		key = strings.Join([]string{"members", repo, tree, dir}, "\x00")
	}
	if known, ok := fixedAnswers.Load(key); ok {
		return known.(map[string]string)
	}
	files, blobs, err := commitFiles(repo, sha)
	if err != nil {
		if warming {
			return nil
		}
		return found
	}
	reader := &blobReader{repo: repo, blobs: blobs}
	defer reader.close()
	complete := true
	for rel := range files {
		at := path.Dir(rel)
		if path.Base(rel) != "Cargo.toml" || dir != "." && at != dir && !strings.HasPrefix(at, dir+"/") {
			continue
		}
		text := reader.read(rel)
		if reader.err != nil {
			if warming {
				return nil
			}
			text, _ = readCommitFile(repo, sha, rel)
		}
		doc, err := discover.ParseTOML(text)
		if err != nil {
			// Preserve the locked best-effort answer for this call only.
			complete = false
			if warming {
				return nil
			}
			continue
		}
		pkg, _ := doc["package"].(map[string]any)
		if name, _ := pkg["name"].(string); name != "" {
			_, seen := found[name]
			found[name] = either(seen, "", at) // the empty string cannot be a directory from path.Dir
		}
	}
	maps.DeleteFunc(found, func(_, dir string) bool { return dir == "" })
	if key != "" && complete && reader.err == nil {
		fixedAnswers.Store(key, found)
	}
	return found
}

// The compile lane protects registration. Each run keeps its own native lock
// through the tests, including across Gate homes. A dead process loses its lock.
func usersOf(folder string) string { return sharedPath("member-users", sha256Hex([]byte(folder))) }

func membersInUse(folder string) bool {
	root := usersOf(folder)
	files, err := os.ReadDir(root)
	if err != nil {
		return !os.IsNotExist(err)
	}
	for _, f := range files {
		file := filepath.Join(root, f.Name())
		if held != nil && held.units != nil && file == held.units.path {
			continue
		}
		if lockHeld(file) {
			return true
		}
		remove(file)
	}
	return false
}

// Cargo compares file times. Evict old units before handing the name to a different checkout.
func claimMembers(rkey, folder string, members map[string]string) string {
	known, changed := readJSON(membersFile()), false
	if known == nil {
		known = M{}
	}
	for name, dir := range members {
		want := M{"repo_key": rkey, "rel_dir": dir, "folder": folder}
		was, _ := known[name].(map[string]any)
		if was != nil && was["repo_key"] == rkey && was["rel_dir"] == dir && was["folder"] == folder {
			continue
		}
		if was != nil {
			if err := evictUnits(name, str(was, "folder")); err != nil {
				return fmt.Sprintf("member-clash: %s moved from %v %v to %s %s, and its old units could not be removed: %v", name, was["repo_key"], was["rel_dir"], rkey, dir, err)
			}
		}
		known[name], changed = want, true
	}
	if changed {
		if err := writeJSON(membersFile(), known); err != nil {
			return "could not record the local packages: " + err.Error()
		}
	}
	if len(members) > 0 && held != nil && held.on && held.units == nil {
		use := &OsLock{path: filepath.Join(usersOf(folder), newID()+".lock")}
		if !acquireSoon(use) {
			return "could not protect the local packages during tests"
		}
		held.units = use
	}
	return ""
}

// evictUnits takes a package's units out of the shared build folder. Cargo 1.100 keeps each in build/<name>/<hash>,
// under the profile, and under the target triple when there is one. Registry crates and other names are left alone.
func evictUnits(name, folder string) error {
	units, _ := filepath.Glob(filepath.Join(buildDir(), "*", "build", name, "*"))
	more, _ := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", name, "*"))
	if len(units)+len(more) > 0 && membersInUse(folder) {
		return fmt.Errorf("still in use by another build; retry after its tests finish")
	}
	for _, unit := range append(units, more...) {
		if err := os.RemoveAll(unit); err != nil {
			return err
		}
	}
	return nil
}
