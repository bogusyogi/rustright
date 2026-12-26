// Paths, atomic files, the heartbeat and the machine budget.
package main

import (
	"bytes"
	"cmp"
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
	"sync/atomic"
	"time"
)

// Requests, jobs and replies share the same JSON object representation.
type M = map[string]any

var subdirs = []string{"jobs", "cache", "builds", "artifacts", "logs", "state"}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// accountHome is this user's home as the system has it on record, whatever HOME, USERPROFILE and LOCALAPPDATA say. Each
// Claude profile sets its own, and followed there the gate kept one build folder and one compile lock per profile.
func accountHome() string {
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
var recordedHome = func() string {
	c := map[string]string{}
	raw, _ := os.ReadFile(homeFile())
	_ = json.Unmarshal(raw, &c)
	return either(filepath.IsAbs(c["home"]), c["home"], "")
}

func home() string {
	path := os.Getenv("GATE_HOME")
	if path == "" {
		path = recordedHome()
	}
	if path == "" {
		path = filepath.Join(cmp.Or(accountHome(), os.TempDir()), ".simple-gate")
	}
	abs, err := filepath.Abs(path)
	return either(err == nil, abs, path)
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
	stamp := max(time.Now().UnixNano(), lastStamp.Load()+1)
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

func readJSONInto(path string, v any) []byte {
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
	return either(err == nil && json.Unmarshal(b, v) == nil, b, nil)
}

// readState exposes only complete typed decodes, never the Unmarshal destination on an error.
func readState[T any](path string) (zero T) {
	var value T
	complete := readJSONInto(path, &value) != nil
	return either(complete, value, zero)
}

func readJSON(path string) M { return readState[M](path) }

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

func writeBytes(path string, raw []byte, readback ...func(string) string) error {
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
	} else if len(readback) > 0 && readback[0](path) != sha256Hex(raw) {
		err = fmt.Errorf("cannot verify exact persisted receipt %s", path)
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

// bookkeeping marks cargo's verbose lines: kept in the log for the cache audit, left out of what a failure report shows.
func bookkeeping(line string) bool {
	text := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(text, "Fresh ") || strings.HasPrefix(text, "Dirty ") ||
		strings.Contains(line, " --crate-name ")
}

func jsonItems[T any](v any) (out []T) {
	items, _ := v.([]any)
	for _, item := range items {
		if value, ok := item.(T); ok {
			out = append(out, value)
		}
	}
	return out
}

// strs is a JSON list of strings as Go has it.
func strs(v any) []string { return jsonItems[string](v) }

func splitLines(text string) []string {
	if text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"); text == "" {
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
	kept := slices.DeleteFunc(splitLines(strings.ToValidUTF8(string(text[:n]), "�")), bookkeeping)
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
	shared, _ := sharedRoot() // builds write to both, which may be on two disks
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
	resolved, err := filepath.EvalSymlinks(abs)
	return either(err == nil, resolved, abs)
}
