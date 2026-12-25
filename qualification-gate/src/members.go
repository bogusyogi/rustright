// The member registry: which checkout each local Cargo package in the machine's one build folder is built from. Cargo gives two packages of one name the same units there, so a name that moves to another checkout has its units
// taken out once, under the compile lane, before the new checkout compiles. Stage 1 reads the manifests from the commit, as text; no cargo runs to find the members, and none runs under the lane to ask for them.
package main

import (
	"fmt"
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
	found, twice := map[string]string{}, map[string]bool{}
	dir, key := cleanOrDot(ws.Dir), ""
	if tree, err := treeOf(repo, sha); err == nil { // the same files give the same names: a build asked before every step, 2 s each in RightKit
		key = strings.Join([]string{"members", repo, tree, dir}, "\x00")
	}
	if known, ok := fixedAnswers.Load(key); ok {
		return known.(map[string]string)
	}
	files, blobs, err := commitFiles(repo, sha)
	if err != nil {
		return found
	}
	reader := &blobReader{repo: repo, blobs: blobs}
	defer reader.close()
	for rel := range files {
		at := path.Dir(rel)
		if path.Base(rel) != "Cargo.toml" || dir != "." && at != dir && !strings.HasPrefix(at, dir+"/") {
			continue
		}
		text := reader.read(rel)
		if reader.err != nil {
			text, _ = readCommitFile(repo, sha, rel)
		}
		doc, err := discover.ParseTOML(text)
		if err != nil {
			continue
		}
		if pkg, _ := doc["package"].(map[string]any); pkg != nil {
			if name, _ := pkg["name"].(string); name != "" {
				twice[name], found[name] = found[name] != "", at
			}
		}
	}
	for name := range twice {
		if twice[name] {
			delete(found, name)
		}
	}
	if key != "" && reader.err == nil {
		fixedAnswers.Store(key, found)
	}
	return found
}

// claimMembers records each package as built from this checkout's folder. A repository that moved, or whose copy was built by an
// older gate, is another folder: Cargo compares file times only, and an older file with other content would pass as built. One recorded from another checkout is reassigned: its units leave the build folder first,
// once, and the record changes only when they have. Run under the compile lane. Gives why it could not, or "".
func claimMembers(rkey, folder string, members map[string]string) string {
	const lost = "a list before this one could not be read" // no package's name: whose copy was built is not known then, for any that is not listed since
	known, changed := readJSON(membersFile()), false
	if known == nil {
		if known = (M{}); exists(membersFile()) {
			known[lost] = true
		}
	}
	for name, dir := range members {
		want := M{"repo_key": rkey, "rel_dir": dir, "folder": folder}
		was, _ := known[name].(map[string]any)
		if was != nil && was["repo_key"] == rkey && was["rel_dir"] == dir && was["folder"] == folder {
			continue
		}
		if was != nil || known[lost] != nil {
			if err := evictUnits(name); err != nil {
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
	return ""
}

// evictUnits takes a package's units out of the shared build folder. Cargo 1.100 keeps each in build/<name>/<hash>,
// under the profile, and under the target triple when there is one. Registry crates and other names are left alone.
func evictUnits(name string) error {
	units, _ := filepath.Glob(filepath.Join(buildDir(), "*", "build", name, "*"))
	more, _ := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", name, "*"))
	for _, unit := range append(units, more...) {
		if err := os.RemoveAll(unit); err != nil {
			return err
		}
	}
	return nil
}
