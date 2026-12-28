package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// For annotated release tags the peeled object is the commit. The hash before
// the unpeeled ref names the tag itself and cannot be used in a resolved lock.
var publishedTag = regexp.MustCompile("([0-9a-f]{40}) refs/tags/v?((?:trw-)?[0-9]+[.][0-9]+[.][0-9]+[0-9A-Za-z.+-]*)(\\^\\{\\})?[\\n\\x00]")

func tagCommits(raw []byte) map[string]string {
	commits := map[string]string{}
	for _, m := range publishedTag.FindAllStringSubmatch(string(raw), -1) {
		if m[3] != "" || commits[m[2]] == "" {
			commits[m[2]] = m[1]
		}
	}
	return commits
}

// RightKit publishes its Tauri patch independently of the unprefixed
// Swift/FFI releases. Both series can appear in a single consumer.
func gitTagNumber(s string) string {
	if strings.HasPrefix(s, "trw-") {
		return strings.TrimPrefix(s, "trw-")
	}
	return strings.TrimPrefix(s, "v")
}

func rightKitGitTag(source string) (string, string, bool) {
	url, tail, tagged := strings.Cut(source, "?tag=")
	tag, rev, hash := strings.Cut(tail, "#")
	origin, ok := swiftSource(strings.TrimPrefix(url, "git+"))
	return origin, tag, ok && strings.HasPrefix(url, "git+") && tagged && hash && len(rev) == 40 && fullRevision.MatchString(rev) && wholeVer.MatchString(gitTagNumber(tag))
}

// A SwiftPM v2/v3 pin must move both the release and its actual commit.
// Preserve all other packages and leave unknown formats untouched.
func refreshSwiftLock(text string, rows []M) (string, error) {
	var doc struct {
		Version int
		Pins    []struct {
			Identity, Location string
			State              json.RawMessage
		}
	}
	if len(rows) != 1 || json.Unmarshal([]byte(text), &doc) != nil || doc.Version < 2 || doc.Version > 3 {
		return text, fmt.Errorf("unsupported or ambiguous Swift resolution")
	}
	release, rev := str(rows[0], "latest"), str(rows[0], "latest_revision")
	if !wholeVer.MatchString(release) || len(rev) != 40 || !fullRevision.MatchString(rev) {
		return text, fmt.Errorf("no verified release tag commit")
	}
	for _, item := range doc.Pins {
		if !strings.EqualFold(item.Identity, "rightkit") {
			continue
		}
		if _, ok := swiftSource(item.Location); !ok {
			return text, fmt.Errorf("unverified package repository")
		}
		raw := string(item.State)
		state, err := npmDocument(raw)
		if err != nil || len(state.fields) != 2 || strings.Count(text, raw) != 1 {
			return text, fmt.Errorf("ambiguous Swift resolution state")
		}
		updated := raw
		for j := len(state.fields) - 1; j >= 0; j-- {
			entry := state.fields[j]
			value, ok := entry.val.value.(string)
			if !ok {
				return text, fmt.Errorf("invalid Swift resolution")
			}
			var next string
			switch entry.key {
			case "version":
				if value != str(rows[0], "locked") {
					return text, fmt.Errorf("version changed during refresh")
				}
				next = release
			case "revision":
				next = rev
			default:
				return text, fmt.Errorf("not a release-tagged Swift dependency")
			}
			updated = updated[:entry.val.start] + strconv.Quote(next) + updated[entry.val.end:]
		}
		return strings.Replace(text, raw, updated, 1), nil
	}
	return text, fmt.Errorf("missing Swift resolution")
}
