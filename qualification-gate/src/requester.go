package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Diagnostic labels only. Never use these for admission, ownership or signals.
// Keep arguments, paths, user names and free-form environment values out.
const uuidPattern = "[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}"
const launcherPattern = "(pid|bash|zsh|sh|fish|cmd|pwsh|powershell|python[0-9.]*|py|node|bun|pnpm|npm|make|codex|claude|pulse|prana|gate|sshd|ssh|terminal|winpty|conhost|windowsterminal|runner[.]worker|launchd|systemd)"

const hopPattern = launcherPattern + ":[1-9][0-9]{0,9}"

var sessionID = regexp.MustCompile("^" + uuidPattern + "$")
var launcher = regexp.MustCompile("^" + launcherPattern + "$")
var validRequester = regexp.MustCompile("^((codex|claude):" + uuidPattern + "|" + hopPattern + "( via " + hopPattern + "){0,4})$")

type launcherInfo struct {
	parent int
	name   string
}

func requester() string {
	if detachedID != "" {
		return requesterOf(readJSON(detachFile(detachedID)))
	}
	for _, hint := range []struct{ label, key string }{{"codex", "CODEX_THREAD_ID"}, {"claude", "CLAUDE_CODE_SESSION_ID"}} {
		if id := os.Getenv(hint.key); sessionID.MatchString(id) {
			return hint.label + ":" + id
		}
	}
	return launcherChain(os.Getppid(), launchers())
}

func launcherChain(pid int, table map[int]launcherInfo) string {
	var chain []string
	for pid > 1 && len(chain) < 5 {
		entry := table[pid]
		name := strings.TrimSuffix(strings.ToLower(entry.name), ".exe")
		if !launcher.MatchString(name) {
			name = "pid"
		}
		chain = append(chain, name+":"+strconv.Itoa(pid))
		if pid == entry.parent {
			break
		}
		pid = entry.parent
	}
	return either(len(chain) > 0, strings.Join(chain, " via "), "unknown")
}

func requesterOf(rec M) string {
	label := str(rec, "requester")
	if len(label) > 200 || !validRequester.MatchString(label) {
		return "unknown"
	}
	return label
}
