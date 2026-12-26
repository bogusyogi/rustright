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
	"math"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Requests, jobs and replies share the same JSON object representation.
type M = map[string]any

var subdirs = []string{"jobs", "cache", "builds", "artifacts", "logs", "state"}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// accountHome is this user's home as the system has it on record, whatever HOME, USERPROFILE and LOCALAPPDATA say. Each
// Claude profile sets its own, and followed there the gate kept one build folder and one compile lock per profile.
var accountHome = currentAccountHome // a variable so a test can have no account home (P265, 26 December 2026)

func currentAccountHome() string {
	if u, err := user.Current(); err == nil && filepath.IsAbs(u.HomeDir) {
		return u.HomeDir
	}
	return ""
}

// homeFile is the account's one record of the gate's home, read by every copy of the gate.
func homeFile() string {
	at := map[string]string{"darwin": "Library/RustRight", "windows": "AppData/Local/RustRight"}[runtime.GOOS]
	return filepath.Join(accountHome(), filepath.FromSlash(either(at != "", at, ".cache/RustRight")), "config.json")
}

// recordedHome is the home that file names, "" when it names none.
func recordedHome() string {
	if accountHome() == "" { // no account home: the file would be read from this folder (P048, 26 December 2026)
		return ""
	}
	c := map[string]string{}
	raw, _ := readHomeRecord(homeFile())
	_ = json.Unmarshal(raw, &c)
	return either(filepath.IsAbs(c["home"]), c["home"], "")
}

// readHomeRecord reads the account's record of the gate's home; a test counts its reads through it (P187, 26 December 2026).
var readHomeRecord = os.ReadFile

// homeMemo is the home for one GATE_HOME and account: home() is asked at every path, and the record is read once for each such pair (P187, 26 December 2026).
var homeMemo struct {
	sync.Mutex
	key, value string
}

