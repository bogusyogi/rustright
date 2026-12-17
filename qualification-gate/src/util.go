// Paths, atomic files, the heartbeat and the machine budget.
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Requests, jobs and replies share the same JSON object representation.
type M = map[string]any

var subdirs = []string{"requests", "queue", "jobs", "cache", "builds", "verdicts",
	"artifacts", "logs", "state", filepath.Join("state", "testing"), filepath.Join("state", "running")}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func home() string {
	path := os.Getenv("GATE_HOME")
	if path == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			h = os.TempDir()
		}
		path = filepath.Join(h, ".simple-gate")
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func p(parts ...string) string {
	return filepath.Join(append([]string{home()}, parts...)...)
}

func ensureHome() string {
	for _, name := range subdirs {
		_ = os.MkdirAll(p(name), 0o755)
	}
	return home()
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var lastStamp atomic.Int64

// Keep sequential IDs ordered even on coarse Windows clocks.
func newID() string {
	stamp := time.Now().UnixNano()
	if last := lastStamp.Load(); stamp <= last {
		stamp = last + 1
	}
	lastStamp.Store(stamp)
	return fmt.Sprintf("%020d-%s", stamp, randomHex(3))
}

// either is the first value when the condition holds, and the second otherwise.
func either[T any](holds bool, yes, no T) T {
	if holds {
		return yes
	}
	return no
}

func readJSONInto(path string, v any) bool {
	var b []byte
	read := func() error {
		f, err := openStateFile(path)
		if err != nil {
			return err
		}
		defer f.Close()
		b, err = io.ReadAll(f)
		return err
	}
	err := settled(read)
	// On Windows a replacement can briefly look absent. Reopen the name on
	// every retry, with a short budget for paths that really are missing.
	for attempt := 0; runtime.GOOS == "windows" && attempt < 8; attempt++ {
		if err == nil && json.Valid(b) || err != nil && !os.IsNotExist(err) {
			break
		}
		time.Sleep(2 * time.Millisecond)
		err = settled(read)
	}
	return err == nil && json.Unmarshal(b, v) == nil
}

// readJSON returns nil when the file is missing, unreadable or not an object.
func readJSON(path string) M {
	var m M
	if !readJSONInto(path, &m) {
		return nil
	}
	return m
}

func encodeJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	_ = enc.Encode(v)
	return buf.Bytes()
}

// writeJSON writes a whole file or none of it.
func writeJSON(path string, v any) error { return writeBytes(path, encodeJSON(v)) }

func writeBytes(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%s", path, os.Getpid(), randomHex(3))
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	err := settled(func() error { return replaceFile(tmp, path) })
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// Retry transient sharing failures on Windows for one second. Missing files return immediately.
func settled(change func() error) (err error) {
	for attempt := 0; attempt < 20; attempt++ {
		if err = change(); err == nil || os.IsNotExist(err) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

func remove(path string) bool { return settled(func() error { return os.Remove(path) }) == nil }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// appendLine adds one line to a file in one write, making the file if need be.
func appendLine(path, line string) {
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, line)
		_ = f.Close()
	}
}

func logLine(name, message string) {
	appendLine(p("logs", name+".log"), time.Now().Format("2006-01-02T15:04:05")+" "+message)
}

func eprint(a ...any) { fmt.Fprintln(os.Stderr, a...) }

// bookkeeping marks cargo's verbose lines: kept in the log for the cache
// audit, left out of what a failure report shows.
func bookkeeping(line string) bool {
	text := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(text, "Fresh ") || strings.HasPrefix(text, "Dirty ") ||
		strings.Contains(line, " --crate-name ")
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func logTail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	start := max(0, st.Size()-64000)
	buf := make([]byte, st.Size()-start)
	n, _ := f.ReadAt(buf, start)
	var kept []string
	for _, line := range splitLines(strings.ToValidUTF8(string(buf[:n]), "�")) {
		if !bookkeeping(line) {
			kept = append(kept, line)
		}
	}
	out := strings.Join(lastN(kept, 30), "\n")
	return out[max(0, len(out)-8000):]
}

// -- the machine budget -------------------------------------------------------

// D41/R5. Only hosted Actions and native Linux may use every core.
// Self-hosted runners and WSL on the Dell remain capped at 80%.
func cloud() bool {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return os.Getenv("RUNNER_ENVIRONMENT") == "github-hosted"
	}
	return runtime.GOOS == "linux" && !strings.Contains(strings.ToLower(readText(osRelease)), "microsoft")
}

