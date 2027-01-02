// Observational only. No SQL, network, command text, diagnostic labels or build authority.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// One CLI invocation, even when several tests run concurrently. All methods accept nil.
type historyWriter struct {
	mu                                                sync.Mutex
	frames                                            chan []byte
	pending                                           []pendingHistory
	enrolling, disabled                               bool
	repoKey                                           string
	done                                              chan bool
	repos                                             map[string]string
	closed                                            bool
	terminalSeen, repairFailed                        bool
	origin, native, request, clock, route, executable string
	buildCommit                                       string
	sha, tree, config                                 string
	started                                           time.Time
	seq, lost                                         int64
	admitted                                          bool
}

var history *historyWriter
var historyID = regexp.MustCompile("^[0-9a-f]{32}$")
var historySHA = regexp.MustCompile("^([0-9a-f]{40}|[0-9a-f]{64})$")
var historyToken = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,119}$")
var historyNative = regexp.MustCompile("^[0-9]{20}-[0-9a-f]{6}$")

// Field order matches rundb.Record. Gate has no DB or module dependency on its reader.
type historyEvent struct {
	Schema          int    `json:"schema_version"`
	Producer        string `json:"producer"`
	ProducerVersion string `json:"producer_version"`
	Origin          string `json:"origin_id"`
	ID              string `json:"event_id"`
	Kind            string `json:"kind"`
	Run             string `json:"run_id"`
	Seq             int64  `json:"source_seq"`
	At              string `json:"at"`
	Outcome         string `json:"outcome,omitempty"`
	Evidence        string `json:"evidence"`
	Repo            string `json:"repo,omitempty"`
	Commit          string `json:"commit,omitempty"`
	Tree            string `json:"tree,omitempty"`
	Native          string `json:"gate_run_id"`
	Data            M      `json:"data"`
}

