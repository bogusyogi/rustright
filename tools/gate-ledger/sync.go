package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Gate gives a request an hour of work, and more for what it waited. A log that nothing was written to for logOver has ended, and so has a job as old as jobOver.
const logOver, jobOver = 6 * time.Hour, 48 * time.Hour

const jobsAtOnce = 200 // jobs read into one transaction

type tally struct {
	jobs, attempts, logBytes, receipts, runs, summaries, quarantined int64
	missing, parts                                                   []string
}

// syncer writes what one home has to tell. Rows and the cursor that says they were read are committed together.
type syncer struct {
	db      *sql.DB
	tx      *sql.Tx
	h       *home
	origin  int64
	own     bool
	before  time.Time // the last sync of this home
	cursors map[string]cursor
	closed  map[string]bool // jobs of a run that had ended when they were read
	sizes   map[string]readSize
	now     time.Time
	tally
}

type cursor struct {
	generation, at, size int64
	head                 string
}

func syncAll(o options, out io.Writer) error {
	homes, err := gateHomes(o.homes)
	if err != nil {
		return err
	}
	db, err := openToWrite(o.db)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, path := range homes {
		began := time.Now()
		s, err := syncHome(db, path, len(o.homes) == 0)
		if err != nil {
			return plain(o.db, err)
		}
		h := s.h
		fmt.Fprintf(out, "%s: %d jobs, %d attempts and %d bytes of logs read, %d receipts, %d runs, %d build rows, %d set aside, in %d ms (%s)\n", h.origin, s.jobs, s.attempts, s.logBytes,
			s.receipts, s.runs, s.summaries, s.quarantined, time.Since(began).Milliseconds(), strings.Join(s.parts, ", "))
		if len(s.missing) > 0 {
			fmt.Fprintf(out, "  this home has no %s\n", strings.Join(s.missing, ", "))
		}
	}
	return nil
}

// syncHome reads one home. Own says it is the home this machine's Gate writes, so that a process its records name can be looked for here.
func syncHome(db *sql.DB, path string, own bool) (*syncer, error) {
	h, err := openHome(path)
	if err != nil {
		return nil, fmt.Errorf("the Gate home %s cannot be read: %w", path, err)
	}
	defer h.root.Close()
	s := &syncer{db: db, h: h, own: own, now: time.Now(), cursors: map[string]cursor{}, sizes: map[string]readSize{}, closed: map[string]bool{}}
	if err = s.home(); err != nil && s.tx != nil {
		_ = s.tx.Rollback()
	}
	return s, err
}

