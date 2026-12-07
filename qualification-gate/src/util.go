// Paths, atomic files, the heartbeat and the machine budget.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// M is a JSON object. Replies, job files and results are kept as plain
// objects so they are written exactly as they are read.
type M = map[string]any

var subdirs = []string{"requests", "queue", "jobs", "cache", "builds", "verdicts",
	"artifacts", "logs", "state", "owner", "leases", "bin", filepath.Join("state", "testing"), filepath.Join("state", "running")}

const (
	heartbeatS   = 1.0
	aliveWithinS = 5.0
)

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

// newID is sortable by creation time and unique enough for one machine. The
// clock on Windows stands still for up to a few milliseconds, so two ids
// made one after the other get stamps that differ all the same.
func newID() string {
	stamp := time.Now().UnixNano()
	if last := lastStamp.Load(); stamp <= last {
		stamp = last + 1
	}
	lastStamp.Store(stamp)
	return fmt.Sprintf("%020d-%s", stamp, randomHex(3))
}

// either is the first text when the condition holds, and the second otherwise.
func either(holds bool, yes, no string) string {
	if holds {
		return yes
	}
	return no
}

// words splits a command run without a shell: words apart by spaces, a
// word with spaces in "double quotes". Nil for anything a shell would read
// differently, so that what runs is what the step list says.
func words(cmd string) []string {
	if strings.ContainsAny(cmd, "|&;<>()$`%^!*?'\n\r\t") || strings.Count(cmd, `"`)%2 != 0 {
		return nil
	}
	var out []string
	parts := strings.Split(cmd, `"`)
	for i, part := range parts {
		if i%2 == 1 {
			out = append(out, part)
		} else if i > 0 && part != "" && part[0] != ' ' || i < len(parts)-1 && part != "" && part[len(part)-1] != ' ' {
			return nil // a quote inside a word
		} else {
			out = append(out, strings.Fields(part)...)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var readFile = os.ReadFile // a test makes one read fail

func readJSONInto(path string, v any) bool {
	var b []byte
	if settled(func() (err error) { b, err = readFile(path); return }) != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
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
	err := settled(func() error { return os.Rename(tmp, path) })
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// settled reads or changes a file, trying for a second: Windows refuses to
// replace or remove a file while another process has it open to read, and to
// open one at the instant it is replaced. A missing file is not waited for.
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

func tail(path string, lines int, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	start := st.Size() - maxBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	n, _ := f.ReadAt(buf, start)
	var kept []string
	for _, line := range splitLines(strings.ToValidUTF8(string(buf[:n]), "�")) {
		if !bookkeeping(line) {
			kept = append(kept, line)
		}
	}
	if len(kept) > lines {
		kept = kept[len(kept)-lines:]
	}
	out := strings.Join(kept, "\n")
	if len(out) > 8000 {
		out = out[len(out)-8000:]
	}
	return out
}

func logTail(path string) string { return tail(path, 30, 64000) }

// -- the machine budget -------------------------------------------------------

func envNumber(name string, def float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(name)), 64)
	if err != nil {
		return def
	}
	return v
}

func coreShare() float64 {
	return math.Min(1.0, math.Max(0.05, envNumber("GATE_CORE_SHARE", 0.8)))
}

func cpuCount() int {
	if n := runtime.NumCPU(); n > 0 {
		return n
	}
	return 1
}

// jobsFor is the machine's budget: a share of the cores, 80% by default,
// rounded down so it is never more than the share. A build gets all of it.
func jobsFor(share float64, cores int) int {
	n := int(float64(cores) * share)
	if n < 1 {
		return 1
	}
	return n
}

func budgetNow() int { return jobsFor(coreShare(), cpuCount()) }

// checkSlots is how many Class A checks may run at once, across every
// request: the core budget. There is no fixed reserve: scans are short, and
// compilers are held to the budget by the token pool.
func checkSlots() int { return budgetNow() }

// memoryFloor is the share of the machine's memory that must be free before
// another job is started beside the ones running.
const memoryFloor = 0.20

// roomForAnother says whether another job may start beside those running.
// It is never asked when nothing is running: one job always may. A reading
// only ever delays the start of an additional job; it never stops, slows or
// fails one that is running.
func roomForAnother(running int) (bool, string) {
	if running >= budgetNow() {
		return false, "every core in the budget already has a job"
	}
	total, free, ok := memoryMB()
	if ok && free < memoryFloor*total {
		return false, fmt.Sprintf("%.0f MB of %.0f MB memory is free, under the %d%% kept for the jobs running", free, total, int(memoryFloor*100))
	}
	return true, ""
}

// cargoBudget is the jobs number for one build: the whole budget. When
// several jobs run, they divide it between them through the shared pool of
// tokens. Nothing about the machine is measured: no reading can lower,
// delay or fail a build.
func cargoBudget(pooled bool) M {
	cores := cpuCount()
	return M{"cores": cores, "budget": budgetNow(), "jobs": budgetNow(),
		"shared_pool": pooled}
}

// -- the heartbeat ------------------------------------------------------------

// startHeartbeat touches a file every second so clients can tell the
// service is up.
func startHeartbeat(name string) {
	path := p("state", name+".alive")
	beat := func() { _ = writeJSON(path, M{"pid": os.Getpid(), "at": now()}) }
	beat()
	go func() {
		for {
			time.Sleep(time.Duration(heartbeatS * float64(time.Second)))
			beat()
		}
	}()
}

// alive: is that service running? A recent heartbeat says yes. A stale one
// does not say no: a service too busy to write its heartbeat still holds its
// OS lock, and the lock is released only when the process is gone.
func alive(name string) bool {
	if data := readJSON(p("state", name+".alive")); data != nil {
		if at, _ := data["at"].(float64); now()-at <= aliveWithinS {
			return true
		}
	}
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

func copyMap(m M) M {
	out := M{}
	for k, v := range m {
		out[k] = v
	}
	return out
}