func historyPrivate(path string, dir bool) bool {
	s, err := os.Lstat(path)
	if err != nil || s.Mode()&os.ModeSymlink != 0 || s.IsDir() != dir || (!dir && !s.Mode().IsRegular()) {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	return err == nil && real == path && (runtime.GOOS == "windows" || s.Mode().Perm()&0077 == 0)
}

type pendingHistory struct {
	kind, outcome, repoKey, sha, tree, config string
	at                                        time.Time
	data                                      M
	seq, lost                                 int64
}

func beginHistory(route, id string, a *parsed) *historyWriter {
	if a.flag["dry-run"] {
		return nil
	}
	at := time.Now()
	if id == "" {
		id = newID()
	}
	if !historyNative.MatchString(id) {
		return nil
	}
	h := &historyWriter{native: id, route: route, started: at, enrolling: true, frames: make(chan []byte, 256), done: make(chan bool, 1)}
	ready := make(chan bool, 1)
	go func() {
		f, origin, clock, repos := openHistory(at)
		h.enroll(f != nil, origin, clock, repos)
		ready <- f != nil
		if f != nil {
			h.persist(f)
		}
	}()
	select {
	case <-time.After(50 * time.Millisecond):
		eprint("gate: history enrollment pending")
	case ok := <-ready:
		if !ok {
			return nil
		}
	}
	if detachedID == "" {
		h.emit("gate.request.queued", at, M{"received_at": historyStamp(at), "requested_count": len(a.val["workspace"]), "missing": M{"requester": "unverified", "source_snapshot": "incomplete", "branch": "not_emitted", "ci": "unverified"}}, "")
	} else {
		h.emit("gate.execution.open", at, M{"detached": true}, "")
	}
	return h
}

// Enrollment owns the transition even if the caller has already requested close.
// Never send an unvalidated event or replay a snapshot against a later checkout.
func (h *historyWriter) enroll(valid bool, origin, clock string, repos map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enrolling = false
	if !valid {
		h.disabled = true
		h.pending = nil
		h.done <- false
		return
	}
	h.origin, h.clock, h.repos = origin, clock, repos
	h.request = "gate:v1:" + origin + ":" + h.native
	if rev := gateCommit(); historySHA.MatchString(rev) {
		h.buildCommit = rev
	}
	for _, item := range h.pending {
		h.encodeFrame(item)
	}
	h.pending = nil
	if h.closed {
		close(h.frames)
	}
}

// A separate host registration pins the device bytes and allowed Gate home.
func openHistory(at time.Time) (*os.File, string, string, map[string]string) {
	user := accountHome()
	if user == "" {
		return nil, "", "", nil
	}
	base := filepath.Join(user, ".rustright", "telemetry")
	registration := filepath.Join(base, "device.json")
	pin := filepath.Join(filepath.Dir(homeFile()), "history.sha256")
	if _, err := os.Lstat(pin); os.IsNotExist(err) {
		return nil, "", "", nil
	}
	enrolled := false
	defer func() {
		if !enrolled {
			eprint("gate: history enrollment unavailable or invalid")
		}
	}()
	if !historyPrivate(base, true) || !historyPrivate(registration, false) || !historyPrivate(pin, false) {
		return nil, "", "", nil
	}
	raw, err := os.ReadFile(registration)
	if err != nil || len(raw) > 65536 || strings.TrimSpace(readText(pin)) != sha256Hex(raw) {
		return nil, "", "", nil
	}
	var reg struct {
		Origin string
		Home   string
		Schema int
		Repos  map[string]string
	}
	if json.Unmarshal(raw, &reg) != nil || reg.Schema != 1 || reg.Home != home() || !historyID.MatchString(reg.Origin) || reg.Origin == strings.Repeat("0", 32) {
		return nil, "", "", nil
	}
	day := filepath.Join(base, "journal", at.UTC().Format("2006-01-02"))
	if !historyPrivate(filepath.Dir(day), true) {
		return nil, "", "", nil
	}
	if err := os.Mkdir(day, 0700); err != nil && !os.IsExist(err) {
		return nil, "", "", nil
	}
	if !historyPrivate(day, true) {
		return nil, "", "", nil
	}
	clock := randomHex(16)
	f, err := os.OpenFile(filepath.Join(day, "live-"+clock+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, "", "", nil
	}
	enrolled = true
	return f, reg.Origin, clock, reg.Repos
}

// Only this goroutine touches the journal file. A full queue or a slow disk
// leaves a diagnostic and a sequence gap, never a different command result.
func (h *historyWriter) persist(f *os.File) {
	ok := true
	first := true
	for frame := range h.frames {
		if n, err := f.Write(frame); err != nil || n != len(frame) {
			ok = false
		}
		if first {
			first = false
			if err := f.Sync(); err != nil {
				ok = false
			}
			if exe, err := os.Executable(); err == nil {
				digest := fileDigest(exe)
				h.mu.Lock()
				h.executable = digest
				h.mu.Unlock()
			}
		}
	}
	if err := f.Sync(); err != nil {
		ok = false
	}
	if err := f.Close(); err != nil {
		ok = false
	}
	h.done <- ok
}

func historyStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func (h *historyWriter) emit(kind string, t time.Time, data M, outcome string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.disabled {
		return
	}
	h.seq++
	if kind == "gate.terminal.observed" {
		h.terminalSeen = true
	}
	item := pendingHistory{kind, outcome, h.repoKey, h.sha, h.tree, h.config, t, data, h.seq, h.lost}
	if h.enrolling {
		// Keep a slot for the final receipt if discovery fills the buffer.
		terminal := kind == "gate.terminal.observed" || kind == "gate.execution.close"
		if len(h.pending) == cap(h.frames) || (!terminal && len(h.pending) == cap(h.frames)-1) {
			h.lost++
			return
		}
		item.data = cloneHistory(data)
		h.pending = append(h.pending, item)
		return
	}
	h.encodeFrame(item)
}

func (h *historyWriter) encodeFrame(item pendingHistory) {
	kind, t, data, outcome := item.kind, item.at, item.data, item.outcome
	data["seq"], data["generation"] = item.seq, "1"
	if item.lost != 0 {
		data["lost_before"] = item.lost
	}
	data["contract_version"], data["request_id"], data["source_type"] = 1, h.request, "gate"
	data["clock_domain"], data["monotonic_ns"], data["source_precision"] = h.clock, t.Sub(h.started).Nanoseconds(), "ns"
	data["observed_utc"] = t.UTC().Format(time.RFC3339Nano)
	data["gate_version"], data["route"], data["os"], data["arch"] = version, h.route, runtime.GOOS, runtime.GOARCH
	if h.buildCommit != "" {
		data["gate_commit"] = h.buildCommit
	}
	if h.executable != "" {
		data["gate_sha256"] = h.executable
	}
	if item.config != "" {
		data["config_sha256"] = item.config
	}
	repo := ""
	if name := h.repos[item.repoKey]; item.repoKey != "" && registeredRepository.MatchString(name) && !strings.Contains(name, "..") {
		repo = name
		data["app"] = filepath.Base(name)
	}
	if data["capture_scope"] == nil {
		data["capture_scope"] = "request"
	}
	if data["missing"] == nil {
		data["missing"] = M{}
	}
	data["source_ref"] = "native/" + h.native + "/" + h.clock
	data["digest_scope"] = "native_projection_v1"
	data["source_sha256"] = digestOf(data)
	id := digestOf([]string{"gate", h.origin, str(data, "source_ref"), "1", strconv.FormatInt(item.seq, 10)})
	event := historyEvent{1, "gate", "1.0.0", h.origin, id, kind, h.request, item.seq, historyStamp(t), outcome, "observed", repo, item.sha, item.tree, h.native, data}
	line, err := json.Marshal(event)
	if err != nil || len(line) > 8190 {
		h.lost++
		return
	}
	frame := append(append([]byte{'\n'}, line...), '\n')
	select {
	case h.frames <- frame:
	default:
		h.lost++
	}
}

func (h *historyWriter) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	if !h.enrolling {
		close(h.frames)
	}
	h.mu.Unlock()
	select {
	case ok := <-h.done:
		h.mu.Lock()
		lost := h.lost
		h.mu.Unlock()
		if !ok || lost > 0 {
			eprint("gate: incomplete history journal, check local storage")
		}
	case <-time.After(150 * time.Millisecond):
		eprint("gate: history flush incomplete")
	}
}

func finishHistory(code int) {
	h := history
	if h == nil {
		return
	}
	h.mu.Lock()
	done, failed := h.terminalSeen, h.repairFailed
	h.mu.Unlock()
	if !done && failed && code != exitOK {
		t := time.Now()
		h.emit("gate.terminal.observed", t, M{"exit_code": code, "finished_at": historyStamp(t), "clock_basis": "process_monotonic", "process_ms": float64(t.Sub(h.started)) / float64(time.Millisecond), "missing": M{"receipt": "not_emitted"}}, "fail")
	} else if !done {
		h.emit("gate.execution.close", time.Now(), M{"exit_code": code, "missing": M{"receipt": "not_emitted"}}, "unknown")
	}
	h.close()
	history = nil
}

var registeredRepository = regexp.MustCompile(`^github[.]com/[a-z0-9_-]+/[a-z0-9_.-]+$`)

func historyWorkspace(id string) bool {
	return historyToken.MatchString(id) && !strings.Contains(id, "..")
}

func (h *historyWriter) snapshot(r *stageRun, requested []string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.sha, h.tree = "", ""
	if historySHA.MatchString(r.sha) {
		h.sha = r.sha
	}
	if historySHA.MatchString(r.tree) {
		h.tree = r.tree
	}
	h.config = r.cfg.digest()
	h.repoKey = r.rkey
	h.mu.Unlock()
	h.emit("gate.input.observed", time.Now(), M{"input_kind": "snapshot", "repo_key": r.rkey, "selection": "requested", "missing": M{"branch": "not_emitted", "changed_files": "not_emitted", "toolchain": "incomplete", "manifest": "incomplete"}}, "")
	for n, name := range requested {
		if r.cfg.workspace(name) != nil && historyWorkspace(name) {
			h.emit("gate.input.observed", time.Now(), M{"input_kind": "workspace", "ordinal": n, "selection": "requested", "workspace_count": len(requested), "workspace": name}, "")
			h.declarations(r.cfg.workspace(name), "requested")
		}
	}
}

func (h *historyWriter) selection(selected []*Workspace) {
	if h == nil {
		return
	}
	for i, w := range selected {
		if historyWorkspace(w.ID) {
			h.emit("gate.input.observed", time.Now(), M{"input_kind": "workspace", "selection": "effective", "ordinal": i, "workspace_count": len(selected), "workspace": w.ID}, "")
			h.declarations(w, "effective")
		}
	}
}

func (h *historyWriter) admit() {
	if h == nil {
		return
	}
	h.mu.Lock()
	first := !h.admitted
	h.admitted = true
	h.mu.Unlock()
	if first {
		h.emit("gate.run.admitted", time.Now(), M{"basis": "folder_enter"}, "")
	}
}

func (h *historyWriter) wait(lane string, lock *OsLock) func(string) {
	if h == nil {
		return func(string) {}
	}
	started := time.Now()
	occurrence := randomHex(12)
	h.emit("gate.wait.open", started, M{"lane": lane, "occurrence": occurrence}, "")
	return func(why string) {
		end := time.Now()
		if why == "" && lock != nil {
			lock.onRelease = func(t time.Time) {
				h.emit("gate.input.observed", t, M{"input_kind": "lane_release", "lane": lane, "occurrence": occurrence, "elapsed_ms": float64(t.Sub(end)) / float64(time.Millisecond)}, "")
			}
		}
		h.emit("gate.wait.close", end, M{"lane": lane, "occurrence": occurrence, "wait_ms": float64(end.Sub(started)) / float64(time.Millisecond), "acquired": why == ""}, "")
	}
}

type historySpan struct {
	h      *historyWriter
	start  time.Time
	fields M
}

func (h *historyWriter) stage(class, workspace, job string, n int) historySpan {
	if h == nil {
		return historySpan{}
	}
	if !historyToken.MatchString(class) {
		class = "other"
	}
	start := time.Now()
	data := M{"stage_id": randomHex(12), "ordinal": n, "class": class, "started_at": historyStamp(start), "capture_scope": "stage"}
	if historyWorkspace(workspace) {
		data["workspace"] = workspace
	}
	if historyNative.MatchString(job) {
		data["job_id"] = job
	}
	h.emit("gate.stage.open", start, cloneHistory(data), "")
	return historySpan{h, start, data}
}
func cloneHistory(m M) M {
	r := M{}
	for k, v := range m {
		r[k] = v
	}
	return r
}

// These are existing Gate step keys. They cannot prove a Cargo unit's effective inputs.
func (s historySpan) stepInputs(step planStep) {
	if s.h == nil {
		return
	}
	s.fields["input_sha256"] = digestOf(step.Inputs)
	s.fields["planned_cache_hit"] = step.Hit
	if step.cacheReason != "" {
		s.fields["reason"] = step.cacheReason
	}
	s.fields["expected_cache"] = "unknown"
	s.fields["input_count"] = len(step.Inputs)
	ctx := step.Extra.Context
	if len(ctx.Toolchain) > 0 {
		s.fields["toolchain_sha256"] = digestOf(ctx.Toolchain)
	}
	if len(ctx.Fingerprints) > 0 {
		s.fields["fingerprints_sha256"] = digestOf(ctx.Fingerprints)
	}
	if len(ctx.Go) > 0 {
		s.fields["go_toolchain_sha256"] = digestOf(ctx.Go)
	}
	if ctx.Cargo != "" {
		s.fields["cargo_config_sha256"] = digestOf(ctx.Cargo)
	}
	for i, input := range step.Inputs {
		kind := "declared_read"
		switch filepath.Base(input[0]) {
		case "Cargo.toml", "go.mod", "go.work":
			kind = "manifest"
		case "Cargo.lock", "go.sum", "go.work.sum":
			kind = "lockfile"
		case "rust-toolchain", "rust-toolchain.toml":
			kind = "toolchain"
		}
		// Project known blob or tree IDs only, never paths or arbitrary strings.
		_, object, blob := strings.Cut(input[1], ":")
		if !blob {
			object = input[1]
		}
		data := M{"stage_id": s.fields["stage_id"], "input_kind": kind, "selection": "effective", "ordinal": i, "path_id": digestOf(input[0]), "capture_scope": "step_input"}
		if historySHA.MatchString(object) {
			data["revision"] = object
		} else {
			data["missing"] = M{"revision": "unverified"}
		}
		s.h.emit("gate.input.observed", time.Now(), data, "")
	}
}

func (s historySpan) finish(entry M) {
	if s.h == nil {
		return
	}
	t := time.Now()
	d := s.fields
	d["finished_at"] = historyStamp(t)
	d["elapsed_ms"] = float64(t.Sub(s.start)) / float64(time.Millisecond)
	d["clock_basis"] = "logical_stage_monotonic"
	if secs, ok := num(entry, "seconds"); ok && secs >= 0 {
		d["reported_ms"] = secs * 1000
	}
	if sums := entry["sha256"]; sums != nil {
		d["result_sha256"] = digestOf(sums)
	}
	if key := str(entry, "key"); historySHA.MatchString(key) {
		d["step_key"] = key
	}
	status := str(entry, "status")
	outcome := "unknown"
	switch status {
	case "pass", "fail", "not-run", "changed", "refused", "timeout", "cancelled":
		outcome = status
	case "cached":
		d["cache"] = "hit"
	default:
		status = "unknown"
	}
	d["recorded_status"] = status
	if d["cache"] == nil {
		d["cache"] = "unknown"
	}
	s.h.emit("gate.stage.close", t, d, outcome)
}

func (h *historyWriter) terminal(id, state string, code int, rec M) {
	if h == nil || id != h.native {
		return
	}
	now := time.Now()
	d := M{"exit_code": code, "finished_at": str(rec, "finished_at"), "receipt_sha256": sha256Hex(encodeJSON(rec)), "clock_basis": "process_monotonic", "process_ms": float64(now.Sub(h.started)) / float64(time.Millisecond)}
	switch state {
	case "pass", "fail", "cancelled", "changed", "refused":
	default:
		state = "unknown"
	}
	if state == "pass" && code != exitOK {
		state = "unknown"
	}
	h.emit("gate.terminal.observed", now, d, state)
}

func (h *historyWriter) result(build, test M) {
	if h == nil {
		return
	}
	for i, doc := range []M{build, test} {
		d := M{"capture_scope": "receipt", "role": []string{"build", "test"}[i], "receipt_sha256": sha256Hex(encodeJSON(doc))}
		if id := str(build, "run_id"); historyNative.MatchString(id) {
			d["build_receipt_id"] = id
		}
		if i == 1 {
			counts := map[string]int{}
			for _, row := range objs(doc["outcomes"]) {
				counts[str(row, "status")]++
			}
			d["required"], d["passed"], d["failed"], d["unrun"] = len(objs(doc["outcomes"])), counts["pass"], counts["fail"], counts["not-run"]+counts["missing"]
			d["completed"] = counts["pass"] + counts["fail"]
			d["other"] = len(objs(doc["outcomes"])) - counts["pass"] - counts["fail"] - counts["not-run"] - counts["missing"]
		}
		h.emit("gate.artifact.observed", time.Now(), d, "")
	}
}

// Observations overlap logical stages. Never add them to stage work.
func (h *historyWriter) interval(kind, role string, start, end time.Time, data M) {
	if h == nil {
		return
	}
	data["input_kind"], data["role"] = kind, role
	data["started_at"], data["finished_at"] = historyStamp(start), historyStamp(end)
	data["elapsed_ms"] = float64(end.Sub(start)) / float64(time.Millisecond)
	h.emit("gate.input.observed", end, data, "")
}

func (h *historyWriter) preparation(job M, role string, start time.Time, status string) {
	if h == nil {
		return
	}
	data := M{"status": status}
	if id := str(job, "id"); historyNative.MatchString(id) {
		data["job_id"] = id
	}
	// Join on the native job ID. Never copy arbitrary workspace text into preparation records.
	h.interval("compile_preparation", role, start, time.Now(), data)
}
