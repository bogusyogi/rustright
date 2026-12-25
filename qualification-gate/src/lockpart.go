package main

import (
	"path"
	"slices"
	"strings"
)

// A Cargo.lock is one file for every crate of a workspace, and one dependency raised for one crate took the stored passes of all of them: 21 commits on 24 and
// 25 December 2026 touched the locked entries of one crate in five, and voided all (rustright#52). So a step that builds named crates is keyed on the entries those
// crates reach. Whatever is not plainly such a step keeps the whole file.

// lockEntry is one package of a lock: all that Cargo wrote of it, and the packages it names.
type lockEntry struct {
	name, version, source, checksum string
	needs                           []string
}

// readLock reads a lock as Cargo writes it. ok is false when a line is not of that form: then nothing is said of it.
func readLock(text string) (entries []lockEntry, head string, ok bool) {
	inNeeds := false
	for _, line := range splitLines(strings.ReplaceAll(text, "\r\n", "\n")) {
		line = strings.TrimSpace(line)
		key, value, pair := strings.Cut(line, " = ")
		quoted := len(value) > 1 && value[0] == '"' && value[len(value)-1] == '"'
		switch {
		case inNeeds:
			if inNeeds = line != "]"; inNeeds {
				entries[len(entries)-1].needs = append(entries[len(entries)-1].needs, strings.Trim(line, `",`))
			}
		case line == "" || strings.HasPrefix(line, "#"):
		case line == "[[package]]":
			entries = append(entries, lockEntry{})
		case len(entries) == 0 && key == "version":
			head = line
		case len(entries) == 0:
			return nil, "", false
		case line == "dependencies = [":
			inNeeds = true
		case pair && quoted:
			last, value := &entries[len(entries)-1], strings.Trim(value, `"`)
			switch key {
			case "name":
				last.name = value
			case "version":
				last.version = value
			case "source":
				last.source = value
			case "checksum":
				last.checksum = value
			default:
				return nil, "", false
			}
		default: // [metadata], [[patch.unused]], or what a later Cargo writes
			return nil, "", false
		}
	}
	return entries, head, len(entries) > 0 && !inNeeds
}

// lockPart is a digest of the entries that these crates of the repository reach, or "" when the lock does not say it without doubt.
func lockPart(text string, crates []string) string {
	entries, head, ok := readLock(text)
	byName := map[string][]int{}
	for i, e := range entries {
		byName[e.name] = append(byName[e.name], i)
	}
	// find is the entry a name stands for: "name", "name version" or "name version (source)", as short as Cargo finds clear.
	find := func(need string, own bool) (found []int) {
		parts := strings.SplitN(need, " ", 3)
		for _, i := range byName[parts[0]] {
			e := entries[i]
			if (len(parts) < 2 || e.version == parts[1]) && (len(parts) < 3 || "("+e.source+")" == parts[2]) && (!own || e.source == "") {
				found = append(found, i)
			}
		}
		return found
	}
	reached, next := map[int]bool{}, []int(nil)
	take := func(need string, own bool) bool {
		found := find(need, own)
		if len(found) == 1 && !reached[found[0]] {
			reached[found[0]], next = true, append(next, found[0])
		}
		return len(found) == 1
	}
	for _, crate := range crates {
		ok = ok && take(crate, true)
	}
	var said []string
	for len(next) > 0 && ok {
		e := entries[next[0]]
		next = next[1:]
		if slices.Contains([]string{"built", "cargo_metadata", "cargo-lock", "guppy"}, e.name) { // these read the whole lock while they build or run
			return ""
		}
		row := []string{e.name, e.version, e.source, e.checksum}
		for _, need := range e.needs {
			if ok = ok && take(need, false); ok { // by what it is, not by how it is written: another crate's second version of it makes the name longer
				to := entries[find(need, false)[0]]
				row = append(row, to.name+" "+to.version+" "+to.source)
			}
		}
		slices.Sort(row[4:])
		said = append(said, strings.Join(row, "\x00"))
	}
	if !ok || len(said) == 0 {
		return ""
	}
	slices.Sort(said)
	return "part:" + sha256Hex([]byte(head+"\n"+strings.Join(said, "\n")))
}

