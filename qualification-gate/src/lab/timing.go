package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// One row per timed window, in the same order as the lab. A queue event
// can submit multiple commits inside one gate window.
type window struct {
	Seed                   int64
	Event                  int
	Scenario, Side         string
	Millis                 float64
	Requests               []submission
	HarnessWaitMillis      float64
	BusyMillis             float64
	Jobs                   []jobTime
	Git                    map[string]gitTime
	ReferenceGitWallMillis float64
	ReferenceCommandMillis float64
	from, until            time.Time
}

type submission struct {
	// In resident mode this ends at acceptance. One-shot CI waits for completion.
	Resident      bool
	Status        string
	ElapsedMillis float64
	ClassAMillis  *float64
}

func (l *lab) submitted(start time.Time, reply map[string]any) {
	if !l.timing {
		return
	}
	r := submission{Resident: l.resident, Status: str(reply, "status"), ElapsedMillis: milliseconds(time.Since(start).Seconds())}
	if a, ok := reply["class_a"].(map[string]any); ok {
		if s, ok := a["seconds"].(float64); ok {
			v := milliseconds(s)
			r.ClassAMillis = &v
		}
	}
	l.pending = append(l.pending, r)
}

type jobTime struct {
	Workspace, Status      string
	QueueMillis            *float64
	StartMillis, EndMillis float64
	Commands               []commandTime
}
type commandTime struct {
	Name, Status string
	Millis       float64
}
type gitTime struct {
	Starts, Exits int
	InsideMillis  float64
}

func milliseconds(seconds float64) float64 { return math.Round(seconds*1e6) / 1000 }
func epoch(t time.Time) float64            { return float64(t.UnixNano()) / 1e9 }

func (l *lab) traceEnv(side string) []string {
	if !l.timing {
		return nil
	}
	return []string{"GIT_TRACE2_EVENT", filepath.ToSlash(filepath.Join(l.dir, side+"-trace.jsonl"))}
}

func (l *lab) record(side string, start time.Time, seconds float64) *window {
	w := &window{Seed: l.seed, Event: l.step, Scenario: l.what, Side: side, Millis: milliseconds(seconds), from: start, until: start.Add(time.Duration(seconds * 1e9)), Git: map[string]gitTime{}}
	l.timings = append(l.timings, w)
	return w
}

// Compute elapsed job coverage inside the window, never double-counting
// overlapping tests, or counting work that began before this window.
func (w *window) jobs(home string, jobs []map[string]any) {
	for _, job := range jobs {
		started, _ := job["started"].(float64)
		ended, _ := job["ended"].(float64)
		j := jobTime{Workspace: str(job, "workspace"), Status: str(job, "status")}
		if started > 0 && ended >= started {
			j.StartMillis = milliseconds(started - epoch(w.from))
			j.EndMillis = milliseconds(ended - epoch(w.from))
			id := str(job, "job")
			if id != "" && filepath.Base(id) == id && id != ".." && id != "." {
				raw, err := os.ReadFile(filepath.Join(home, "jobs", id, "job.json"))
				var q struct{ Created float64 }
				if err == nil && json.Unmarshal(raw, &q) == nil && q.Created > 0 && q.Created <= started {
					v := milliseconds(started - q.Created)
					j.QueueMillis = &v
				}
			}
		}
		for _, step := range stepsOf(job) {
			s, _ := step["seconds"].(float64)
			j.Commands = append(j.Commands, commandTime{str(step, "name"), str(step, "status"), milliseconds(s)})
		}
		w.Jobs = append(w.Jobs, j)
	}
	sort.SliceStable(w.Jobs, func(i, j int) bool { return w.Jobs[i].StartMillis < w.Jobs[j].StartMillis })
	end := 0.0
	for _, j := range w.Jobs {
		finish := min(w.Millis, j.EndMillis)
		w.BusyMillis += max(0.0, finish-max(end, j.StartMillis))
		end = max(end, finish)
	}
}

// Trace2 logs contain argv and paths. Keep only the command family, count
// and Git's internal clock. Exclude nested Git invocations from the totals.
// Parse after the seed so reading the trace cannot lengthen a request.
func attributeGit(path, side string, rows []*window) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	type call struct {
		w    *window
		name string
	}
	calls := map[string]call{}
	in := bufio.NewScanner(f)
	in.Buffer(nil, 4<<20)
	for in.Scan() {
		var e struct {
			Event, Sid, Name string
			Time             time.Time
			Elapsed          float64 `json:"t_abs"`
		}
		if json.Unmarshal(in.Bytes(), &e) != nil || strings.Contains(e.Sid, "/") {
			continue
		}
		switch e.Event {
		case "start":
			for _, w := range rows {
				if (side == "cargo") == (w.Side == "cargo") && !e.Time.Before(w.from) && e.Time.Before(w.until) {
					calls[e.Sid] = call{w, "unknown"}
					break
				}
			}
		case "cmd_name":
			if c, ok := calls[e.Sid]; ok {
				c.name = e.Name
				calls[e.Sid] = c
			}
		case "exit":
			if c, ok := calls[e.Sid]; ok {
				g := c.w.Git[c.name]
				g.Starts++
				g.Exits++
				g.InsideMillis += milliseconds(e.Elapsed)
				c.w.Git[c.name] = g
				delete(calls, e.Sid)
			}
		}
	}
	for _, c := range calls {
		g := c.w.Git[c.name]
		g.Starts++
		c.w.Git[c.name] = g
	}
	return in.Err()
}

func (l *lab) finishTiming() error {
	for _, side := range []string{"gate", "cargo"} {
		path := filepath.Join(l.dir, side+"-trace.jsonl")
		if err := attributeGit(path, side, l.timings); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	measured := map[string]int{}
	commands := map[string]int{}
	for i, w := range l.timings {
		starts, inside, cmd := 0, 0.0, 0.0
		for name, g := range w.Git {
			starts += g.Starts
			inside += g.InsideMillis
			if w.Side == "gate" {
				commands[name] += g.Starts
			}
		}
		measured[w.Side] += starts
		for _, j := range w.Jobs {
			for _, s := range j.Commands {
				cmd += s.Millis
			}
		}
		class, queue := 0.0, 0.0
		for _, r := range w.Requests {
			if r.ClassAMillis != nil {
				class += *r.ClassAMillis
			}
		}
		for _, j := range w.Jobs {
			if j.QueueMillis != nil {
				queue += *j.QueueMillis
			}
		}
		fmt.Printf("timing seed=%d event=%d window=%d %s ms=%.0f jobs_union=%.0f commands_sum=%.0f git=%d git_inside=%.0f ref_git_wall=%.0f class_sum=%.0f queue_sum=%.0f harness_wait=%.0f\n", w.Seed, w.Event, i, w.Side, w.Millis, w.BusyMillis, cmd+w.ReferenceCommandMillis, starts, inside, w.ReferenceGitWallMillis, class, queue, w.HarnessWaitMillis)
	}
	fmt.Printf("gate Git starts seed=%d %v\n", l.seed, commands)
	if measured["gate"] == 0 || measured["cargo"] == 0 {
		return fmt.Errorf("missing Git measurements for seed %d: %v", l.seed, measured)
	}
	return nil
}