func (s *syncer) home() (err error) {
	if err = s.begin(); err != nil {
		return err
	}
	at := s.now.UTC().Format(time.RFC3339)
	var before string
	if err = s.tx.QueryRow(`select coalesce(max(last_sync), '') from origin where name = ?`, s.h.origin).Scan(&before); err != nil {
		return err
	}
	s.before, _ = time.Parse(time.RFC3339, before)
	if err = s.tx.QueryRow(`insert into origin (name, home, first_sync, last_sync) values (?, ?, ?, ?) on conflict (name) do update set last_sync = excluded.last_sync returning id`,
		s.h.origin, redact(s.h.path), at, at).Scan(&s.origin); err != nil {
		return err
	}
	rows, err := s.tx.Query(`select path, generation, at, size, head from cursor where origin = ?`, s.origin)
	if err != nil {
		return err
	}
	for rows.Next() {
		var path string
		var c cursor
		if err = rows.Scan(&path, &c.generation, &c.at, &c.size, &c.head); err != nil {
			break
		}
		s.cursors[path] = c
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	ended, err := s.tx.Query(`select distinct job from run r join attempt a on a.run = r.id where r.origin = ? and r.outcome != 'unknown' and a.asked > ?`, s.origin, seconds(s.before.Add(-jobOver)))
	if err != nil {
		return err
	}
	for ended.Next() {
		var job string
		if err = ended.Scan(&job); err != nil {
			break
		}
		s.closed[job] = true
	}
	if err = errors.Join(err, ended.Err(), ended.Close()); err != nil {
		return err
	}
	last := time.Now()
	took := func(part string) {
		s.parts = append(s.parts, fmt.Sprintf("%s %d", part, time.Since(last).Milliseconds()))
		last = time.Now()
	}
	for _, part := range []struct {
		name string
		read func() error
	}{{"runs", s.readRuns}, {"build rows", s.readSummaries}, {"jobs", s.readJobs}, {"receipts", s.readReceipts}, {"results", s.readResults}} {
		if err = part.read(); err != nil {
			return err
		}
		took(part.name)
	}
	err = s.tx.Commit()
	took("commit")
	s.tx = nil
	return err
}

func (s *syncer) begin() (err error) { s.tx, err = s.db.Begin(); return err }

func (s *syncer) do(query string, args ...any) error {
	_, err := s.tx.Exec(query, args...)
	return err
}

func (s *syncer) keep(path string, c cursor) error {
	s.cursors[path] = c
	return s.do(`insert into cursor values (?, ?, ?, ?, ?, ?, ?) on conflict (origin, path) do update set generation = excluded.generation, at = excluded.at, size = excluded.size,
		head = excluded.head, parser = excluded.parser`, s.origin, path, c.generation, c.at, c.size, c.head, parserVersion)
}

// aside notes a record that cannot be read or does not agree with what is known. Neither is used.
func (s *syncer) aside(path, why string, raw []byte) error {
	done, err := s.tx.Exec(`insert into quarantine (origin, path, why, sha, seen) values (?, ?, ?, ?, ?) on conflict do nothing`, s.origin, path, cut(redact(why), 300), digest(string(raw)),
		s.now.UTC().Format(time.RFC3339))
	if err == nil {
		n, _ := done.RowsAffected()
		s.quarantined += n
	}
	return err
}

// changed gives the entries of a folder that are new or were written since they were read. Each has its cursor, to be kept once it is read.
func (s *syncer) changed(folder string, wanted func(os.DirEntry) bool) (names []string, at []cursor, err error) {
	all, err := s.h.entries(folder)
	if err != nil { // it leads out of the home, or may not be read: the rest is still of use
		return nil, nil, s.aside(folder, err.Error(), nil)
	}
	all = slices.DeleteFunc(all, func(e os.DirEntry) bool { return !wanted(e) })
	infos := make([]os.FileInfo, len(all))
	list, err := s.h.root.OpenRoot(filepath.FromSlash(folder))
	if err != nil {
		return nil, nil, s.aside(folder, err.Error(), nil)
	}
	defer list.Close()
	sideBySide(len(all), func(i int) {
		if all[i].IsDir() && runtime.GOOS == "windows" { // its list tells a folder's older time until something opens the folder
			infos[i], _ = list.Lstat(all[i].Name())
		} else if info, err := all[i].Info(); err == nil {
			infos[i] = info
		}
	})
	for i, e := range all {
		info := infos[i]
		if info == nil {
			continue // it went while this looked
		}
		c := cursor{at: info.ModTime().UnixNano()}
		if !e.IsDir() {
			c.size = info.Size()
		}
		was, known := s.cursors[folder+"/"+e.Name()]
		if known && was.at == c.at && was.size == c.size {
			continue
		}
		c.generation = was.generation + 1
		names, at = append(names, e.Name()), append(at, c)
	}
	return names, at, nil
}

// sideBySide does n things, several at a time.
func sideBySide(n int, do func(int)) {
	var wait sync.WaitGroup
	var next atomic.Int64
	for range min(n, max(2, runtime.NumCPU()/2)) {
		wait.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				do(i)
			}
		})
	}
	wait.Wait()
}