// cratesNamed are the crates a step builds, when it runs Cargo alone and names every one of them with -p; nil otherwise.
func cratesNamed(cmd string) (crates []string) {
	for _, part := range strings.Split(cmd, "&&") {
		runs := cargoRuns(part)
		if len(runs) == 0 && strings.HasPrefix(strings.TrimSpace(part), "set ") {
			continue
		}
		if len(runs) != 1 || !cargoCompiles[runs[0].verb] || strings.ContainsAny(part, ";|`$<>\r\n") || strings.ContainsAny(strings.TrimSpace(runs[0].before), " \t") && !strings.HasPrefix(strings.TrimSpace(runs[0].before), "TAURI_CONFIG=") {
			return nil
		}
		named := 0
		for i, arg := range runs[0].args {
			name, joined := strings.CutPrefix(arg, "--package=")
			if (arg == "-p" || arg == "--package") && i+1 < len(runs[0].args) {
				name, joined = runs[0].args[i+1], true
			}
			if joined {
				crates, named = append(crates, name), named+1
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && !slices.Contains([]string{"-p", "-r", "-q", "-v", "-vv", "-F", "-j"}, arg) {
				return nil // -pNAME, -rpNAME, -C FOLDER
			}
			if slices.Contains([]string{"--workspace", "--all", "--manifest-path", "--config", "--exclude"}, arg) || strings.HasPrefix(arg, "--manifest-path=") || strings.HasPrefix(arg, "--config=") {
				return nil
			}
		}
		if named == 0 {
			return nil
		}
	}
	return crates
}

// lockParts puts, for a step that builds named crates, their part of each Cargo.lock among its inputs in place of the whole file.
func lockParts(repo, sha, cmd string, reads []string, ids [][2]string) [][2]string {
	crates := cratesNamed(cmd)
	at := slices.IndexFunc(ids, func(id [2]string) bool { return path.Base(id[0]) == "Cargo.lock" && id[1] != "absent" })
	if crates == nil || at < 0 || readsALock(repo, sha, reads) {
		return ids
	}
	out := slices.Clone(ids)
	for i, id := range out {
		if path.Base(id[0]) == "Cargo.lock" && id[1] != "absent" {
			if text, ok := readCommitFile(repo, sha, id[0]); ok {
				if part := lockPart(text, crates); part != "" {
					out[i][1] = part
				}
			}
		}
	}
	return out
}

// readsALock is whether Rust code among these reads speaks of the lock or asks Cargo for the packages: a build script or a test can read the whole file.
func readsALock(repo, sha string, reads []string) bool {
	// Every lock has [[package]], so git ends well: an error is then an error, and not "nothing found".
	said, err := git(repo, "grep", "-lzF", "-e", "Cargo.lock", "-e", "cargo_metadata", "-e", "[[package]]", "-e", `"metadata"`, sha, "--", "*.rs", "*Cargo.lock")
	return err != nil || slices.ContainsFunc(strings.Split(said, "\x00"), func(name string) bool {
		name = strings.TrimPrefix(name, sha+":")
		if !strings.HasSuffix(name, ".rs") || !slices.ContainsFunc(reads, func(read string) bool {
			read = cleanOrDot(read)
			return read == "." || name == read || strings.HasPrefix(name, read+"/")
		}) {
			return false
		}
		text, ok := readCommitFile(repo, sha, name)
		has := func(word string) bool { return strings.Contains(text, word) }
		return !ok || has("Cargo.lock") || has("cargo_metadata") || has("[[package]]") || has(`"cargo"`) || has("CARGO") // the last two beside "metadata"
	})
}