var osRelease = "/proc/sys/kernel/osrelease" // Linux's own name for itself; WSL's says "microsoft"

func coreShare() float64 { return coreShareOn(cloud()) }

func coreShareOn(inCloud bool) float64 {
	top := either(inCloud, 1.0, 0.8) // never above D41's 80% on Dell or Mac
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv("GATE_CORE_SHARE")), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		v = top
	}
	return math.Min(top, math.Max(0.05, v))
}

// jobsFor is the machine's budget: a share of the cores, 80% by default,
// rounded down so it is never more than the share. A build gets all of it.
func jobsFor(share float64, cores int) int {
	return max(1, int(float64(cores)*share))
}

func budgetNow() int { return jobsFor(coreShare(), runtime.NumCPU()) }

// memoryFloor is the share of the machine's memory that must be free before
// a job is started beside tests that are running.
const memoryFloor = 0.20

// memoryNow is (total, free) memory in MB, as the broker reads it; a test sets it.
var memoryNow = memoryMB

// unknownNeed is the share of the machine's memory a workspace never measured is taken to need: a quarter, or
// GATE_UNKNOWN_MEMORY_SHARE (the tests' workspaces are tiny and are about other things).
func unknownNeed() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("GATE_UNKNOWN_MEMORY_SHARE"), 64); err == nil && v > 0 && v <= 1 {
		return v
	}
	return 0.25
}

// Reserve 5 GB by default to protect Cargo from partial writes (Dell review 1.6).
func diskShort() string {
	floor := 5120.0
	if v, err := strconv.ParseFloat(os.Getenv("GATE_DISK_FLOOR_MB"), 64); err == nil && v >= 0 {
		floor = v
	}
	if free, ok := diskFreeMB(home()); ok && free < floor {
		return fmt.Sprintf("%.0f MB free on the disk of %s, under the floor of %.0f MB: free space, or run gate trim", free, home(), floor)
	}
	return ""
}

func memoryFile(rkey, ws string) string { return p("state", "memory", rkey, ws+".json") }

// memoryNeed is the most memory a workspace's job has been seen to add to what was in use when it started; a
// workspace never measured is taken to need a quarter of the machine (the Dell review, 1.6).
func memoryNeed(rkey, ws string, total float64) float64 {
	if grew, ok := num(readJSON(memoryFile(rkey, ws)), "grew_mb"); ok {
		return grew
	}
	return unknownNeed() * total
}

// used marks what a request relied on as used today: gate trim goes by the last use.
func used(paths ...string) bool {
	for _, path := range paths {
		_ = os.Chtimes(path, time.Now(), time.Now())
	}
	return true
}

// cargoBudget is the jobs number for the one build that runs at a time (RR-03): the machine's share of the cores.
// Cargo shares it among its own compiles. No reading lowers, delays or fails a build.
func cargoBudget() M {
	return M{"cores": runtime.NumCPU(), "budget": budgetNow(), "jobs": budgetNow()}
}

// alive: is that service running? It holds its OS lock for as long as it lives, however
// busy it is. The .alive file it writes when it starts says only that it started.
func alive(name string) bool {
	lock := p("state", name+".lock")
	return exists(lock) && lockHeld(lock)
}

// -- small helpers for JSON objects -------------------------------------------

func str(m M, key string) string {
	s, _ := m[key].(string)
	return s
}

func num(m M, key string) (float64, bool) {
	switch v := m[key].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return true
}

func copyMap(m M) M { return maps.Clone(m) }

// A path not made yet is resolved through the nearest folder above it that is (CI, 11 December: under macOS's
// /var, a link to /private/var, and a Windows short name, a compile into a folder not yet made was taken for one
// outside the gate's target folder).
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if parent := filepath.Dir(abs); parent != abs {
		return filepath.Join(realPath(parent), filepath.Base(abs))
	}
	return abs
}

func unitUseFile(name string) string { return sharedPath("unit-use", digestOf([]string{name})+".json") }