func isJSON(e os.DirEntry) bool { return e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json") }
func isDir(e os.DirEntry) bool  { return e.IsDir() }

func (s *syncer) nothing(folder string) {
	if _, err := s.h.root.Stat(folder); err != nil {
		s.missing = append(s.missing, folder)
	}
}

func or(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func outcomeOf(status string) string {
	switch status {
	case "pass", "fail", "cancelled", "refused", "changed", "not-run", "timeout":
		return status
	}
	return "unknown"
}

func (s *syncer) readRuns() error {
	s.nothing("runs")
	names, at, err := s.changed("runs", isJSON)
	if err != nil {
		return err
	}
	// A run without an end says nothing new when its process dies, so it is looked at again.
	open, err := s.tx.Query(`select run_id from run where origin = ? and outcome = 'unknown' and source = 'runs'`, s.origin)
	if err != nil {
		return err
	}
	for open.Next() {
		var id string
		if err = open.Scan(&id); err != nil {
			break
		}
		if name := id + ".json"; !slices.Contains(names, name) {
			names, at = append(names, name), append(at, s.cursors["runs/"+name])
		}
	}
	if err = errors.Join(err, open.Err(), open.Close()); err != nil {
		return err
	}
	for i, name := range names {
		path := "runs/" + name
		raw, err := s.h.read(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		dead := false
		if pid := endless(raw); s.own && pid > 0 && gone(pid) { // it may have written its end just before it went
			raw, err = s.h.read(path)
			dead = endless(raw) == pid
		}
		var r struct {
			ID         string          `json:"run_id"`
			Commit     string          `json:"commit"`
			Folder     string          `json:"folder"`
			Repo       string          `json:"repo"`
			Route      string          `json:"route"`
			State      string          `json:"state"`
			Reason     string          `json:"reason"`
			Started    string          `json:"started_at"`
			Ended      string          `json:"finished_at"`
			Workspaces json.RawMessage `json:"workspaces"`
		}
		if err = errors.Join(err, json.Unmarshal(raw, &r)); err != nil || r.ID == "" {
			if err := errors.Join(s.aside(path, fmt.Sprintf("it is no record of a run (%v)", err), raw), s.keep(path, at[i])); err != nil {
				return err
			}
			continue
		}
		var named []string
		_ = json.Unmarshal(r.Workspaces, &named)
		if r.Repo == "" {
			r.Repo = r.Folder
		}
		outcome := outcomeOf(r.State)
		if dead {
			outcome, r.Reason = "interrupted", "its process is gone, and it wrote no end"
		} else if outcome == "unknown" && r.Reason == "" {
			r.Reason = "it was started, and no end is recorded"
		}
		var id int64
		var was string
		err = s.tx.QueryRow(`select id, outcome from run where origin = ? and run_id = ?`, s.origin, r.ID).Scan(&id, &was)
		switch {
		case errors.Is(err, sql.ErrNoRows) || err == nil && was == "unknown":
			err = s.do(`insert into run (origin, run_id, repo, folder, commit_sha, route, workspaces, started, ended, outcome, reason, source) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'runs')
				on conflict (origin, run_id) do update set repo = excluded.repo, folder = excluded.folder, commit_sha = excluded.commit_sha, route = excluded.route,
				workspaces = coalesce(excluded.workspaces, workspaces), started = excluded.started, ended = excluded.ended, outcome = excluded.outcome, reason = excluded.reason, source = excluded.source`,
				s.origin, r.ID, or(repoName(r.Repo)), or(redact(r.Folder)), or(r.Commit), or(r.Route), or(strings.Join(named, " ")), or(r.Started), or(r.Ended), outcome, or(redact(r.Reason)))
			s.runs++
		case err == nil && was != outcome:
			err = s.aside(path, "the run ended as "+was+", and this says "+outcome, raw)
		}
		if err = errors.Join(err, s.keep(path, at[i])); err != nil {
			return err
		}
	}
	return nil
}

// endless is the process of a run that has no end yet, 0 when it ended or ran on another machine.
func endless(raw []byte) int {
	var r struct {
		PID   int    `json:"pid"`
		Route string `json:"route"`
		State string `json:"state"`
		Ended string `json:"finished_at"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Ended != "" || r.Route == "remote" || outcomeOf(r.State) != "unknown" {
		return 0
	}
	return r.PID
}

// gone says that no process has this number. One that has it may be another by now, so the opposite proves nothing.
func gone(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(87)) // ERROR_INVALID_PARAMETER: there is none
	}
	defer p.Release()
	return errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

func repoName(path string) string { return path[strings.LastIndexAny(path, `/\`)+1:] }

// readSummaries reads the lines added to builds.jsonl. A file that shrank or begins otherwise is a new one, read from its start: a line known already is no new row.
func (s *syncer) readSummaries() error {
	const path = "logs/builds.jsonl"
	f, err := s.h.root.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		s.missing = append(s.missing, path)
		return nil
	} else if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	was := s.cursors[path]
	head := make([]byte, 256)
	n, _ := f.ReadAt(head, 0)
	head, _, whole := bytes.Cut(head[:n], []byte("\n"))
	first := digest(string(head))
	c := was
	if !whole && n < 256 && was.size == 0 {
		return nil // its first line is still being written
	}
	if was.head != first || info.Size() < was.size {
		c = cursor{generation: was.generation + 1, head: first}
	}
	raw := make([]byte, info.Size()-c.size)
	if n, err := f.ReadAt(raw, c.size); err != nil && !errors.Is(err, io.EOF) {
		return err
	} else {
		raw = raw[:n]
	}
	end := bytes.LastIndexByte(raw, '\n') + 1 // a line that is being written is left for the next time
	for _, line := range bytes.Split(raw[:end], []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var r struct {
			At         float64  `json:"at"`
			Repo       string   `json:"repo"`
			Commit     string   `json:"commit"`
			Status     string   `json:"status"`
			Worked     *float64 `json:"worked_seconds"`
			Queued     *float64 `json:"in_line_seconds"`
			Forecast   *float64 `json:"forecast_seconds"`
			Built      *int     `json:"crates_built"`
			Reused     *int     `json:"crates_reused"`
			Workspaces string   `json:"workspaces"`
			Fault      string   `json:"machine_fault"`
		}
		if err := json.Unmarshal(line, &r); err != nil || r.At == 0 {
			if err := s.aside(path, fmt.Sprintf("a line is no build row (%v)", err), line); err != nil {
				return err
			}
			continue
		}
		done, err := s.tx.Exec(`insert into summary (origin, at, repo, commit_sha, outcome, worked_s, queued_s, forecast_s, units_compiled, units_fresh, workspaces, machine_fault, row_sha)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) on conflict do nothing`, s.origin, r.At, or(repoName(r.Repo)), or(r.Commit), outcomeOf(r.Status), r.Worked, r.Queued, r.Forecast, r.Built,
			r.Reused, or(r.Workspaces), or(redact(r.Fault)), digest(string(line)))
		if err != nil {
			return err
		}
		added, _ := done.RowsAffected()
		s.summaries += added
	}
	if c.size += int64(end); c == was {
		return nil
	}
	return s.keep(path, c)
}

var stepLog = regexp.MustCompile(`^(?:\d+-)?([a-z]+)-(\d+)\.log$`)

// stepOf is the step a log's name stands for: 01-b-2.log is b:2.
func stepOf(file string) string {
	if m := stepLog.FindStringSubmatch(file); m != nil {
		return m[1] + ":" + m[2]
	}
	return strings.TrimSuffix(file, ".log")
}

type readLog struct {
	name    string
	raw     []byte
	at      time.Time
	step    step
	sha     string
	same    bool // it is as it was read before
	trouble error
}

// readSize is what a log looked like when it was read.
type readSize struct {
	size int64
	at   float64
}

func seconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

type readJob struct {
	name string
	at   cursor
	run  string
	logs []readLog
	err  error
}

func (s *syncer) readJobs() error {
	s.nothing("jobs")
	old := "" // a job's name begins with its time: one that was over when it was read has nothing new
	if !s.before.IsZero() {
		old = fmt.Sprintf("%020d", s.before.Add(-jobOver).UnixNano())
	}
	names, at, err := s.changed("jobs", func(e os.DirEntry) bool {
		_, known := s.cursors["jobs/"+e.Name()]
		return e.IsDir() && !(known && (e.Name() < old || s.closed[e.Name()]))
	})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
	}
	open, err := s.tx.Query(`select job, log, size, ended from log_ref l indexed by log_open join attempt a on a.origin = l.origin and a.log = l.path where l.origin = ? and l.open = 1`, s.origin)
	if err != nil {
		return err
	}
	var shut []string
	for open.Next() { // its folder does not change while its last log grows
		var job, log string
		var was readSize
		if err = open.Scan(&job, &log, &was.size, &was.at); err != nil {
			break
		}
		if s.closed[job] {
			shut = append(shut, log)
			continue
		}
		s.sizes[log] = was
		if !seen[job] {
			seen[job] = true
			names, at = append(names, job), append(at, s.cursors["jobs/"+job])
		}
	}
	if err = errors.Join(err, open.Err(), open.Close()); err != nil {
		return err
	}
	for _, log := range shut {
		if err := s.do(`update log_ref set open = 0 where origin = ? and path = ?`, s.origin, log); err != nil {
			return err
		}
	}
	for from := 0; from < len(names); from += jobsAtOnce {
		upTo := min(from+jobsAtOnce, len(names))
		read := make([]readJob, upTo-from)
		sideBySide(len(read), func(i int) { read[i] = s.readJob(names[from+i], at[from+i]) })
		for i := range read {
			if err := s.storeJob(&read[i]); err != nil {
				return err
			}
		}
		if upTo < len(names) { // the first time reads thousands: what is done stays done
			if err := s.tx.Commit(); err != nil {
				return err
			}
			if err := s.begin(); err != nil {
				return err
			}
		}
	}
	return nil
}

// readJob reads the logs of a job that are new or grew. It touches no database: many run at once.
func (s *syncer) readJob(name string, at cursor) readJob {
	j := readJob{name: name, at: at}
	files, err := s.h.entries("jobs/" + name)
	if err != nil {
		j.err = err
		return j
	}
	raw, _ := s.h.read("jobs/" + name + "/run")
	j.run = strings.TrimSpace(string(raw))
	for _, e := range files {
		info, err := e.Info()
		if err != nil || !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		path := "jobs/" + name + "/" + e.Name()
		l := readLog{name: e.Name(), at: info.ModTime()}
		if was, known := s.sizes[path]; known && was == (readSize{info.Size(), seconds(l.at)}) {
			l.same = true
			j.logs = append(j.logs, l)
			continue
		}
		if l.raw, l.trouble = s.h.read(path); l.trouble == nil {
			l.sha = digest(string(l.raw))
			l.step = parseStep(l.raw)
		}
		j.logs = append(j.logs, l)
	}
	return j
}

func (s *syncer) storeJob(j *readJob) error {
	if j.err != nil {
		return s.aside("jobs/"+j.name, j.err.Error(), nil)
	}
	stamp, _, _ := strings.Cut(j.name, "-")
	ns, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return errors.Join(s.aside("jobs/"+j.name, "its name holds no time", []byte(j.name)), s.keep("jobs/"+j.name, j.at))
	}
	var run any
	if j.run != "" {
		var id int64
		if err := s.tx.QueryRow(`insert into run (origin, run_id, outcome, reason, source) values (?, ?, 'unknown', 'Gate keeps no record of this run beside its logs', 'jobs')
			on conflict (origin, run_id) do update set run_id = excluded.run_id returning id`, s.origin, j.run).Scan(&id); err != nil {
			return err
		}
		run = id
	}
	s.jobs++
	for i := range j.logs {
		l := &j.logs[i]
		path := "jobs/" + j.name + "/" + l.name
		if l.trouble != nil {
			if err := s.aside(path, l.trouble.Error(), nil); err != nil {
				return err
			}
			continue
		}
		if err := s.storeLog(j, l, path, run, float64(ns)/1e9); err != nil {
			return err
		}
	}
	return s.keep("jobs/"+j.name, j.at)
}

func (s *syncer) storeLog(j *readJob, l *readLog, path string, run any, asked float64) error {
	open := s.now.Sub(l.at) < logOver
	if l.same {
		if open {
			return nil
		}
		return s.do(`update log_ref set open = 0 where origin = ? and path = ?`, s.origin, path)
	}
	var was string
	err := s.tx.QueryRow(`select sha from log_ref where origin = ? and path = ?`, s.origin, path).Scan(&was)
	if err == nil && was == l.sha { // only its time is another
		return errors.Join(s.do(`update attempt set ended = ? where origin = ? and log = ?`, seconds(l.at), s.origin, path), s.do(`update log_ref set open = ? where origin = ? and path = ?`, open, s.origin, path))
	}
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	p := &l.step
	var id int64
	var outcome string
	err = s.tx.QueryRow(`select id, outcome from attempt where origin = ? and attempt_id = ?`, s.origin, j.name+"/"+stepOf(l.name)).Scan(&id, &outcome)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if known && outcome != "unknown" {
		return s.aside(path, "the log changed after its step had ended as "+outcome, l.raw)
	}
	if outcome == "pass" {
		p.signature, p.says, p.excerpt = "", "", ""
	}
	fresh := ""
	if len(p.fresh) > 0 {
		list := strings.Join(p.fresh, "\n")
		fresh = digest(list)
		if err := s.do(`insert into fresh_set values (?, ?) on conflict do nothing`, fresh, list); err != nil {
			return err
		}
	}
	var exit any
	if p.exit >= 0 {
		exit = p.exit
	}
	err = s.tx.QueryRow(`insert into attempt (origin, attempt_id, run, job, crate, step, phase, tool, toolchain, features, profile, asked, ended, outcome, reason, exit_code, units_compiled, units_fresh, units_dirty,
		fresh_set, signature, signature_text, excerpt, log) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unknown', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict (origin, attempt_id) do update set run = excluded.run, crate = coalesce(crate, excluded.crate), phase = excluded.phase, tool = excluded.tool, toolchain = excluded.toolchain, features = excluded.features,
		profile = excluded.profile, ended = excluded.ended, reason = excluded.reason, exit_code = excluded.exit_code, units_compiled = excluded.units_compiled, units_fresh = excluded.units_fresh,
		units_dirty = excluded.units_dirty, fresh_set = excluded.fresh_set, signature = excluded.signature, signature_text = excluded.signature_text, excerpt = excluded.excerpt, log = excluded.log
		returning id`, s.origin, j.name+"/"+stepOf(l.name), run, j.name, or(p.crate), stepOf(l.name), phaseOf(l.name, l.raw), or(p.tool), or(p.toolchain), or(p.features), or(p.profile), asked,
		seconds(l.at), or(map[bool]string{true: "one command for several crates"}[p.joint]), exit, len(p.compiled), len(p.fresh), len(p.dirty), or(fresh), or(p.signature), or(p.says), or(p.excerpt), path).Scan(&id)
	if err != nil {
		return err
	}
	if known {
		if err := s.do(`delete from unit where attempt = ?`, id); err != nil {
			return err
		}
	}
	for n, u := range append(p.compiled, p.dirty...) {
		if err := s.do(`insert into unit values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, n, u.pkg, or(u.version), or(u.source), or(u.role), or(u.features), or(u.profile), u.state, or(u.reason)); err != nil {
			return err
		}
	}
	s.attempts++
	s.logBytes += int64(len(l.raw))
	return s.do(`insert into log_ref values (?, ?, ?, ?, ?, ?, ?) on conflict (origin, path) do update set size = excluded.size, sha = excluded.sha, complete = excluded.complete, parser = excluded.parser, open = excluded.open`,
		s.origin, path, len(l.raw), l.sha, len(l.raw) == 0 || l.raw[len(l.raw)-1] == '\n', parserVersion, open)
}

// verdict gives an attempt the end that a receipt of Gate names. One that ended otherwise stands, and the receipt is set aside.
func (s *syncer) verdict(path string, raw []byte, job, step, crate, commit, tree, outcome string, seconds *float64, make bool) error {
	var id int64
	var was string
	err := s.tx.QueryRow(`select id, outcome from attempt where origin = ? and attempt_id = ?`, s.origin, job+"/"+step).Scan(&id, &was)
	if errors.Is(err, sql.ErrNoRows) {
		stamp, _, _ := strings.Cut(job, "-")
		ns, bad := strconv.ParseInt(stamp, 10, 64)
		if !make || bad != nil {
			return nil
		}
		return s.do(`insert into attempt (origin, attempt_id, job, crate, step, phase, commit_sha, tree, asked, seconds, outcome, outcome_from, reason, log) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'its log is gone', '')`,
			s.origin, job+"/"+step, job, or(crate), step, "unknown", or(commit), or(tree), float64(ns)/1e9, seconds, outcome, kindOf(path))
	} else if err != nil {
		return err
	}
	if was != "unknown" && was != outcome {
		return s.aside(path, "attempt "+job+"/"+step+" ended as "+was+", and this says "+outcome, raw)
	}
	if was == "unknown" {
		if err := s.do(`update log_ref set open = 0 where origin = ?1 and path = (select log from attempt where id = ?2)`, s.origin, id); err != nil {
			return err
		}
	}
	return s.do(`update attempt set crate = coalesce(?1, crate), commit_sha = coalesce(commit_sha, ?2), tree = coalesce(tree, ?3), seconds = coalesce(seconds, ?4), outcome = ?5, outcome_from = coalesce(outcome_from, ?6),
		signature = iif(?5 = 'pass', null, signature), signature_text = iif(?5 = 'pass', null, signature_text), excerpt = iif(?5 = 'pass', null, excerpt) where id = ?7`,
		or(crate), or(commit), or(tree), seconds, outcome, kindOf(path), id)
}

func kindOf(path string) string {
	if strings.HasPrefix(path, "cache/") {
		return "pass receipt"
	}
	return path[strings.LastIndexByte(path, '/')+1:]
}

// readReceipts reads the passes Gate stored: each names the job and the step that earned it.
func (s *syncer) readReceipts() error {
	s.nothing("cache")
	shards, at, err := s.changed("cache", func(e os.DirEntry) bool { return e.IsDir() && len(e.Name()) == 2 })
	if err != nil {
		return err
	}
	for i, shard := range shards {
		files, err := s.h.entries("cache/" + shard)
		if err != nil {
			return err
		}
		was := s.cursors["cache/"+shard]
		for _, e := range files {
			info, err := e.Info()
			if err != nil || !isJSON(e) || info.ModTime().Add(time.Minute).UnixNano() < was.at { // one may be written before the folder's last change and named after it
				continue
			}
			path := "cache/" + shard + "/" + e.Name()
			raw, err := s.h.read(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			var r struct {
				ID      string   `json:"id"`
				Job     string   `json:"job"`
				Status  string   `json:"status"`
				Commit  string   `json:"first_commit"`
				Seconds *float64 `json:"seconds"`
			}
			if err = errors.Join(err, json.Unmarshal(raw, &r)); err != nil {
				if err := s.aside(path, fmt.Sprintf("it is no receipt (%v)", err), raw); err != nil {
					return err
				}
				continue
			}
			part := strings.Split(r.ID, "/")
			if r.Job == "" || r.Status != "pass" || len(part) != 3 { // a check of the preflight, or an older kind
				continue
			}
			if err := s.verdict(path, raw, r.Job, part[2], part[1], r.Commit, "", "pass", r.Seconds, true); err != nil {
				return err
			}
			s.receipts++
		}
		if err := s.keep("cache/"+shard, at[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *syncer) readResults() error {
	s.nothing("results")
	repos, err := s.h.entries("results")
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if !repo.IsDir() {
			continue
		}
		folder := "results/" + repo.Name()
		trees, at, err := s.changed(folder, isDir)
		if err != nil {
			return err
		}
		for i, tree := range trees {
			for _, read := range []func(string, string, string) error{s.readPreflight, s.readTests, s.readBuild} {
				if err := read(folder+"/"+tree, repo.Name(), tree); err != nil {
					return err
				}
			}
			if err := s.keep(folder+"/"+tree, at[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// result reads one file of a result, false when there is none or it cannot be read.
func (s *syncer) result(path string, into any) ([]byte, bool, error) {
	raw, err := s.h.read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err = errors.Join(err, json.Unmarshal(raw, into)); err != nil {
		return nil, false, s.aside(path, fmt.Sprintf("it is no result (%v)", err), raw)
	}
	return raw, true, nil
}

// readPreflight keeps the checks that ran. Gate writes the file anew for the same source, so each version read adds what it says.
func (s *syncer) readPreflight(folder, repo, tree string) error {
	var r struct {
		Commit string `json:"commit"`
		Checks []struct {
			ID      string   `json:"id"`
			Status  string   `json:"status"`
			Cached  bool     `json:"cached"`
			Seconds *float64 `json:"seconds"`
		} `json:"checks"`
	}
	_, ok, err := s.result(folder+"/preflight.json", &r)
	if !ok || err != nil {
		return err
	}
	for _, c := range r.Checks {
		if c.Cached {
			continue
		}
		if err := s.do(`insert into preflight (origin, repo_key, tree, commit_sha, check_id, outcome, cached, seconds, seen_sha) values (?, ?, ?, ?, ?, ?, 0, ?, ?) on conflict do nothing`,
			s.origin, repo, tree, or(r.Commit), c.ID, outcomeOf(c.Status), c.Seconds, digest(fmt.Sprint(r.Commit, c.Status, number(c.Seconds)))); err != nil {
			return err
		}
	}
	return nil
}

func number(v *float64) string {
	if v == nil {
		return "unknown"
	}
	return strconv.FormatFloat(*v, 'f', 3, 64)
}

func (s *syncer) readTests(folder, _, tree string) error {
	var r struct {
		Commit   string `json:"commit"`
		Outcomes []struct {
			Log       string   `json:"log"`
			Name      string   `json:"name"`
			Status    string   `json:"status"`
			Workspace string   `json:"workspace"`
			Seconds   *float64 `json:"seconds"`
		} `json:"outcomes"`
	}
	raw, ok, err := s.result(folder+"/test.json", &r)
	if !ok || err != nil {
		return err
	}
	for _, o := range r.Outcomes {
		part := strings.Split(s.h.within(o.Log), "/")
		outcome := outcomeOf(o.Status)
		if len(part) != 3 || outcome == "unknown" || outcome == "not-run" {
			continue
		}
		if err := s.verdict(folder+"/test.json", raw, part[1], stepOf(part[2]), o.Workspace, r.Commit, tree, outcome, o.Seconds, true); err != nil {
			return err
		}
	}
	return nil
}

// readBuild finds the attempts that failed. build.json names a crate and a step but no job, so it is used only where a single attempt can be meant.
func (s *syncer) readBuild(folder, _, tree string) error {
	var r struct {
		Commit     string `json:"commit"`
		Workspaces map[string]struct {
			Steps []struct {
				Name    string   `json:"name"`
				Status  string   `json:"status"`
				Seconds *float64 `json:"seconds"`
			} `json:"steps"`
		} `json:"workspaces"`
	}
	_, ok, err := s.result(folder+"/build.json", &r)
	if !ok || err != nil {
		return err
	}
	for crate, w := range r.Workspaces {
		for _, step := range w.Steps {
			if step.Status != "fail" {
				continue
			}
			if err := s.do(`update attempt set outcome = 'fail', outcome_from = 'build.json', crate = ?1, commit_sha = ?2, tree = ?3, seconds = ?4 where id in (
				select a.id from attempt a join run r on r.id = a.run where a.origin = ?5 and a.step = ?6 and a.outcome = 'unknown' and a.signature is not null and r.commit_sha = ?2
				and coalesce(a.crate, (select crate from attempt b where b.origin = a.origin and b.job = a.job and b.crate is not null limit 1)) = ?1)
				and 1 = (select count(*) from attempt a join run r on r.id = a.run where a.origin = ?5 and a.step = ?6 and a.outcome = 'unknown' and a.signature is not null and r.commit_sha = ?2
				and coalesce(a.crate, (select crate from attempt b where b.origin = a.origin and b.job = a.job and b.crate is not null limit 1)) = ?1)`,
				crate, r.Commit, tree, step.Seconds, s.origin, step.Name); err != nil {
				return err
			}
		}
	}
	return nil
}