// home is the gate's folder. With no account home, a hosted runner keeps its temporary folder and anywhere else it is under os.DevNull,
// which no run can write: the CLI refuses first, in accountProblem (P048, 26 December 2026).
func home() string {
	key := os.Getenv("GATE_HOME") + "\x00" + accountHome()
	homeMemo.Lock()
	defer homeMemo.Unlock()
	if homeMemo.value != "" && homeMemo.key == key {
		return homeMemo.value
	}
	path := os.Getenv("GATE_HOME")
	if path == "" {
		if path = recordedHome(); path == "" { // read once here: either() evaluates both of its arguments
			path = filepath.Join(either(accountHome() != "", accountHome(), either(onGitHub(), os.TempDir(), os.DevNull)), ".simple-gate")
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	homeMemo.key, homeMemo.value = key, path
	return path
}

// accountProblem is why the gate cannot name a home, or "": the account has no home folder, GATE_HOME is unset and this is no hosted runner.
// Only then the gate refuses; the shared folder comes from the account, so any other HOME still runs (P265, 26 December 2026).
func accountProblem() string {
	if onGitHub() || os.Getenv("GATE_HOME") != "" || accountHome() != "" {
		return ""
	}
	return "the account has no home folder on record: set GATE_HOME to a folder on this machine and run again"
}

// accountNote is the one line that says where the gate keeps its stored passes and runs when HOME (USERPROFILE on Windows) is not the
// account's home, or "". A set GATE_HOME and hosted runners say nothing (P265, 26 December 2026).
func accountNote() string {
	account := accountHome()
	name := either(runtime.GOOS == "windows", "USERPROFILE", "HOME")
	profile := os.Getenv(name)
	if onGitHub() || os.Getenv("GATE_HOME") != "" || account == "" || filepath.Clean(profile) == filepath.Clean(account) {
		return ""
	}
	return fmt.Sprintf("gate: %s is %s, the account's home is %s: stored passes and runs are kept in %s", name, profile, account, home())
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

// now is the wall clock in seconds, as the stamps of records have it; a test replaces it (six1, 3).
var now = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }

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
	// On Windows a replacement can briefly look absent. Reopen the name on every retry, with a short budget for paths that really are missing.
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

// syncFileB makes the bytes of a file reach the disk before the file takes the name it is read by; a test replaces it (P042, 26 December 2026).
var syncFileB = func(f *os.File) error { return f.Sync() }

// syncDirB makes a rename in a folder reach the disk. Windows cannot open a folder to sync it. A test replaces it (attack 22, 2).
var syncDirB = func(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func writeBytes(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%s", path, os.Getpid(), randomHex(3))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = syncFileB(f) // before the rename: after a power loss the name cannot lead to a half-written file (P042)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = settled(func() error { return replaceFile(tmp, path) })
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// The new bytes are in place, and a reader sees them. A folder that cannot be synced only means they may not survive a power loss; then the
	// name still leads to a whole file, the old one or this one, so the write stands and the loss is said (attack 22, 2).
	if serr := syncDirB(filepath.Dir(path)); serr != nil {
		eprint("gate: " + path + " is written, but its folder could not be synced: " + serr.Error() + "; it may not survive a power loss")
	}
	return nil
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

// removeRecord removes a stored record and says whether it is gone: a record that is not there is gone already (P041).
func removeRecord(path string) bool {
	err := settled(func() error { return os.Remove(path) })
	return err == nil || os.IsNotExist(err)
}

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
// appendLine adds a line to a file, making its folder first. A line that cannot be written is said once for its file, and stops
// nothing (P255, 26 December 2026).
var appendSaid sync.Map // the files whose failed line was already said

func appendLine(path, line string) {
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, err = fmt.Fprintln(f, line)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		if _, seen := appendSaid.LoadOrStore(path, true); !seen {
			eprint(fmt.Sprintf("gate: could not write %s: %v; later lines to it are tried again", path, err))
		}
	}
}

func logLine(name, message string) {
	appendLine(p("logs", name+".log"), time.Now().Format("2006-01-02T15:04:05")+" "+message)
}

func eprint(a ...any) { fmt.Fprintln(os.Stderr, a...) }

// bookkeeping marks cargo's verbose lines: kept in the log for the cache audit, left out of what a failure report shows.
func bookkeeping(line string) bool {
	text := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(text, "Fresh ") || strings.HasPrefix(text, "Dirty ") ||
		strings.Contains(line, " --crate-name ")
}

// strs is a JSON list of strings as Go has it.
func strs(v any) (out []string) {
	items, _ := v.([]any)
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func logTail(path string) string { return logPart(path, 0, 30, 8000) }

// logPart is the last lines of a log from a byte of it on, at most so many and so long.
func logPart(path string, from int64, lines, most int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	end, _ := f.Seek(0, io.SeekEnd)
	text := make([]byte, max(0, min(end-from, 64000)))
	n, _ := f.ReadAt(text, end-int64(len(text)))
	var kept []string
	for _, line := range splitLines(strings.ToValidUTF8(string(text[:n]), "�")) {
		if !bookkeeping(line) {
			kept = append(kept, line)
		}
	}
	out := strings.Join(lastN(kept, lines), "\n")
	return out[max(0, len(out)-most):]
}

// jobsFor is the cores the gate uses: 80% of them, rounded down and never fewer than one; every core on a hosted
// Linux runner, which is the job's alone.
func jobsFor(cores int, hosted bool) int { return either(hosted, cores, max(1, cores*8/10)) }

func budgetNow() int {
	return jobsFor(runtime.NumCPU(), runtime.GOOS == "linux" && os.Getenv("GITHUB_ACTIONS") == "true")
}

// Reserve 5 GB by default to protect Cargo from partial writes (Dell review 1.6).
func diskShort() string {
	floor := 5120.0
	if v, err := strconv.ParseFloat(os.Getenv("GATE_DISK_FLOOR_MB"), 64); err == nil && v >= 0 {
		floor = v
	}
	shared, err := sharedRoot() // builds write to both, which may be on two disks
	if err != nil {             // the fixed disk is away: named, not passed over (P265, 26 December 2026)
		return err.Error()
	}
	for _, place := range []string{home(), shared} {
		if free, ok := diskFreeMB(place); ok && free < floor {
			return fmt.Sprintf("%.0f MB free on the disk of %s, under the floor of %.0f MB: free space and run again", free, place, floor)
		}
	}
	return ""
}

// used marks what a request relied on as used today: gate trim goes by the last use.
func used(paths ...string) bool {
	for _, path := range paths {
		_ = os.Chtimes(path, time.Now(), time.Now())
	}
	return true
}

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

func truthy(v any) bool { return !slices.Contains([]any{nil, false, "", 0.0, 0}, v) }

// A path not made yet is resolved through the nearest folder above it that is (CI, 11 December: under macOS's /var, a link to /private/var, and a Windows short name, a
// compile into a folder not yet made was taken for one outside the gate's target folder).
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil && runtime.GOOS != "windows" {
		return resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if parent := filepath.Dir(abs); parent != abs {
		abs = filepath.Join(realPath(parent), filepath.Base(abs))
	}
	// Go's EvalSymlinks does not follow a Windows junction, and that is what leads a Claude profile's .cargo and .rustup to the account's.
	if to, err := os.Readlink(abs); err == nil && runtime.GOOS == "windows" && filepath.IsAbs(to) && exists(abs) {
		return realPath(to)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}
